// Package params is the parameter store kit (ADR-0018, conventions §7). An owning
// service registers its typed parameter sets, and the kit keeps them as versioned rows
// in the service's own database (schema.sql), with a lifecycle
//
//	PENDING_APPROVAL → SCHEDULED → ACTIVE → SUPERSEDED, or REJECTED
//
// four-eyes approval (OPS-BR-01), an activation event (platform.params.activated.v1)
// and a per-pod cache refreshed on Postgres NOTIFY and every minute. Decisions record the
// version they used (Version.Ref), and replay reads it back with Set.At.
//
// The booking path never waits on the store: a pod serves the last version it loaded,
// and a set with no stored version is seeded from the code defaults as version 1.
package params

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/internal/pgdb"

	paramsv1 "github.com/h2a26/go/gen/rh/params/v1"
)

// Schema creates param_sets. Each owning service carries it as a migration file.
//
//go:embed schema.sql
var Schema string

// States of a version.
const (
	Pending    = "PENDING_APPROVAL"
	Scheduled  = "SCHEDULED"
	Active     = "ACTIVE"
	Superseded = "SUPERSEDED"
	Rejected   = "REJECTED"
)

// Topic is where activations are announced (ADR-0003).
const Topic = "platform.params.activated.v1"

// SeedProposer proposes version 1 of a set, from the code defaults.
const SeedProposer = "system:code-defaults"

// channel is the NOTIFY channel; the payload is the schema, since services can share a
// database.
const channel = "param_sets"

// Reasons (apperr) the admin API returns.
const (
	ReasonUnknownSet    = "PARAMS_UNKNOWN_SET"
	ReasonNotFound      = "PARAMS_VERSION_NOT_FOUND"
	ReasonInvalid       = "PARAMS_INVALID"
	ReasonFourEyes      = "PARAMS_FOUR_EYES_REQUIRED"
	ReasonNotPending    = "PARAMS_NOT_PENDING"
	ReasonStale         = "PARAMS_PROPOSAL_STALE"
	ReasonStaffRequired = "PARAMS_STAFF_REQUIRED"
)

// Ref is what decisions record: "<name>@<scope>/v<version>".
func Ref(name, scope string, version int32) string {
	return name + "@" + scope + "/v" + strconv.Itoa(int(version))
}

// ParseRef splits a Ref.
func ParseRef(ref string) (name, scope string, version int32, err error) {
	at := strings.LastIndexByte(ref, '@')
	slash := strings.LastIndex(ref, "/v")
	if at <= 0 || slash < at {
		return "", "", 0, fmt.Errorf("params: bad version ref %q", ref)
	}
	n, err := strconv.ParseInt(ref[slash+2:], 10, 32)
	if err != nil || n <= 0 {
		return "", "", 0, fmt.Errorf("params: bad version ref %q", ref)
	}
	return ref[:at], ref[at+1 : slash], int32(n), nil
}

// Version identifies the version of a set a value came from.
type Version struct {
	Number int32
	Ref    string
}

// Def describes one set of a service.
type Def[T any] struct {
	Name  string
	Scope string // "" for the whole service, or a city code
	// FourEyes: the approver must not be the proposer (OPS-BR-01).
	FourEyes bool
	// Default is version 1 when the store has none; also the base every stored body is
	// decoded onto, so a field added in code takes its default in older versions. A map or
	// list in the body replaces the default's as a whole. The kit works on copies, so Default
	// may return shared maps.
	Default func() T
	// Validate refuses a proposal (and a stored version at load) that must never be used.
	Validate func(T) error
	// Change, when set, refuses a proposal as a change from the version this process has
	// active (for example an append-only list). It runs on Propose and Approve only, never
	// on stored versions, which are older than the active one by design.
	Change func(active, next T) error
	// Stamp, when set, copies the version into the value, for code that already carries
	// a version field.
	Stamp func(*T, Version)
	// Override, when set, adjusts every loaded value: local knobs from the environment
	// only (ENV=local), never a production setting, since the version would not say so.
	Override func(*T)
}

