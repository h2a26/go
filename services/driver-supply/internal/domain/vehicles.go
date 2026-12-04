package domain

import "github.com/h2a26/go/internal/driverstate"

// VehicleState is a vehicle's state.
type VehicleState string

const (
	VehiclePending  VehicleState = "PENDING"
	VehicleActive   VehicleState = "ACTIVE"
	VehicleInactive VehicleState = "INACTIVE"
)

// Vehicle is a driver's vehicle.
type Vehicle struct {
	ID, DriverID, Plate string
	Make, Model, Colour string
	Year, Seats         int
	Tiers               []string
	State               VehicleState
}

// TierMask encodes the vehicle's tiers for drv:{id}.
func (v Vehicle) TierMask() uint32 { return driverstate.TierMask(v.Tiers...) }

// VehicleTiers derives the tiers a vehicle may serve from its age and passenger seats.
// Illustrative rules until REG-02 and the per-city tier config exist (FSD open question 1):
// car ≤ 15 years and ≥ 4 seats; car_plus ≤ 5 years and ≥ 4 seats; car_xl ≤ 15 years and ≥ 6 seats.
func VehicleTiers(year, seats int, today Date) []string {
	age := today.Y - year
	var t []string
	if age > 15 || age < -1 || seats < 4 {
		return t
	}
	t = append(t, "car")
	if age <= 5 {
		t = append(t, "car_plus")
	}
	if seats >= 6 {
		t = append(t, "car_xl")
	}
	return t
}
