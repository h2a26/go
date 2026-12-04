// Package edge is the state device-gateway and push-router share in valkey-edge (gateway
// TSD §3.3): which pod holds a user's stream, the user's downstream sequence, the inbox of
// must-see envelopes kept for replay, the latest collapsible envelopes and the wake-up rate
// limit. Every key of a user carries the {user_id} hash tag, so one user's keys share a slot
// and the scripts can touch them together.
package edge

import (
	"context"
	_ "embed"
	"errors"
	"strconv"
	"time"

	"github.com/valkey-io/valkey-go"
	"google.golang.org/protobuf/proto"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
)

// Lifetimes (gateway TSD §3.3).
const (
	ConnTTL      = 90 * time.Second // refreshed every RefreshEvery while the stream lives
	RefreshEvery = 30 * time.Second
	SeqTTL       = 7 * 24 * time.Hour
	LastTTL      = 60 * time.Second
	// MaxInbox bounds a user's inbox; the oldest envelopes go first.
	MaxInbox = 200
)

var (
	//go:embed register.lua
	registerSrc string
	//go:embed refresh.lua
	refreshSrc string
	//go:embed inbox_add.lua
	inboxAddSrc string
	//go:embed inbox_remove.lua
	inboxRemoveSrc string

	register    = valkey.NewLuaScript(registerSrc)
	refresh     = valkey.NewLuaScript(refreshSrc)
	inboxAdd    = valkey.NewLuaScript(inboxAddSrc)
	inboxRemove = valkey.NewLuaScript(inboxRemoveSrc)
)

func tag(user string) string { return "{" + user + "}" }

// Keys of a user.
func connKey(u string) string   { return "conn:" + tag(u) }
func epochKey(u string) string  { return "cep:" + tag(u) }
func seqKey(u string) string    { return "dseq:" + tag(u) }
func inboxKey(u string) string  { return "inbox:" + tag(u) }
func inboxMKey(u string) string { return "inboxm:" + tag(u) }
func inboxCKey(u string) string { return "inboxc:" + tag(u) }
func lastKey(u string) string   { return "last:" + tag(u) }
func wakeKey(u string) string   { return "wk:" + tag(u) }

// Conn is a stream registration: the pod holding it (its internal gRPC address) and the
// stream's epoch, which only grows per user.
type Conn struct {
	Pod      string
	Epoch    uint64
	DeviceID string
	Proto    string // h3 or h2
	Since    time.Time
}

// Store is valkey-edge.
type Store struct{ Client valkey.Client }

// Register records a new stream for user and returns its epoch and the registration it
// replaced (zero Conn when there was none).
func (s Store) Register(ctx context.Context, user string, c Conn) (uint64, Conn, error) {
	vals, err := register.Exec(ctx, s.Client, []string{connKey(user), epochKey(user)},
		[]string{c.Pod, c.DeviceID, c.Proto, strconv.FormatInt(c.Since.UnixMilli(), 10), strconv.FormatInt(ConnTTL.Milliseconds(), 10)}).ToArray()
	if err != nil {
		return 0, Conn{}, err
	}
	if len(vals) != 3 {
		return 0, Conn{}, errors.New("edge: register returned a bad reply")
	}
	epoch, _ := vals[0].AsInt64()
	prevPod, _ := vals[1].ToString()
	prevEpoch, _ := vals[2].ToString()
	var prev Conn
	if prevPod != "" {
		e, _ := strconv.ParseUint(prevEpoch, 10, 64)
		prev = Conn{Pod: prevPod, Epoch: e}
	}
	return uint64(epoch), prev, nil
}

// Refresh extends the registration of the stream with epoch; false means a newer stream
// took over and this one must close.
func (s Store) Refresh(ctx context.Context, user string, epoch uint64) (bool, error) {
	n, err := refresh.Exec(ctx, s.Client, []string{connKey(user)},
		[]string{strconv.FormatUint(epoch, 10), strconv.FormatInt(ConnTTL.Milliseconds(), 10)}).AsInt64()
	return n == 1, err
}

// Unregister removes the registration if it is still the stream with epoch.
func (s Store) Unregister(ctx context.Context, user string, epoch uint64) error {
	return refresh.Exec(ctx, s.Client, []string{connKey(user)}, []string{strconv.FormatUint(epoch, 10), "0"}).Error()
}

// Conn reads the user's registration; ok false when the user has no stream.
func (s Store) Conn(ctx context.Context, user string) (Conn, bool, error) {
	m, err := s.Client.Do(ctx, s.Client.B().Hgetall().Key(connKey(user)).Build()).AsStrMap()
	if err != nil || len(m) == 0 || m["pod"] == "" {
		return Conn{}, false, err
	}
	e, _ := strconv.ParseUint(m["epoch"], 10, 64)
	since, _ := strconv.ParseInt(m["since"], 10, 64)
	return Conn{Pod: m["pod"], Epoch: e, DeviceID: m["device_id"], Proto: m["proto"], Since: time.UnixMilli(since)}, true, nil
}