// Set is a registered set: its current value, and earlier versions for replay.
type Set[T any] struct {
	def   Def[T]
	store *Store
	cur   atomic.Pointer[loaded[T]]
	mu    sync.Mutex
	past  map[int32]T
}

type loaded[T any] struct {
	v   T
	ver Version
}

// Get returns the active value and its version. Read it once per decision, so the
// decision and the version it records agree.
func (s *Set[T]) Get() (T, Version) {
	l := s.cur.Load()
	return l.v, l.ver
}

// Value is Get without the version.
func (s *Set[T]) Value() T { return s.cur.Load().v }

// At returns a stored version (any state but REJECTED), for replaying a decision.
func (s *Set[T]) At(ctx context.Context, version int32) (T, error) {
	if l := s.cur.Load(); l.ver.Number == version {
		return l.v, nil
	}
	s.mu.Lock()
	v, ok := s.past[version]
	s.mu.Unlock()
	if ok {
		return v, nil
	}
	var zero T
	var body []byte
	err := s.store.Pool.QueryRow(ctx, `SELECT body FROM param_sets WHERE name = $1 AND scope = $2 AND version = $3
		AND state IN ('ACTIVE', 'SUPERSEDED')`, s.def.Name, s.def.Scope, version).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return zero, apperr.New(apperr.NotFound, ReasonNotFound, Ref(s.def.Name, s.def.Scope, version)+" was never active")
	}
	if err != nil {
		return zero, err
	}
	v, err = s.decode(body, version, false)
	if err != nil {
		return zero, err
	}
	s.mu.Lock()
	s.past[version] = v
	s.mu.Unlock()
	return v, nil
}

// AtRef is At for a Ref of this set.
func (s *Set[T]) AtRef(ctx context.Context, ref string) (T, error) {
	var zero T
	name, scope, version, err := ParseRef(ref)
	if err != nil {
		return zero, apperr.Wrap(apperr.Invalid, ReasonNotFound, err)
	}
	if name != s.def.Name || scope != s.def.Scope {
		return zero, apperr.New(apperr.NotFound, ReasonNotFound, ref+" is not of set "+Ref(s.def.Name, s.def.Scope, 0))
	}
	return s.At(ctx, version)
}

// decode reads a stored or proposed body onto the defaults. strict refuses unknown
// fields (proposals); stored bodies may carry fields since removed from the code.
func (s *Set[T]) decode(body []byte, version int32, strict bool) (T, error) {
	v := clone(s.def.Default())
	if err := unmarshal(body, &v, strict); err != nil {
		return v, apperr.Wrap(apperr.Invalid, ReasonInvalid, err)
	}
	if s.def.Validate != nil {
		if err := s.def.Validate(v); err != nil {
			return v, apperr.Wrap(apperr.Invalid, ReasonInvalid, err)
		}
	}
	if s.def.Stamp != nil {
		s.def.Stamp(&v, Version{Number: version, Ref: Ref(s.def.Name, s.def.Scope, version)})
	}
	if s.def.Override != nil {
		s.def.Override(&v)
	}
	return v, nil
}

// set is the type-free view of a Set the store works with.
type set interface {
	meta() (name, scope string, fourEyes bool)
	seed() ([]byte, error)
	// check decodes a proposed body strictly and validates it, returning it canonical.
	check(body []byte) ([]byte, error)
	// apply makes a stored version the current one; false when it already was.
	apply(body []byte, version int32) (bool, error)
}

func (s *Set[T]) meta() (string, string, bool) { return s.def.Name, s.def.Scope, s.def.FourEyes }

func (s *Set[T]) seed() ([]byte, error) { return marshal(s.def.Default()) }

func (s *Set[T]) check(body []byte) ([]byte, error) {
	v := clone(s.def.Default())
	if err := unmarshal(body, &v, true); err != nil {
		return nil, apperr.Wrap(apperr.Invalid, ReasonInvalid, err)
	}
	if s.def.Validate != nil {
		if err := s.def.Validate(v); err != nil {
			return nil, apperr.Wrap(apperr.Invalid, ReasonInvalid, err)
		}
	}
	if l := s.cur.Load(); s.def.Change != nil && l != nil {
		if err := s.def.Change(l.v, v); err != nil {
			return nil, apperr.Wrap(apperr.Invalid, ReasonInvalid, err)
		}
	}
	return marshal(v)
}

