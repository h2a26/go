package valkeyx_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/h2a26/go/internal/valkeyx"
	"github.com/h2a26/go/internal/valkeyx/valkeytest"
)

// Two replicas: only the lease holder runs the job; when it stops it frees the lease
// before returning (its client is closed straight after), and the other takes over.
func TestPeriodicOneLeader(t *testing.T) {
	cl := valkeytest.Client(t)
	name := "test:" + uuid.NewString()
	var runs [2]atomic.Int64
	var active, overlap atomic.Int64
	ctxs := [2]context.Context{}
	cancels := [2]context.CancelFunc{}
	var wg sync.WaitGroup
	stopped := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
	for i := range 2 {
		ctxs[i], cancels[i] = context.WithCancel(context.Background())
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer close(stopped[i])
			own := valkeytest.Client(t)
			defer own.Close() // as the service's "close clients" step right after "stop jobs"
			_ = valkeyx.Periodic(ctxs[i], own, name, 50*time.Millisecond, func(context.Context) error {
				if active.Add(1) > 1 {
					overlap.Add(1)
				}
				time.Sleep(5 * time.Millisecond)
				active.Add(-1)
				runs[i].Add(1)
				return nil
			})
		}()
	}
	time.Sleep(time.Second)
	a, b := runs[0].Load(), runs[1].Load()
	if (a == 0) == (b == 0) {
		t.Fatalf("want exactly one leader, runs %d and %d", a, b)
	}
	leader := 0
	if b > 0 {
		leader = 1
	}
	cancels[leader]()
	<-stopped[leader]
	if v, _ := cl.Do(context.Background(), cl.B().Get().Key("lease:{"+name+"}").Build()).ToString(); v != "" {
		t.Fatal("lease still held after the leader returned")
	}
	standby := 1 - leader
	before := runs[standby].Load()
	// The leader released the lease on the way out, so the standby leads at its next
	// try, well before the lease would have expired.
	deadline := time.Now().Add(valkeyx.LeaseRenew + time.Second)
	for runs[standby].Load() == before && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if runs[standby].Load() == before {
		t.Fatal("standby did not take over")
	}
	cancels[standby]()
	wg.Wait()
	if overlap.Load() != 0 {
		t.Fatalf("%d overlapping runs", overlap.Load())
	}
}