// NextSeq is the user's next downstream sequence number, from 1.
func (s Store) NextSeq(ctx context.Context, user string) (uint64, error) {
	k := seqKey(user)
	res := s.Client.DoMulti(ctx, s.Client.B().Incr().Key(k).Build(),
		s.Client.B().Pexpire().Key(k).Milliseconds(SeqTTL.Milliseconds()).Build())
	n, err := res[0].AsInt64()
	return uint64(n), err
}

// AddInbox keeps a must-see envelope (with its seq) until acked or expired. A collapse key
// replaces the user's previous envelope with the same key.
func (s Store) AddInbox(ctx context.Context, user string, e *devicev1.DeviceEnvelope, collapseKey string) error {
	b, err := proto.Marshal(e)
	if err != nil {
		return err
	}
	return inboxAdd.Exec(ctx, s.Client, []string{inboxKey(user), inboxMKey(user), inboxCKey(user)},
		[]string{e.GetMsgId(), strconv.FormatUint(e.GetSeq(), 10), string(b), collapseKey,
			strconv.FormatInt(e.GetExpiresAtMs(), 10), strconv.Itoa(MaxInbox)}).Error()
}

// Inbox returns the user's unexpired must-see envelopes with seq > after, in seq order.
func (s Store) Inbox(ctx context.Context, user string, after uint64, now time.Time) ([]*devicev1.DeviceEnvelope, error) {
	ids, err := s.Client.Do(ctx, s.Client.B().Zrangebyscore().Key(inboxKey(user)).
		Min("("+strconv.FormatUint(after, 10)).Max("+inf").Build()).AsStrSlice()
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	vals, err := s.Client.Do(ctx, s.Client.B().Hmget().Key(inboxMKey(user)).Field(ids...).Build()).ToArray()
	if err != nil {
		return nil, err
	}
	return decodeLive(vals, now), nil
}

// All returns every unexpired envelope in the user's inbox, for finding one by content.
func (s Store) All(ctx context.Context, user string, now time.Time) ([]*devicev1.DeviceEnvelope, error) {
	return s.Inbox(ctx, user, 0, now)
}

func decodeLive(vals []valkey.ValkeyMessage, now time.Time) []*devicev1.DeviceEnvelope {
	out := make([]*devicev1.DeviceEnvelope, 0, len(vals))
	for _, v := range vals {
		str, err := v.ToString()
		if err != nil {
			continue // removed between the two reads
		}
		var e devicev1.DeviceEnvelope
		if proto.Unmarshal([]byte(str), &e) != nil || (e.GetExpiresAtMs() > 0 && e.GetExpiresAtMs() <= now.UnixMilli()) {
			continue
		}
		out = append(out, &e)
	}
	return out
}

// RemoveInbox drops envelopes from the inbox and returns those that were there.
func (s Store) RemoveInbox(ctx context.Context, user string, ids []string) ([]*devicev1.DeviceEnvelope, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	vals, err := inboxRemove.Exec(ctx, s.Client, []string{inboxKey(user), inboxMKey(user)}, ids).ToArray()
	if err != nil {
		return nil, err
	}
	return decodeLive(vals, time.Time{}), nil
}

// InInbox reports whether the envelope is still unacked.
func (s Store) InInbox(ctx context.Context, user, msgID string) (bool, error) {
	err := s.Client.Do(ctx, s.Client.B().Zscore().Key(inboxKey(user)).Member(msgID).Build()).Error()
	if valkey.IsValkeyNil(err) {
		return false, nil
	}
	return err == nil, err
}

// SetLast keeps the latest collapsible envelope per key (DriverPosition per trip).
func (s Store) SetLast(ctx context.Context, user, collapseKey string, e *devicev1.DeviceEnvelope) error {
	b, err := proto.Marshal(e)
	if err != nil {
		return err
	}
	k := lastKey(user)
	for _, r := range s.Client.DoMulti(ctx, s.Client.B().Hset().Key(k).FieldValue().FieldValue(collapseKey, string(b)).Build(),
		s.Client.B().Pexpire().Key(k).Milliseconds(LastTTL.Milliseconds()).Build()) {
		if err := r.Error(); err != nil {
			return err
		}
	}
	return nil
}

// Last returns the user's unexpired collapsible envelopes.
func (s Store) Last(ctx context.Context, user string, now time.Time) ([]*devicev1.DeviceEnvelope, error) {
	m, err := s.Client.Do(ctx, s.Client.B().Hvals().Key(lastKey(user)).Build()).ToArray()
	if err != nil {
		return nil, err
	}
	return decodeLive(m, now), nil
}

// WakeupAllowed takes the user's wake-up slot: at most one wake-up push per every.
func (s Store) WakeupAllowed(ctx context.Context, user string, every time.Duration) (bool, error) {
	err := s.Client.Do(ctx, s.Client.B().Set().Key(wakeKey(user)).Value("1").Nx().Px(every).Build()).Error()
	if valkey.IsValkeyNil(err) {
		return false, nil
	}
	return err == nil, err
}