func (s *Set[T]) apply(body []byte, version int32) (bool, error) {
	if l := s.cur.Load(); l != nil && l.ver.Number == version {
		return false, nil
	}
	v, err := s.decode(body, version, false)
	if err != nil {
		return false, err
	}
	s.cur.Store(&loaded[T]{v: v, ver: Version{Number: version, Ref: Ref(s.def.Name, s.def.Scope, version)}})
	return true, nil
}

// Emitter writes the activation event in the activating transaction (normally to the
// service's outbox, see Outbox).
type Emitter func(ctx context.Context, tx pgx.Tx, ev *paramsv1.ParamsActivated) error

// Store keeps a service's sets.
type Store struct {
	Pool    *pgxpool.Pool
	Service string
	Clock   clock.Clock
	// Emit announces activations; nil announces nothing (a service with no outbox), and
	// the owning service's pods still reload on NOTIFY.
	Emit Emitter
	// Refresh is the poll behind NOTIFY (default 60 s, ADR-0018).
	Refresh time.Duration

	mu   sync.Mutex
	sets map[[2]string]set
	keys [][2]string
}

// NamePattern is what a set may be called. The console's contract has the same pattern (ParamName in
// api/openapi/ops.yaml), so every set that is registered can be read and changed there.
const NamePattern = `^[a-z][a-z0-9._-]{1,40}$`

var validName = regexp.MustCompile(NamePattern)

// Register adds a set to s, before Start. Until Start the set holds the code defaults
// as version 0, which no decision should record.
func Register[T any](s *Store, d Def[T]) *Set[T] {
	if d.Default == nil {
		panic("params: Def.Default is required")
	}
	if !validName.MatchString(d.Name) {
		panic("params: set name " + d.Name + " does not match " + NamePattern)
	}
	st := &Set[T]{def: d, store: s, past: map[int32]T{}}
	v := clone(d.Default())
	if d.Override != nil {
		d.Override(&v)
	}
	st.cur.Store(&loaded[T]{v: v, ver: Version{Ref: Ref(d.Name, d.Scope, 0)}})
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sets == nil {
		s.sets = map[[2]string]set{}
	}
	k := [2]string{d.Name, d.Scope}
	if _, dup := s.sets[k]; dup {
		panic("params: set registered twice: " + Ref(d.Name, d.Scope, 0))
	}
	s.sets[k] = st
	s.keys = append(s.keys, k)
	return st
}

func (s *Store) lookup(name, scope string) (set, error) {
	if h, ok := s.handle(name, scope); ok {
		return h, nil
	}
	return nil, apperr.New(apperr.NotFound, ReasonUnknownSet, "no parameter set "+name+"@"+scope)
}

func (s *Store) handle(name, scope string) (set, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.sets[[2]string{name, scope}]
	return h, ok
}

func (s *Store) now() time.Time {
	if s.Clock == nil {
		return time.Now().UTC()
	}
	return s.Clock.Now()
}

// Start seeds every registered set that has no stored version and loads the active
// ones. A service calls it before serving.
func (s *Store) Start(ctx context.Context) error {
	for _, k := range s.keys {
		h := s.sets[k]
		name, scope, fourEyes := h.meta()
		body, err := h.seed()
		if err != nil {
			return fmt.Errorf("params: %s defaults: %w", Ref(name, scope, 1), err)
		}
		if _, err := h.check(body); err != nil {
			return fmt.Errorf("params: the code defaults of %s fail validation: %w", Ref(name, scope, 1), err)
		}
		now := s.now()
		tag, err := s.Pool.Exec(ctx, `INSERT INTO param_sets (name, scope, version, state, body, four_eyes, proposed_by,
				proposed_at, reason, decided_by, decided_at, activated_at)
			SELECT $1, $2, 1, 'ACTIVE', $3, $4, $5, $6, 'code defaults', $5, $6, $6
			WHERE NOT EXISTS (SELECT 1 FROM param_sets WHERE name = $1 AND scope = $2)
			ON CONFLICT DO NOTHING`, name, scope, body, fourEyes, SeedProposer, now)
		if err != nil {
			return fmt.Errorf("params: seed %s: %w", Ref(name, scope, 1), err)
		}
		if tag.RowsAffected() == 1 {
			slog.InfoContext(ctx, "params seeded from code defaults", "version_ref", Ref(name, scope, 1))
		}
	}
	return s.Load(ctx)
}

