package sos

import (
	"context"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
)

type fakeSafety struct {
	safetyv1.SafetyServiceClient
	err   error
	calls int
}

func (f *fakeSafety) RaiseSos(context.Context, *safetyv1.RaiseSosRequest, ...grpc.CallOption) (*safetyv1.RaiseSosResponse, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return &safetyv1.RaiseSosResponse{CaseId: "case-1"}, nil
}

type fakeProducer struct{ recs []*kgo.Record }

func (p *fakeProducer) ProduceSync(_ context.Context, rs ...*kgo.Record) kgo.ProduceResults {
	p.recs = append(p.recs, rs...)
	out := kgo.ProduceResults{}
	for _, r := range rs {
		out = append(out, kgo.ProduceResult{Record: r})
	}
	return out
}

func TestRaise(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name          string
		err           error
		calls, queued int
		wantErr       bool
	}{
		{"answered", nil, 1, 0, false},
		{"down: retried, then queued", status.Error(codes.Unavailable, "down"), 3, 1, false},
		{"refused: not retried or queued", status.Error(codes.NotFound, "no trip"), 1, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, p := &fakeSafety{err: tc.err}, &fakeProducer{}
			r := Raiser{Safety: s, Producer: p, Source: "/rider-bff", Backoff: time.Millisecond}
			res, queued, err := r.Raise(ctx, "trip-1", "user-1", "RIDER", nil)
			if (err != nil) != tc.wantErr || s.calls != tc.calls || len(p.recs) != tc.queued || queued != (tc.queued == 1) {
				t.Fatalf("err=%v calls=%d queued=%d/%v", err, s.calls, len(p.recs), queued)
			}
			if tc.queued == 0 && !tc.wantErr && res.GetCaseId() != "case-1" {
				t.Fatalf("answer %v", res)
			}
			if tc.queued == 1 {
				var fb safetyv1.SosFallback
				if p.recs[0].Topic != Topic || string(p.recs[0].Key) != "trip-1" || proto.Unmarshal(p.recs[0].Value, &fb) != nil ||
					fb.GetUserId() != "user-1" || fb.GetRole() != "RIDER" {
					t.Fatalf("fallback record %+v", p.recs[0])
				}
			}
		})
	}
}
