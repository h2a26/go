// Package edge implements identity's short-lived state on valkey-edge (identity TSD §3,
// "Valkey keys"): OTP challenges, OTP locks, rate limits, the refresh retry cache and the
// deny-list that internal/authn reads.
package edge

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strconv"
	"time"

	"github.com/valkey-io/valkey-go"

	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/services/identity/internal/app"
	"github.com/h2a26/go/services/identity/internal/domain"
)

// Edge is the app.Edge on a Valkey client.
type Edge struct{ Client valkey.Client }

var _ app.Edge = Edge{}

var b64 = base64.RawURLEncoding

func otpKey(id string) string         { return "otp:{" + id + "}" }
func lockKey(bidx []byte) string      { return "otpl:" + b64.EncodeToString(bidx) }
func retryKey(fam, req string) string { return "rfr:{" + fam + "}:" + req }

// The challenge is a hash: the fixed fields as one JSON value plus an attempts counter,
// so counting a wrong answer does not rewrite the challenge.
func (e Edge) SaveChallenge(ctx context.Context, c domain.Challenge, ttl time.Duration) error {
	c.Attempts = 0
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	cl := e.Client
	for _, r := range cl.DoMulti(ctx,
		cl.B().Multi().Build(),
		cl.B().Hset().Key(otpKey(c.ID)).FieldValue().FieldValue("c", string(b)).FieldValue("n", "0").Build(),
		cl.B().Pexpire().Key(otpKey(c.ID)).Milliseconds(ttl.Milliseconds()).Build(),
		cl.B().Exec().Build()) {
		if err := r.Error(); err != nil {
			return err
		}
	}
	return nil
}

func (e Edge) Challenge(ctx context.Context, id string) (domain.Challenge, bool, error) {
	m, err := e.Client.Do(ctx, e.Client.B().Hgetall().Key(otpKey(id)).Build()).AsStrMap()
	if err != nil || m["c"] == "" {
		return domain.Challenge{}, false, err
	}
	var c domain.Challenge
	if err := json.Unmarshal([]byte(m["c"]), &c); err != nil {
		return domain.Challenge{}, false, err
	}
	c.Attempts, _ = strconv.Atoi(m["n"])
	return c, true, nil
}

// incrIfExists counts an attempt without resurrecting an expired challenge.
var incrIfExists = valkey.NewLuaScript(`if redis.call('EXISTS', KEYS[1]) == 1 then
  return redis.call('HINCRBY', KEYS[1], 'n', 1) end return 0`)

// CountAttempt implements app.Edge.
func (e Edge) CountAttempt(ctx context.Context, id string) (int, error) {
	n, err := incrIfExists.Exec(ctx, e.Client, []string{otpKey(id)}, nil).AsInt64()
	return int(n), err
}

func (e Edge) ConsumeChallenge(ctx context.Context, id string) (bool, error) {
	n, err := e.Client.Do(ctx, e.Client.B().Del().Key(otpKey(id)).Build()).AsInt64()
	return n == 1, err
}

func (e Edge) Locked(ctx context.Context, bidx []byte) (bool, error) {
	n, err := e.Client.Do(ctx, e.Client.B().Exists().Key(lockKey(bidx)).Build()).AsInt64()
	return n == 1, err
}

func (e Edge) Lock(ctx context.Context, bidx []byte, ttl time.Duration) error {
	return e.Client.Do(ctx, e.Client.B().Set().Key(lockKey(bidx)).Value("1").Px(ttl).Build()).Error()
}

// slidingCount approximates a sliding window from the current and previous fixed windows,
// weighting the previous one by how much of it still overlaps the window.
var slidingCount = valkey.NewLuaScript(`
local cur = redis.call('INCR', KEYS[1])
if cur == 1 then redis.call('PEXPIRE', KEYS[1], ARGV[1] * 2) end
local prev = tonumber(redis.call('GET', KEYS[2]) or '0')
return cur + math.floor(prev * tonumber(ARGV[2]) / 1000)`)

func (e Edge) Allow(ctx context.Context, key string, limit int, window time.Duration) (bool, error) {
	now := time.Now().UnixMilli()
	w := window.Milliseconds()
	bucket := now / w
	weight := 1000 - (now%w)*1000/w // per mille of the previous window still in range
	n, err := slidingCount.Exec(ctx, e.Client,
		[]string{"{" + key + "}:" + strconv.FormatInt(bucket, 10), "{" + key + "}:" + strconv.FormatInt(bucket-1, 10)},
		[]string{strconv.FormatInt(w, 10), strconv.FormatInt(weight, 10)}).AsInt64()
	return err == nil && n <= int64(limit), err
}

func (e Edge) RetryGet(ctx context.Context, familyID, requestID string) ([]byte, bool, error) {
	b, err := e.Client.Do(ctx, e.Client.B().Get().Key(retryKey(familyID, requestID)).Build()).AsBytes()
	if valkey.IsValkeyNil(err) {
		return nil, false, nil
	}
	return b, err == nil, err
}

func (e Edge) RetryPut(ctx context.Context, familyID, requestID string, sealed []byte, ttl time.Duration) error {
	return e.Client.Do(ctx, e.Client.B().Set().Key(retryKey(familyID, requestID)).Value(valkey.BinaryString(sealed)).Px(ttl).Build()).Error()
}

// Deny writes the revocation time. Verifiers refuse tokens issued at or before it, so a
// sign-in a second later still works.
func (e Edge) Deny(ctx context.Context, userID, sid string, at time.Time, ttl time.Duration) error {
	ks, kf := authn.DenyKeys(userID, sid)
	key := ks
	if sid != "" {
		key = kf
	}
	return e.Client.Do(ctx, e.Client.B().Set().Key(key).Value(strconv.FormatInt(at.Unix(), 10)).Px(ttl).Build()).Error()
}