// Load reads the active versions and makes them current. A version that fails to decode
// or validate is logged and skipped: the previous one stays in use.
func (s *Store) Load(ctx context.Context) error {
	rows, err := s.Pool.Query(ctx, "SELECT name, scope, version, body FROM param_sets WHERE state = 'ACTIVE'")
	if err != nil {
		return err
	}
	var name, scope string
	var version int32
	var body []byte
	_, err = pgx.ForEachRow(rows, []any{&name, &scope, &version, &body}, func() error {
		h, ok := s.handle(name, scope)
		if !ok {
			return nil // a set this build no longer has
		}
		changed, err := h.apply(body, version)
		if err != nil {
			slog.ErrorContext(ctx, "params version unusable, keeping the previous one", "version_ref", Ref(name, scope, version), obs.Err(err))
			return nil
		}
		if changed {
			slog.InfoContext(ctx, "params loaded", "version_ref", Ref(name, scope, version))
		}
		return nil
	})
	return err
}

// Run keeps the sets current until ctx ends: it reloads on NOTIFY and every Refresh,
// and activates SCHEDULED versions when they are due (on one replica).
func (s *Store) Run(ctx context.Context) error {
	refresh := s.Refresh
	if refresh <= 0 {
		refresh = time.Minute
	}
	go func() {
		_ = pgdb.Periodic(ctx, s.Pool, "params-activator", 15*time.Second, func(ctx context.Context) error {
			return s.ActivateDue(ctx)
		})
	}()
	for ctx.Err() == nil {
		if err := s.listen(ctx, refresh); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "params listener lost its connection", obs.Err(err))
			select {
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
			}
		}
	}
	return nil
}

func (s *Store) listen(ctx context.Context, refresh time.Duration) error {
	conn, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig.Copy())
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	var schema string
	if err := conn.QueryRow(ctx, "SELECT current_schema()").Scan(&schema); err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, "LISTEN "+channel); err != nil {
		return err
	}
	// Anything activated while the listener was down.
	if err := s.Load(ctx); err != nil {
		return err
	}
	for {
		wctx, cancel := context.WithTimeout(ctx, refresh)
		n, err := conn.WaitForNotification(wctx)
		cancel()
		switch {
		case ctx.Err() != nil:
			return nil
		case err == nil && n.Payload != schema:
			continue
		case err != nil && !errors.Is(err, context.DeadlineExceeded):
			return err
		}
		if err := s.Load(ctx); err != nil {
			slog.WarnContext(ctx, "params reload failed, keeping the loaded versions", obs.Err(err))
		}
	}
}

// Record is one stored version.
type Record struct {
	Name, Scope    string
	Version        int32
	State          string
	Body           []byte
	FourEyes       bool
	BaseVersion    int32
	ProposedBy     string
	ProposedAt     time.Time
	Reason         string
	DecidedBy      string
	DecidedAt      time.Time
	DecisionReason string
	ActivateAt     time.Time
	ActivatedAt    time.Time
}

// Ref is the record's version ref.
func (r Record) Ref() string { return Ref(r.Name, r.Scope, r.Version) }

const columns = `name, scope, version, state, body, four_eyes, base_version, proposed_by, proposed_at, reason,
	decided_by, coalesce(decided_at, 'epoch'), decision_reason, coalesce(activate_at, 'epoch'), coalesce(activated_at, 'epoch')`

func scan(row pgx.Row) (Record, error) {
	var r Record
	err := row.Scan(&r.Name, &r.Scope, &r.Version, &r.State, &r.Body, &r.FourEyes, &r.BaseVersion, &r.ProposedBy,
		&r.ProposedAt, &r.Reason, &r.DecidedBy, &r.DecidedAt, &r.DecisionReason, &r.ActivateAt, &r.ActivatedAt)
	for _, t := range []*time.Time{&r.DecidedAt, &r.ActivateAt, &r.ActivatedAt} {
		if t.Unix() == 0 {
			*t = time.Time{}
		}
	}
	return r, err
}

