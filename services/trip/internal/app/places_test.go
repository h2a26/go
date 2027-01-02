package app

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	dispatchv1 "github.com/h2a26/go/gen/rh/dispatch/v1"
	"github.com/h2a26/go/services/trip/internal/domain"
)

// fakePlaces knows the quote's two points; stuck never answers until the deadline.
type fakePlaces struct {
	err   error
	stuck bool
}

var atPickup, atDropoff = domain.Place{Name: "Suria KLCC", Street: "Jalan Ampang", Area: "Kampung Cendana"}, domain.Place{Name: "The Sphere", Area: "Bangsar South"}

func (f fakePlaces) PlaceAt(ctx context.Context, p domain.LatLng) (domain.Place, error) {
	if f.stuck {
		<-ctx.Done()
		return domain.Place{}, ctx.Err()
	}
	if f.err != nil {
		return domain.Place{}, f.err
	}
	if p == (domain.LatLng{LatE7: 31_578_000, LngE7: 1_017_119_000}) {
		return atPickup, nil
	}
	return atDropoff, nil
}

func TestATripKeepsTheNamesOfItsPoints(t *testing.T) {
	s, st, _ := newService()
	s.Places = fakePlaces{}
	tr := named(t, s)
	if got, err := s.Store.Trip(context.Background(), tr.ID); err != nil || got.PickupPlace != atPickup || got.DropoffPlace != atDropoff {
		t.Fatalf("%+v %v", got, err)
	}
	// Dispatch gets the areas and nothing finer: the driver has not accepted yet.
	for _, e := range st.st.events {
		if j, ok := e.Payload.(*dispatchv1.JobRequested); ok {
			if j.GetPickupAreaName() != "Kampung Cendana" || j.GetDropoffAreaName() != "Bangsar South" ||
				strings.Contains(j.String(), "Suria") || strings.Contains(j.String(), "Sphere") || strings.Contains(j.String(), "Jalan") {
				t.Fatalf("%v", j)
			}
			return
		}
	}
	t.Fatal("no JobRequested")
}

func TestBookingWorksWithoutNames(t *testing.T) {
	for name, p := range map[string]Places{"none": nil, "maps down": fakePlaces{err: errors.New("down")}, "maps slow": fakePlaces{stuck: true}} {
		t.Run(name, func(t *testing.T) {
			s, _, _ := newService()
			s.Places = p
			from := time.Now()
			tr := named(t, s)
			if tr.PickupPlace != (domain.Place{}) || tr.DropoffPlace != (domain.Place{}) {
				t.Fatalf("%+v", tr)
			}
			if d := time.Since(from); d > 2*placesTimeout {
				t.Fatalf("booking waited %s for a name", d)
			}
		})
	}
}

func named(t *testing.T, s *Service) *domain.Trip {
	t.Helper()
	tr, err := s.CreateTrip(context.Background(), CreateTrip{RequestID: "k", RiderID: "r1", QuoteID: "q1", PaymentMethod: "CASH"})
	if err != nil {
		t.Fatal(err)
	}
	return tr
}
