package main

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quic-go/quic-go"

	"github.com/h2a26/go/tools/internal/rate"
	"github.com/h2a26/go/tools/internal/stats"
)

// floodResult counts how unauthenticated handshakes fared (threat model TM-11).
type floodResult struct {
	Attempts  int64         `json:"attempts"`
	Completed int64         `json:"handshakes_completed"`
	ClosedBy  int64         `json:"closed_by_server"` // the 5 s auth deadline or a per-IP cap
	TimedOut  int64         `json:"timed_out"`
	Refused   int64         `json:"refused"`
	Handshake stats.Summary `json:"handshake"`
	HeldFor   stats.Summary `json:"held_for"` // how long the server kept an idle unauthenticated connection
}

// flood opens QUIC connections that never authenticate, from a few source IPs, at a
// fixed rate, and holds each until the server closes it or hold expires.
func flood(ctx context.Context, target string, ips []net.IP, perSec float64, d, hold time.Duration, tlsConf *tls.Config) (floodResult, error) {
	ua, err := net.ResolveUDPAddr("udp", target)
	if err != nil {
		return floodResult{}, err
	}
	if len(ips) == 0 {
		ips = []net.IP{nil}
	}
	// One UDP socket per source IP; many connections share it, as phones behind CGNAT share an address.
	var trs []*quic.Transport
	for _, ip := range ips {
		udp, err := net.ListenUDP("udp", &net.UDPAddr{IP: ip})
		if err != nil {
			return floodResult{}, err
		}
		trs = append(trs, &quic.Transport{Conn: udp})
	}
	defer func() {
		for _, t := range trs {
			t.Close()
		}
	}()
	conf := tlsConf.Clone()
	conf.NextProtos = []string{"h3"}
	hs, held := stats.New(), stats.New()
	var res floodResult
	var completed, closed, timedOut, refused, n atomic.Int64
	var wg sync.WaitGroup
	st := rate.Run(ctx, []rate.Stage{{PerSecond: perSec, Duration: d}}, 1<<20, func(ctx context.Context, _ int, intended time.Time) {
		tr := trs[int(n.Add(1))%len(trs)]
		dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		c, err := tr.Dial(dctx, ua, conf, &quic.Config{HandshakeIdleTimeout: 5 * time.Second, MaxIdleTimeout: hold + time.Second, KeepAlivePeriod: time.Second})
		cancel()
		switch {
		case err == nil:
		case errors.Is(err, context.DeadlineExceeded):
			timedOut.Add(1)
			return
		default:
			var idle *quic.IdleTimeoutError
			var hsTimeout *quic.HandshakeTimeoutError
			if errors.As(err, &idle) || errors.As(err, &hsTimeout) {
				timedOut.Add(1)
			} else {
				refused.Add(1)
			}
			return
		}
		completed.Add(1)
		hs.Record(time.Since(intended))
		up := time.Now()
		wg.Add(1)
		go func() {
			defer wg.Done()
			t := time.NewTimer(hold)
			defer t.Stop()
			select {
			case <-c.Context().Done():
				closed.Add(1)
				held.Record(time.Since(up))
			case <-t.C:
				held.Record(hold)
			case <-ctx.Done():
			}
			_ = c.CloseWithError(0, "")
		}()
	})
	wg.Wait()
	res.Attempts = st.Started
	res.Completed, res.ClosedBy, res.TimedOut, res.Refused = completed.Load(), closed.Load(), timedOut.Load(), refused.Load()
	res.Handshake, res.HeldFor = hs.Summarize(), held.Summarize()
	return res, nil
}