// List returns, per registered set, the active version and every pending or scheduled
// one, without bodies.
func (s *Store) List(ctx context.Context) ([]Record, error) {
	rows, err := s.Pool.Query(ctx, "SELECT "+columns+` FROM param_sets
		WHERE state IN ('ACTIVE', 'PENDING_APPROVAL', 'SCHEDULED') ORDER BY name, scope, version`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Record
	for rows.Next() {
		r, err := scan(rows)
		if err != nil {
			return nil, err
		}
		r.Body = nil
		out = append(out, r)
	}
	return out, rows.Err()
}

// Get returns one version; 0 is the active one.
func (s *Store) Get(ctx context.Context, name, scope string, version int32) (Record, error) {
	if _, err := s.lookup(name, scope); err != nil {
		return Record{}, err
	}
	q := "SELECT " + columns + " FROM param_sets WHERE name = $1 AND scope = $2 AND version = $3"
	args := []any{name, scope, version}
	if version == 0 {
		q = "SELECT " + columns + " FROM param_sets WHERE name = $1 AND scope = $2 AND state = 'ACTIVE'"
		args = args[:2]
	}
	r, err := scan(s.Pool.QueryRow(ctx, q, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, apperr.New(apperr.NotFound, ReasonNotFound, Ref(name, scope, version)+" not found")
	}
	return r, err
}

// Proposal is a change a staff member proposes.
type Proposal struct {
	Name, Scope string
	// Patch is a JSON merge patch (RFC 7396) on the active version; durations may be
	// strings ("90s").
	Patch      []byte
	Reason     string
	ActivateAt time.Time // zero: on approval
}

// Propose stores a new PENDING_APPROVAL version: the active one with the patch applied,
// refused unless it decodes and validates.
func (s *Store) Propose(ctx context.Context, staff string, p Proposal) (Record, error) {
	if staff == "" {
		return Record{}, apperr.New(apperr.Unauthenticated, ReasonStaffRequired, "proposals are made by a staff member")
	}
	h, err := s.lookup(p.Name, p.Scope)
	if err != nil {
		return Record{}, err
	}
	if strings.TrimSpace(p.Reason) == "" {
		return Record{}, apperr.New(apperr.Invalid, ReasonInvalid, "a proposal needs a reason")
	}
	now := s.now()
	if !p.ActivateAt.IsZero() && !p.ActivateAt.After(now) {
		return Record{}, apperr.New(apperr.Invalid, ReasonInvalid, "activate_at is in the past; leave it empty to activate on approval")
	}
	_, _, fourEyes := h.meta()
	var rec Record
	err = pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var base int32
		var active []byte
		// Locking the active row serialises proposals to the set.
		err := tx.QueryRow(ctx, `SELECT version, body FROM param_sets WHERE name = $1 AND scope = $2 AND state = 'ACTIVE'
			FOR UPDATE`, p.Name, p.Scope).Scan(&base, &active)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.New(apperr.FailedPrecondition, ReasonNotFound, "the set has no active version yet")
		}
		if err != nil {
			return err
		}
		merged, err := mergePatch(active, p.Patch)
		if err != nil {
			return apperr.Wrap(apperr.Invalid, ReasonInvalid, err)
		}
		body, err := h.check(merged)
		if err != nil {
			return err
		}
		var activateAt *time.Time
		if !p.ActivateAt.IsZero() {
			activateAt = &p.ActivateAt
		}
		rec, err = scan(tx.QueryRow(ctx, `INSERT INTO param_sets (name, scope, version, state, body, four_eyes, base_version,
				proposed_by, proposed_at, reason, activate_at)
			SELECT $1, $2, max(version) + 1, 'PENDING_APPROVAL', $3, $4, $5, $6, $7, $8, $9
			FROM param_sets WHERE name = $1 AND scope = $2
			RETURNING `+columns, p.Name, p.Scope, body, fourEyes, base, staff, now, p.Reason, activateAt))
		return err
	})
	if err != nil {
		return Record{}, err
	}
	slog.InfoContext(ctx, "params proposed", "version_ref", rec.Ref(), "base_version", rec.BaseVersion)
	return rec, nil
}

