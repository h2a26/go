package bffkit

import (
	"context"
	_ "embed"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/valkey-io/valkey-go"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/h2a26/go/internal/obs"
)

//go:embed ratelimit.lua
var bucketSrc string

var bucket = valkey.NewLuaScript(bucketSrc)

// take takes one token from the bucket at key (capacity l.N, refilled evenly over l.Per).
// It returns 0 when allowed, else how long until a token is back.
func take(ctx context.Context, vk valkey.Client, key string, l Limit) (time.Duration, error) {
	ms, err := bucket.Exec(ctx, vk, []string{key},
		[]string{strconv.Itoa(l.N), strconv.FormatInt(l.Per.Milliseconds(), 10)}).AsInt64()
	if err != nil {
		return 0, err
	}
	return time.Duration(ms) * time.Millisecond, nil
}

// limit applies the route's rate class to the user (or the route's RateKey on public
// routes), the device and the client IP (BFF TSD §5.6). Valkey down: fail open.
func (k *Kit) limit(r *http.Request, pol Policy, who *Principal, body []byte) *Problem {
	if k.cfg.Valkey == nil {
		return nil
	}
	name := pol.Class
	if name == "" {
		name = "default"
	}
	cl, ok := k.cfg.Classes[name]
	if !ok {
		return nil
	}
	if st := stateOf(r.Context()); st != nil {
		st.class = name
	}
	user := ""
	switch {
	case who != nil:
		user = who.UserID
	case pol.RateKey != nil:
		if v := pol.RateKey(body); v != "" {
			user = hashKey(v)
		}
	}
	device := r.Header.Get("X-Device-Id")
	if who != nil && who.DeviceID != "" {
		device = who.DeviceID
	}
	checks := []struct {
		dim, val string
		l        Limit
	}{{"user", user, cl.User}, {"device", device, cl.Device}, {"ip", k.clientIP(r), cl.IP}}
	ctx, cancel := context.WithTimeout(r.Context(), 50*time.Millisecond)
	defer cancel()
	for _, c := range checks {
		if c.val == "" || c.l.N <= 0 {
			continue
		}
		if len(c.val) > 128 {
			c.val = hashKey(c.val)
		}
		wait, err := take(ctx, k.cfg.Valkey, "rl:"+k.cfg.Name+":"+c.dim+":"+c.val+":"+name, c.l)
		if err != nil {
			slog.WarnContext(r.Context(), "rate limiter unavailable; letting the request through", obs.Err(err))
			return nil
		}
		if wait > 0 {
			k.m.limited.Add(r.Context(), 1, metric.WithAttributes(attribute.String("class", name), attribute.String("dimension", c.dim)))
			secs := int((wait + time.Second - 1) / time.Second)
			return NewProblem(k.cfg.Domain, http.StatusTooManyRequests, "RATE_LIMITED", "too many requests; retry later").WithRetryAfter(secs)
		}
	}
	return nil
}
