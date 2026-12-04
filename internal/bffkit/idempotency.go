package bffkit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/valkey-io/valkey-go"

	"github.com/h2a26/go/internal/obs"
)

// Idempotency (BFF TSD §3.2): the first answer to a key is kept and replayed for retries.
const (
	idemInFlight = 60 * time.Second
	idemKeep     = 24 * time.Hour
)

type idempotency struct {
	vk   valkey.Client
	name string
}

// idemRecord is an idempotency record: in flight until Status is set.
type idemRecord struct {
	Hash    string              `json:"h"`
	Status  int                 `json:"s,omitempty"`
	Headers map[string][]string `json:"hd,omitempty"`
	Body    []byte              `json:"b,omitempty"`
}

type requestIDKey struct{}

// RequestID is the request's Idempotency-Key, passed down as the domain request_id.
func RequestID(ctx context.Context) string {
	s, _ := ctx.Value(requestIDKey{}).(string)
	return s
}

// replayHeaders are the response headers kept with a record.
var replayHeaders = []string{"Content-Type", "Location", "Cache-Control"}

func (k *Kit) idempotent(w http.ResponseWriter, r *http.Request, who *Principal, body []byte, next http.Handler) {
	ctx := r.Context()
	key := r.Header.Get("Idempotency-Key")
	if l := len(key); l < 8 || l > 64 {
		p := NewProblem(k.cfg.Domain, http.StatusUnprocessableEntity, "IDEMPOTENCY_KEY_REQUIRED", "an Idempotency-Key header of 8 to 64 characters is required")
		p.Errors = []FieldError{{Field: "header:Idempotency-Key", Message: "required, 8 to 64 characters"}}
		WriteProblem(w, r, p)
		return
	}
	ctx = context.WithValue(ctx, requestIDKey{}, key)
	r = r.WithContext(ctx)
	if k.idem.vk == nil {
		next.ServeHTTP(w, r)
		return
	}
	principal := r.Header.Get("X-Device-Id")
	if who != nil {
		principal = who.UserID
	}
	if principal == "" {
		principal = "anon:" + k.clientIP(r)
	}
	h := sha256.New()
	h.Write([]byte(r.Method + " " + r.URL.Path + "\n"))
	h.Write(body)
	hash := hex.EncodeToString(h.Sum(nil))
	rkey := "idem:" + k.cfg.Name + ":" + hashKey(principal) + ":" + key
	vk := k.idem.vk

	claim, _ := json.Marshal(idemRecord{Hash: hash})
	err := vk.Do(ctx, vk.B().Set().Key(rkey).Value(string(claim)).Nx().Ex(idemInFlight).Build()).Error()
	switch {
	case err == nil: // ours: run it
	case valkey.IsValkeyNil(err): // someone has the key
		raw, gerr := vk.Do(ctx, vk.B().Get().Key(rkey).Build()).ToString()
		var rec idemRecord
		if gerr != nil || json.Unmarshal([]byte(raw), &rec) != nil {
			// Gone between the two reads (5xx deleted it) or unreadable: let the domain
			// request_id decide.
			next.ServeHTTP(w, r)
			return
		}
		switch {
		case rec.Hash != hash:
			WriteProblem(w, r, NewProblem(k.cfg.Domain, http.StatusUnprocessableEntity, "IDEMPOTENCY_KEY_REUSED",
				"this Idempotency-Key was used for a different request"))
		case rec.Status == 0:
			WriteProblem(w, r, NewProblem(k.cfg.Domain, http.StatusConflict, "REQUEST_IN_PROGRESS",
				"a request with this Idempotency-Key is still running").WithRetryAfter(1))
		default:
			k.replay(w, r, rec)
		}
		return
	default:
		// valkey-edge down: the domain request_id still makes the write exactly-once.
		slog.WarnContext(ctx, "idempotency store unavailable; relying on the domain request_id", obs.Err(err))
		next.ServeHTTP(w, r)
		return
	}

	rec := &recorder{ResponseWriter: w, status: http.StatusOK, keep: true}
	completed := false
	defer func() {
		// Background context: the request's deadline may have passed, the record must not
		// stay in flight for a minute.
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 200*time.Millisecond)
		defer cancel()
		if !completed || rec.status >= 500 || len(rec.body) >= maxStored {
			_ = vk.Do(bg, vk.B().Del().Key(rkey).Build()).Error()
			return
		}
		done := idemRecord{Hash: hash, Status: rec.status, Body: rec.body, Headers: map[string][]string{}}
		for _, name := range replayHeaders {
			if v := w.Header().Values(name); len(v) > 0 {
				done.Headers[name] = v
			}
		}
		b, _ := json.Marshal(done)
		if err := vk.Do(bg, vk.B().Set().Key(rkey).Value(string(b)).Ex(idemKeep).Build()).Error(); err != nil {
			slog.WarnContext(ctx, "idempotency record not stored", obs.Err(err))
		}
	}()
	next.ServeHTTP(rec, r)
	completed = true
}

func (k *Kit) replay(w http.ResponseWriter, r *http.Request, rec idemRecord) {
	for name, v := range rec.Headers {
		w.Header()[name] = v
	}
	w.Header().Set("Idempotent-Replayed", "true")
	if st := stateOf(r.Context()); st != nil {
		st.replayed = true
	}
	k.m.replays.Add(r.Context(), 1)
	w.WriteHeader(rec.Status)
	_, _ = w.Write(rec.Body)
}