// Approve approves a pending version: ACTIVE now, or SCHEDULED until its activate_at.
// For a four-eyes set the approver must not be the proposer, and a proposal made against
// a version that is no longer active is refused.
func (s *Store) Approve(ctx context.Context, staff, name, scope string, version int32) (Record, error) {
	if staff == "" {
		return Record{}, apperr.New(apperr.Unauthenticated, ReasonStaffRequired, "approvals are made by a staff member")
	}
	h, err := s.lookup(name, scope)
	if err != nil {
		return Record{}, err
	}
	now := s.now()
	var rec Record
	err = pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		r, err := s.lock(ctx, tx, name, scope, version)
		if err != nil {
			return err
		}
		if r.State != Pending {
			return apperr.New(apperr.FailedPrecondition, ReasonNotPending, r.Ref()+" is "+r.State)
		}
		if r.FourEyes && r.ProposedBy == staff {
			return apperr.New(apperr.PermissionDenied, ReasonFourEyes, r.Ref()+" needs an approver other than its proposer")
		}
		if err := s.fresh(ctx, tx, r); err != nil {
			return err
		}
		// The code may have tightened validation since the proposal.
		if _, err := h.check(r.Body); err != nil {
			return err
		}
		if !r.ActivateAt.IsZero() && r.ActivateAt.After(now) {
			rec, err = scan(tx.QueryRow(ctx, `UPDATE param_sets SET state = 'SCHEDULED', decided_by = $4, decided_at = $5
				WHERE name = $1 AND scope = $2 AND version = $3 RETURNING `+columns, name, scope, version, staff, now))
			return err
		}
		rec, err = s.activate(ctx, tx, r, staff, now, true)
		return err
	})
	if err != nil {
		return Record{}, err
	}
	slog.InfoContext(ctx, "params approved", "version_ref", rec.Ref(), "state", rec.State)
	if rec.State == Active {
		if err := s.Load(ctx); err != nil {
			slog.WarnContext(ctx, "params reload after activation failed", obs.Err(err))
		}
	}
	return rec, nil
}

// Reject rejects a pending or scheduled version (the proposer may withdraw their own).
func (s *Store) Reject(ctx context.Context, staff, name, scope string, version int32, reason string) (Record, error) {
	if staff == "" {
		return Record{}, apperr.New(apperr.Unauthenticated, ReasonStaffRequired, "rejections are made by a staff member")
	}
	if _, err := s.lookup(name, scope); err != nil {
		return Record{}, err
	}
	if strings.TrimSpace(reason) == "" {
		return Record{}, apperr.New(apperr.Invalid, ReasonInvalid, "a rejection needs a reason")
	}
	var rec Record
	err := pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		r, err := s.lock(ctx, tx, name, scope, version)
		if err != nil {
			return err
		}
		if r.State != Pending && r.State != Scheduled {
			return apperr.New(apperr.FailedPrecondition, ReasonNotPending, r.Ref()+" is "+r.State)
		}
		rec, err = scan(tx.QueryRow(ctx, `UPDATE param_sets SET state = 'REJECTED', decided_by = $4, decided_at = $5,
			decision_reason = $6 WHERE name = $1 AND scope = $2 AND version = $3 RETURNING `+columns,
			name, scope, version, staff, s.now(), reason))
		return err
	})
	if err != nil {
		return Record{}, err
	}
	slog.InfoContext(ctx, "params rejected", "version_ref", rec.Ref())
	return rec, nil
}

