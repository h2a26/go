package postgres

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/trip/internal/app"
)

// FareListener is the app.FareWaiter on LISTEN trip_fare: one connection per instance
// fans each settled trip out to the CompleteTrip calls waiting for it, whichever instance
// finalised the fare.
type FareListener struct {
	Pool *pgxpool.Pool

	mu      sync.Mutex
	waiters map[string][]chan struct{}
}

var _ app.FareWaiter = (*FareListener)(nil)

// Watch implements app.FareWaiter.
func (l *FareListener) Watch(tripID string) (<-chan struct{}, func()) {
	ch := make(chan struct{})
	l.mu.Lock()
	if l.waiters == nil {
		l.waiters = map[string][]chan struct{}{}
	}
	l.waiters[tripID] = append(l.waiters[tripID], ch)
	l.mu.Unlock()
	return ch, func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		ws := l.waiters[tripID]
		for i, w := range ws {
			if w == ch {
				ws = append(ws[:i], ws[i+1:]...)
				break
			}
		}
		if len(ws) == 0 {
			delete(l.waiters, tripID)
		} else {
			l.waiters[tripID] = ws
		}
	}
}

func (l *FareListener) settled(tripID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, w := range l.waiters[tripID] {
		close(w)
	}
	delete(l.waiters, tripID)
}

// Run listens until ctx ends, reconnecting after a lost connection. A notification missed
// while reconnecting only means CompleteTrip answers "pending" after its wait.
func (l *FareListener) Run(ctx context.Context) error {
	for ctx.Err() == nil {
		if err := l.listen(ctx); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "fare listener lost its connection", obs.Err(err))
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
	}
	return nil
}

func (l *FareListener) listen(ctx context.Context) error {
	conn, err := pgx.ConnectConfig(ctx, l.Pool.Config().ConnConfig.Copy())
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if _, err := conn.Exec(ctx, "LISTEN "+FareChannel); err != nil {
		return err
	}
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		l.settled(n.Payload)
	}
}
