package app

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/trip/internal/domain"
)

// placesTimeout is all a booking waits for the names of its points.
const placesTimeout = 300 * time.Millisecond

// names asks what the pickup and the drop-off are called (trip TSD §5.9). A booking never fails
// for it: without an answer the trip has no names. Names are personal data and never logged.
func (s *Service) names(ctx context.Context, q domain.Quote) (pickup, dropoff domain.Place) {
	if s.Places == nil {
		return domain.Place{}, domain.Place{}
	}
	ctx, cancel := context.WithTimeout(ctx, placesTimeout)
	defer cancel()
	at := func(p domain.LatLng) domain.Place {
		v, err := s.Places.PlaceAt(ctx, p)
		if err != nil {
			slog.WarnContext(ctx, "a trip's point has no name", obs.Err(err))
			return domain.Place{}
		}
		return v
	}
	var wg sync.WaitGroup
	wg.Go(func() { pickup = at(q.Pickup) })
	dropoff = at(q.Dropoff)
	wg.Wait()
	return pickup, dropoff
}