// ActivateDue activates the SCHEDULED versions whose time has come; one whose base is no
// longer active is rejected instead.
func (s *Store) ActivateDue(ctx context.Context) error {
	now := s.now()
	rows, err := s.Pool.Query(ctx, `SELECT name, scope, version FROM param_sets WHERE state = 'SCHEDULED' AND activate_at <= $1
		ORDER BY activate_at, version`, now)
	if err != nil {
		return err
	}
	type key struct {
		name, scope string
		version     int32
	}
	var due []key
	var k key
	if _, err := pgx.ForEachRow(rows, []any{&k.name, &k.scope, &k.version}, func() error { due = append(due, k); return nil }); err != nil {
		return err
	}
	activated := false
	for _, k := range due {
		err := pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
			r, err := s.lock(ctx, tx, k.name, k.scope, k.version)
			if err != nil || r.State != Scheduled {
				return err
			}
			if err := s.fresh(ctx, tx, r); err != nil {
				_, uerr := tx.Exec(ctx, `UPDATE param_sets SET state = 'REJECTED', decision_reason = 'superseded before activation'
					WHERE name = $1 AND scope = $2 AND version = $3`, r.Name, r.Scope, r.Version)
				slog.WarnContext(ctx, "scheduled params superseded before activation", "version_ref", r.Ref())
				return uerr
			}
			if _, err := s.activate(ctx, tx, r, r.DecidedBy, now, false); err != nil {
				return err
			}
			activated = true
			slog.InfoContext(ctx, "scheduled params activated", "version_ref", r.Ref())
			return nil
		})
		if err != nil {
			return err
		}
	}
	if activated {
		return s.Load(ctx)
	}
	return nil
}

func (s *Store) lock(ctx context.Context, tx pgx.Tx, name, scope string, version int32) (Record, error) {
	r, err := scan(tx.QueryRow(ctx, "SELECT "+columns+` FROM param_sets WHERE name = $1 AND scope = $2 AND version = $3
		FOR UPDATE`, name, scope, version))
	if errors.Is(err, pgx.ErrNoRows) {
		return r, apperr.New(apperr.NotFound, ReasonNotFound, Ref(name, scope, version)+" not found")
	}
	return r, err
}

// fresh refuses a proposal whose base version is no longer the active one: approving it
// would silently undo the change made since.
func (s *Store) fresh(ctx context.Context, tx pgx.Tx, r Record) error {
	var active int32
	err := tx.QueryRow(ctx, `SELECT version FROM param_sets WHERE name = $1 AND scope = $2 AND state = 'ACTIVE' FOR UPDATE`,
		r.Name, r.Scope).Scan(&active)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if active != r.BaseVersion {
		return apperr.New(apperr.FailedPrecondition, ReasonStale,
			fmt.Sprintf("%s was proposed against v%d, but v%d is active now; propose again", r.Ref(), r.BaseVersion, active))
	}
	return nil
}

// activate supersedes the active version, activates r, and announces it, in tx.
func (s *Store) activate(ctx context.Context, tx pgx.Tx, r Record, approver string, now time.Time, decide bool) (Record, error) {
	if _, err := tx.Exec(ctx, `UPDATE param_sets SET state = 'SUPERSEDED' WHERE name = $1 AND scope = $2 AND state = 'ACTIVE'`,
		r.Name, r.Scope); err != nil {
		return Record{}, err
	}
	q := `UPDATE param_sets SET state = 'ACTIVE', activated_at = $4 WHERE name = $1 AND scope = $2 AND version = $3 RETURNING ` + columns
	args := []any{r.Name, r.Scope, r.Version, now}
	if decide {
		q = `UPDATE param_sets SET state = 'ACTIVE', activated_at = $4, decided_by = $5, decided_at = $4
			WHERE name = $1 AND scope = $2 AND version = $3 RETURNING ` + columns
		args = append(args, approver)
	}
	rec, err := scan(tx.QueryRow(ctx, q, args...))
	if err != nil {
		return Record{}, err
	}
	if _, err := tx.Exec(ctx, "SELECT pg_notify($1, current_schema())", channel); err != nil {
		return Record{}, err
	}
	if s.Emit != nil {
		ev := &paramsv1.ParamsActivated{Service: s.Service, Name: rec.Name, Scope: rec.Scope, Version: rec.Version,
			VersionRef: rec.Ref(), ProposedBy: rec.ProposedBy, ApprovedBy: approver, AtMs: now.UnixMilli()}
		if err := s.Emit(ctx, tx, ev); err != nil {
			return Record{}, err
		}
	}
	return rec, nil
}
