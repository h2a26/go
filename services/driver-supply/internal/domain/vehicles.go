package domain

// VehicleState is a vehicle's state.
type VehicleState string

const (
	VehiclePending  VehicleState = "PENDING"
	VehicleActive   VehicleState = "ACTIVE"
	VehicleInactive VehicleState = "INACTIVE"
)

// Vehicle is a driver's vehicle. Tiers are the service types its car rules allow
// (SVC-BR-02); whether the driver holds them is driver_service_types.
type Vehicle struct {
	ID, DriverID, Plate string
	Make, Model, Colour string
	ModelID, ColourCode string // catalog model and colour list (ADR-0020); empty for older rows
	Year, Seats         int
	Tiers               []string
	RulesVersion        string
	State               VehicleState
	PictureKey          string // filled when read for the driver; not stored
}
