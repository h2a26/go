// Package rpcpolicy is who may call which RPC (ADR-0017, threat model TM-20/23): one
// table for the whole system, so the call graph is reviewed in one place. Each service
// enforces its own part with grpcx (mtls mode); tools/meshpolicy turns the same tables
// into Istio AuthorizationPolicy for the mesh. An RPC that is not listed is denied.
//
// Callers are service names (their SPIFFE service accounts). Staff lists the staff roles
// that may make the call through ops-bff (FSD Ops Console §1, ops-bff's route table).
package rpcpolicy

import (
	"maps"
	"slices"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	dispatchv1 "github.com/h2a26/go/gen/rh/dispatch/v1"
	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	identityv1 "github.com/h2a26/go/gen/rh/identity/v1"
	ledgerv1 "github.com/h2a26/go/gen/rh/ledger/v1"
	locationv1 "github.com/h2a26/go/gen/rh/location/v1"
	mapsv1 "github.com/h2a26/go/gen/rh/maps/v1"
	paramsv1 "github.com/h2a26/go/gen/rh/params/v1"
	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/internal/grpcx"
)

// Services.
const (
	Trip          = "trip"
	Identity      = "identity"
	DriverSupply  = "driver-supply"
	Location      = "location"
	Maps          = "maps"
	Pricing       = "pricing"
	Dispatch      = "dispatch"
	DeviceGateway = "device-gateway"
	PushRouter    = "push-router"
	Ledger        = "ledger"
	Payments      = "payments"
	TrustSafety   = "trust-safety"
	RiderBFF      = "rider-bff"
	DriverBFF     = "driver-bff"
	OpsBFF        = grpcx.OpsBFF
)

// Staff roles (FSD Ops Console §1).
const (
	CSL1       = "cs_l1"
	CSL2       = "cs_l2"
	Onboarding = "onboarding_reviewer"
	Safety     = "safety_agent"
	SafetyLead = "safety_lead" // in-house, on call (SAF-BR-12)
	Finance    = "finance"
	CityOps    = "city_ops"
	Admin      = "admin"
)

func callers(c ...string) grpcx.Rule { return grpcx.Rule{Callers: c} }

// finance keeps the books (FSD Ops Console §1, PAY-BR-21..23).
var finance = []string{Finance}

// tripReaders may open a trip in the ops console.
var tripReaders = []string{CSL1, CSL2, Safety, SafetyLead, Finance, CityOps}

// safetyStaff work safety cases (SAF-BR-12); lead-only actions are checked in trust-safety.
var safetyStaff = []string{Safety, SafetyLead}

// refunders may request, review and read refunds (OPS-FR-04).
var refunders = []string{CSL1, CSL2, Finance}

// holders may hold a driver's payouts at once (PAY-BR-29); only Finance releases.
var holders = []string{Finance, SafetyLead}

var tables = map[string]grpcx.Policy{
	Trip: {
		tripv1.TripService_CreateTrip_FullMethodName:          callers(RiderBFF),
		tripv1.TripService_CancelPreview_FullMethodName:       callers(RiderBFF),
		tripv1.TripService_GetTrip_FullMethodName:             {Callers: []string{RiderBFF, DriverBFF, DeviceGateway, Dispatch, Location, Payments, TrustSafety}, Staff: tripReaders},
		tripv1.TripService_GetActiveTrip_FullMethodName:       callers(RiderBFF, DriverBFF, DeviceGateway),
		tripv1.TripService_ListRiderTrips_FullMethodName:      callers(RiderBFF),
		tripv1.TripService_GetLiveRoute_FullMethodName:        callers(RiderBFF, DriverBFF, TrustSafety), // trust-safety: the arrival time on a shared trip
		tripv1.TripService_GetNavigation_FullMethodName:       callers(DriverBFF),
		tripv1.TripService_GetFareInputs_FullMethodName:       callers(Payments, TrustSafety), // trust-safety: the planned route for ride check
		tripv1.TripService_GetActiveAssignment_FullMethodName: callers(Location),
		tripv1.TripService_CancelTrip_FullMethodName:          {Callers: []string{RiderBFF, DriverBFF}, Staff: []string{CSL2, Safety}},
		tripv1.TripService_AssignDriver_FullMethodName:        callers(Dispatch),
		tripv1.TripService_MarkArrived_FullMethodName:         callers(DriverBFF),
		tripv1.TripService_StartTrip_FullMethodName:           callers(DriverBFF),
		tripv1.TripService_CompleteTrip_FullMethodName:        callers(DriverBFF),
	},
	Identity: {
		identityv1.IdentityService_StartOtp_FullMethodName:       callers(RiderBFF, DriverBFF),
		identityv1.IdentityService_VerifyOtp_FullMethodName:      callers(RiderBFF, DriverBFF),
		identityv1.IdentityService_Refresh_FullMethodName:        callers(RiderBFF, DriverBFF),
		identityv1.IdentityService_Logout_FullMethodName:         callers(RiderBFF, DriverBFF),
		identityv1.IdentityService_ConfirmDevice_FullMethodName:  callers(DriverSupply),
		identityv1.IdentityService_StartStepUp_FullMethodName:    callers(RiderBFF, DriverBFF),
		identityv1.IdentityService_CompleteStepUp_FullMethodName: callers(RiderBFF, DriverBFF),
		identityv1.IdentityService_GetProfile_FullMethodName:     callers(RiderBFF),
		identityv1.IdentityService_UpdateProfile_FullMethodName:  callers(RiderBFF),
		// The name of the rider on the driver's own trip, which only that BFF knows (identity TSD §5.9).
		identityv1.IdentityService_GetRiderName_FullMethodName: callers(DriverBFF),
	},
	DriverSupply: {
		supplyv1.DriverSupplyService_UpsertProfile_FullMethodName:       callers(DriverBFF),
		supplyv1.DriverSupplyService_SubmitDocument_FullMethodName:      callers(DriverBFF),
		supplyv1.DriverSupplyService_ListDocumentKinds_FullMethodName:   callers(DriverBFF),
		supplyv1.DriverSupplyService_CreateUploadUrl_FullMethodName:     callers(DriverBFF),
		supplyv1.DriverSupplyService_GetTraining_FullMethodName:         callers(DriverBFF),
		supplyv1.DriverSupplyService_GetTerms_FullMethodName:            callers(DriverBFF),
		supplyv1.DriverSupplyService_SubmitAppeal_FullMethodName:        callers(DriverBFF),
		supplyv1.DriverSupplyService_AddVehicle_FullMethodName:          callers(DriverBFF),
		supplyv1.DriverSupplyService_ListVehicles_FullMethodName:        callers(DriverBFF),
		supplyv1.DriverSupplyService_GetServiceTypes_FullMethodName:     callers(DriverBFF),
		supplyv1.DriverSupplyService_SetServiceTypeOff_FullMethodName:   callers(DriverBFF),
		supplyv1.DriverSupplyService_SearchVehicleModels_FullMethodName: callers(DriverBFF),
		supplyv1.DriverSupplyService_ListColours_FullMethodName:         callers(DriverBFF),
		supplyv1.DriverSupplyService_AcceptTerms_FullMethodName:         callers(DriverBFF),
		supplyv1.DriverSupplyService_CompleteTraining_FullMethodName:    callers(DriverBFF),
		supplyv1.DriverSupplyService_SubmitForReview_FullMethodName:     callers(DriverBFF),
		supplyv1.DriverSupplyService_StartLiveness_FullMethodName:       callers(DriverBFF),
		supplyv1.DriverSupplyService_CompleteLiveness_FullMethodName:    callers(DriverBFF),
		supplyv1.DriverSupplyService_SetPreferences_FullMethodName:      callers(DriverBFF),
		supplyv1.DriverSupplyService_GoOnline_FullMethodName:            callers(DriverBFF),
		supplyv1.DriverSupplyService_GoOffline_FullMethodName:           callers(DriverBFF),
		supplyv1.DriverSupplyService_GetDriver_FullMethodName:           {Callers: []string{DriverBFF}, Staff: []string{CSL1, CSL2, Onboarding, Safety, SafetyLead}},
		supplyv1.DriverSupplyService_CheckLegalName_FullMethodName:      callers(Payments),
		supplyv1.DriverSupplyService_GetDriverCard_FullMethodName:       {Callers: []string{RiderBFF}, Staff: []string{CSL1, CSL2, Onboarding, Safety, Finance, CityOps}},
		supplyv1.DriverSupplyService_GetOnlineStatus_FullMethodName:     callers(Dispatch, Location, DeviceGateway),
		supplyv1.DriverSupplyService_SetOffline_FullMethodName:          callers(Dispatch),
		supplyv1.DriverSupplyService_ListReviewQueue_FullMethodName:     {Staff: []string{Onboarding}},
		supplyv1.DriverSupplyService_ReviewDocument_FullMethodName:      {Staff: []string{Onboarding}},
		supplyv1.DriverSupplyService_GetDocumentPhotos_FullMethodName:   {Staff: []string{Onboarding}},
		supplyv1.DriverSupplyService_RejectDriver_FullMethodName:        {Staff: []string{Onboarding}},
		supplyv1.DriverSupplyService_ListAppeals_FullMethodName:         {Staff: []string{SafetyLead}},
		supplyv1.DriverSupplyService_DecideAppeal_FullMethodName:        {Staff: []string{SafetyLead}},
		supplyv1.DriverSupplyService_SuspendDriver_FullMethodName:       {Staff: []string{Safety}},
		supplyv1.DriverSupplyService_DeactivateDriver_FullMethodName:    {Staff: []string{Safety}},
		supplyv1.DriverSupplyService_ReactivateDriver_FullMethodName:    {Staff: []string{Safety}},
	},
	Location: {
		locationv1.LocationService_Nearby_FullMethodName:       callers(Dispatch),
		locationv1.LocationService_NearbySupply_FullMethodName: callers(Pricing),
		// rider-bff: the driver's point on a live share page (SAF-FR-04).
		locationv1.LocationService_GetPosition_FullMethodName: callers(Trip, RiderBFF),
		// trust-safety: the trace copied into a safety case (SAF-BR-13).
		locationv1.LocationService_GetTrace_FullMethodName:    callers(Trip, TrustSafety),
		locationv1.LocationService_GetViewport_FullMethodName: callers(RiderBFF),
	},
	Maps: {
		mapsv1.MapsService_Route_FullMethodName:          callers(Pricing, Trip), // trip: the live route
		mapsv1.MapsService_Matrix_FullMethodName:         callers(Pricing, Dispatch),
		mapsv1.MapsService_MatchTrace_FullMethodName:     callers(Trip),
		mapsv1.MapsService_LookupZones_FullMethodName:    callers(Pricing),
		mapsv1.MapsService_ListCityCells_FullMethodName:  callers(Pricing),
		mapsv1.MapsService_Autocomplete_FullMethodName:   callers(RiderBFF),
		mapsv1.MapsService_ReverseGeocode_FullMethodName: callers(RiderBFF, DriverBFF, Trip), // trip: the names of its points
		mapsv1.MapsService_ListPlaces_FullMethodName:     callers(RiderBFF),
		mapsv1.MapsService_SavePlace_FullMethodName:      callers(RiderBFF),
		mapsv1.MapsService_DeletePlace_FullMethodName:    callers(RiderBFF),
	},
	Pricing: {
		pricingv1.PricingService_CreateQuotes_FullMethodName:           callers(RiderBFF),
		pricingv1.PricingService_GetCatalog_FullMethodName:             callers(RiderBFF, DriverBFF),
		pricingv1.PricingService_GetServiceTypeRegistry_FullMethodName: callers(DriverSupply, Location),
		pricingv1.PricingService_ClaimQuote_FullMethodName:             callers(Trip),
		pricingv1.PricingService_GetQuoteKeys_FullMethodName:           callers(Trip),
		pricingv1.PricingService_FinalizeFare_FullMethodName:           callers(Trip),
		pricingv1.PricingService_ReviewFare_FullMethodName:             callers(Payments),
		pricingv1.PricingService_ListVouchers_FullMethodName:           callers(RiderBFF),
		pricingv1.PricingService_CancelVoucher_FullMethodName:          callers(Payments),
		pricingv1.PricingService_GetFeeSchedule_FullMethodName:         callers(Trip),
		pricingv1.PricingService_GetSurgeMap_FullMethodName:            {Callers: []string{DriverBFF}, Staff: []string{CityOps, Safety}},
	},
	Dispatch: {
		dispatchv1.DispatchService_AcceptOffer_FullMethodName:    callers(DriverBFF),
		dispatchv1.DispatchService_DeclineOffer_FullMethodName:   callers(DriverBFF),
		dispatchv1.DispatchService_GetActiveOffer_FullMethodName: callers(DriverBFF, DeviceGateway),
		dispatchv1.DispatchService_ExplainJob_FullMethodName:     {Staff: tripReaders},
	},
	DeviceGateway: {
		devicev1.GatewayInternalService_Deliver_FullMethodName:    callers(PushRouter, DeviceGateway),
		devicev1.GatewayInternalService_Disconnect_FullMethodName: callers(DeviceGateway),
	},
	Ledger: {
		ledgerv1.LedgerService_GetEarnings_FullMethodName:        callers(DriverBFF),
		ledgerv1.LedgerService_GetDriverStatement_FullMethodName: callers(DriverBFF),
		ledgerv1.LedgerService_GetDriverPosition_FullMethodName:  callers(DriverBFF, Payments),
		// The ledger of record (TSD §5.12) is Finance's; four-eyes is checked in the ledger.
		ledgerv1.LedgerService_ProposeAdjustment_FullMethodName: {Staff: finance},
		ledgerv1.LedgerService_ApproveAdjustment_FullMethodName: {Staff: finance},
		ledgerv1.LedgerService_RejectAdjustment_FullMethodName:  {Staff: finance},
		ledgerv1.LedgerService_ListAdjustments_FullMethodName:   {Staff: finance},
		ledgerv1.LedgerService_GetTrialBalance_FullMethodName:   {Staff: finance},
		ledgerv1.LedgerService_GetStatements_FullMethodName:     {Staff: finance},
		ledgerv1.LedgerService_GetAccountHistory_FullMethodName: {Staff: finance},
		ledgerv1.LedgerService_GetJournal_FullMethodName:        {Staff: finance},
		ledgerv1.LedgerService_ListDays_FullMethodName:          {Staff: finance},
		ledgerv1.LedgerService_ProposeMonthClose_FullMethodName: {Staff: finance},
		ledgerv1.LedgerService_ApproveMonthClose_FullMethodName: {Staff: finance},
		ledgerv1.LedgerService_ListMonths_FullMethodName:        {Staff: finance},
		ledgerv1.LedgerService_LookupJournals_FullMethodName:    callers(Payments),
		ledgerv1.LedgerService_ReportReconStatus_FullMethodName: callers(Payments),
		ledgerv1.LedgerService_GetPayables_FullMethodName:       callers(Payments),
	},
	Payments: {
		paymentsv1.PaymentsService_CreateSetupSession_FullMethodName: callers(RiderBFF),
		paymentsv1.PaymentsService_ConfirmMethod_FullMethodName:      callers(RiderBFF),
		paymentsv1.PaymentsService_ListMethods_FullMethodName:        callers(RiderBFF),
		paymentsv1.PaymentsService_RemoveMethod_FullMethodName:       callers(RiderBFF),
		paymentsv1.PaymentsService_SetDefault_FullMethodName:         callers(RiderBFF),
		paymentsv1.PaymentsService_GetTripPayment_FullMethodName:     callers(RiderBFF),
		paymentsv1.PaymentsService_GetOutstanding_FullMethodName:     callers(RiderBFF),
		paymentsv1.PaymentsService_PayOutstanding_FullMethodName:     callers(RiderBFF),
		paymentsv1.PaymentsService_CreateCheckout_FullMethodName:     callers(RiderBFF, DriverBFF),
		paymentsv1.PaymentsService_GetCheckout_FullMethodName:        callers(RiderBFF, DriverBFF),
		// Refunds (OPS-FR-04): limits by role are payments' check, not the mesh's.
		paymentsv1.PaymentsService_RequestRefund_FullMethodName:         {Callers: []string{RiderBFF}, Staff: refunders},
		paymentsv1.PaymentsService_ReviewRefund_FullMethodName:          {Staff: refunders},
		paymentsv1.PaymentsService_GetRefund_FullMethodName:             {Callers: []string{RiderBFF}, Staff: refunders},
		paymentsv1.PaymentsService_ListRefunds_FullMethodName:           {Callers: []string{RiderBFF}, Staff: refunders},
		paymentsv1.PaymentsService_ListRefundReasons_FullMethodName:     {Callers: []string{RiderBFF}, Staff: refunders},
		paymentsv1.PaymentsService_ListInstructions_FullMethodName:      {Staff: finance},
		paymentsv1.PaymentsService_ListSettlementBatches_FullMethodName: {Staff: finance},
		paymentsv1.PaymentsService_ListBreaks_FullMethodName:            {Staff: finance},
		paymentsv1.PaymentsService_ResolveBreak_FullMethodName:          {Staff: finance},
		paymentsv1.PaymentsService_RunReconciliation_FullMethodName:     {Staff: finance},
		paymentsv1.PaymentsService_GetBankAccount_FullMethodName:        callers(RiderBFF, DriverBFF),
		paymentsv1.PaymentsService_SetBankAccount_FullMethodName:        callers(RiderBFF, DriverBFF),
		paymentsv1.PaymentsService_ListPayouts_FullMethodName:           {Callers: []string{DriverBFF}, Staff: finance},
		paymentsv1.PaymentsService_PlaceHold_FullMethodName:             {Staff: holders},
		paymentsv1.PaymentsService_RequestHoldRelease_FullMethodName:    {Staff: finance},
		paymentsv1.PaymentsService_ApproveHoldRelease_FullMethodName:    {Staff: finance},
		paymentsv1.PaymentsService_ListHolds_FullMethodName:             {Staff: holders},
		// Chargebacks are Finance's (PAY-BR-33, 34).
		paymentsv1.PaymentsService_ListChargebacks_FullMethodName:     {Staff: finance},
		paymentsv1.PaymentsService_GetChargeback_FullMethodName:       {Staff: finance},
		paymentsv1.PaymentsService_SubmitChargeback_FullMethodName:    {Staff: finance},
		paymentsv1.PaymentsService_AcceptChargeback_FullMethodName:    {Staff: finance},
		paymentsv1.PaymentsService_ConvertRefundToBank_FullMethodName: callers(RiderBFF),
	},
}

func init() {
	tables[TrustSafety] = grpcx.Policy{
		safetyv1.SafetyService_RaiseSos_FullMethodName:          callers(RiderBFF, DriverBFF),
		safetyv1.SafetyService_RespondRideCheck_FullMethodName:  callers(RiderBFF, DriverBFF),
		safetyv1.SafetyService_ReportIssue_FullMethodName:       callers(RiderBFF, DriverBFF),
		safetyv1.SafetyService_ReportLostItem_FullMethodName:    callers(RiderBFF),
		safetyv1.SafetyService_BlockDriver_FullMethodName:       callers(RiderBFF),
		safetyv1.SafetyService_GetBlocks_FullMethodName:         callers(Dispatch),
		safetyv1.SafetyService_CreateShareLink_FullMethodName:   callers(RiderBFF),
		safetyv1.SafetyService_RevokeShareLink_FullMethodName:   callers(RiderBFF),
		safetyv1.SafetyService_ResolveShareLink_FullMethodName:  callers(RiderBFF),
		safetyv1.SafetyService_CheckRisk_FullMethodName:         callers(DriverSupply, Payments),
		safetyv1.SafetyService_ListCases_FullMethodName:         {Staff: safetyStaff},
		safetyv1.SafetyService_GetCase_FullMethodName:           {Staff: safetyStaff},
		safetyv1.SafetyService_AssignCase_FullMethodName:        {Staff: safetyStaff},
		safetyv1.SafetyService_AckCase_FullMethodName:           {Staff: safetyStaff},
		safetyv1.SafetyService_AddNote_FullMethodName:           {Staff: safetyStaff},
		safetyv1.SafetyService_ResolveCase_FullMethodName:       {Staff: safetyStaff},
		safetyv1.SafetyService_TakeAction_FullMethodName:        {Staff: safetyStaff},
		safetyv1.SafetyService_GetCaseEvidence_FullMethodName:   {Staff: safetyStaff},
		safetyv1.SafetyService_PlaceLegalHold_FullMethodName:    {Staff: []string{SafetyLead}},
		safetyv1.SafetyService_RenewLegalHold_FullMethodName:    {Staff: []string{SafetyLead}},
		safetyv1.SafetyService_LiftLegalHold_FullMethodName:     {Staff: []string{SafetyLead}},
		safetyv1.SafetyService_ListLegalHolds_FullMethodName:    {Staff: []string{SafetyLead}},
		safetyv1.SafetyService_RecordDataRequest_FullMethodName: {Staff: []string{SafetyLead}},
		safetyv1.SafetyService_MarkDisclosed_FullMethodName:     {Staff: []string{SafetyLead}},
		safetyv1.SafetyService_ListDataRequests_FullMethodName:  {Staff: []string{SafetyLead}},
		// Clearing an allegation's suspension is the safety lead's (SAF-BR-12).
		safetyv1.SafetyService_ClearFlag_FullMethodName: {Staff: []string{SafetyLead}},
	}
	subjects[TrustSafety] = authn.Subjects{
		safetyv1.SafetyService_RaiseSos_FullMethodName:         {Field: "user_id", NotFound: "TRIP_NOT_FOUND"},
		safetyv1.SafetyService_RespondRideCheck_FullMethodName: {Field: "user_id", NotFound: "RIDE_CHECK_NOT_FOUND"},
		safetyv1.SafetyService_ReportIssue_FullMethodName:      {Field: "user_id", NotFound: "TRIP_NOT_FOUND"},
		safetyv1.SafetyService_ReportLostItem_FullMethodName:   rider("rider_id", "TRIP_NOT_FOUND"),
		safetyv1.SafetyService_BlockDriver_FullMethodName:      rider("rider_id", "TRIP_NOT_FOUND"),
		safetyv1.SafetyService_CreateShareLink_FullMethodName:  rider("user_id", "TRIP_NOT_FOUND"),
		safetyv1.SafetyService_RevokeShareLink_FullMethodName:  rider("user_id", "TRIP_NOT_FOUND"),
	}
}

// ParamsOwners serve rh.params.v1.ParamsService for their parameter sets (ADR-0018).
var ParamsOwners = []string{Trip, DriverSupply, Maps, Pricing, Dispatch, Payments, Identity, TrustSafety, Ledger}

// Parameter sets are read by the roles that tune or audit them and changed only by admin,
// through ops-bff; four-eyes is enforced in the owning service (internal/params).
func init() {
	read := grpcx.Rule{Staff: []string{Admin, CityOps, Finance}}
	write := grpcx.Rule{Staff: []string{Admin}}
	for _, svc := range ParamsOwners {
		tables[svc][paramsv1.ParamsService_ListSets_FullMethodName] = read
		tables[svc][paramsv1.ParamsService_GetSet_FullMethodName] = read
		tables[svc][paramsv1.ParamsService_Propose_FullMethodName] = write
		tables[svc][paramsv1.ParamsService_Approve_FullMethodName] = write
		tables[svc][paramsv1.ParamsService_Reject_FullMethodName] = write
	}
	// The ledger's sets, the chart of accounts above all, are Finance's to change, not
	// admin's (PAY-BR-23).
	financeWrite := grpcx.Rule{Staff: []string{Finance}}
	tables[Ledger][paramsv1.ParamsService_Propose_FullMethodName] = financeWrite
	tables[Ledger][paramsv1.ParamsService_Approve_FullMethodName] = financeWrite
	tables[Ledger][paramsv1.ParamsService_Reject_FullMethodName] = financeWrite
}

// For returns the service's policy; a service without gRPC methods gets an empty one.
func For(service string) grpcx.Policy {
	p := grpcx.Policy{}
	maps.Copy(p, tables[service])
	return p
}

// Services lists the services with tables, sorted.
func Services() []string { return slices.Sorted(maps.Keys(tables)) }

// Roles of end users in access tokens.
const (
	Rider  = "rider"
	Driver = "driver"
)

func rider(field, notFound string) authn.Subject {
	return authn.Subject{Field: field, Role: Rider, NotFound: notFound}
}
func driver(field, notFound string) authn.Subject {
	return authn.Subject{Field: field, Role: Driver, NotFound: notFound}
}

// subjects say whose each user-facing RPC is (conventions §5.1, authn.Subject). An RPC
// with an empty Field checks the resource in the service (GetTrip: the rider or the
// current driver; GetTripPayment: the charge's rider).
var subjects = map[string]authn.Subjects{
	Trip: {
		tripv1.TripService_CreateTrip_FullMethodName:     rider("rider_id", "TRIP_NOT_FOUND"),
		tripv1.TripService_CancelPreview_FullMethodName:  rider("rider_id", "TRIP_NOT_FOUND"),
		tripv1.TripService_CancelTrip_FullMethodName:     {Field: "user_id", NotFound: "TRIP_NOT_FOUND"},
		tripv1.TripService_GetActiveTrip_FullMethodName:  {Field: "user_id", NotFound: "TRIP_NOT_FOUND"},
		tripv1.TripService_ListRiderTrips_FullMethodName: rider("rider_id", "TRIP_NOT_FOUND"),
		tripv1.TripService_GetLiveRoute_FullMethodName:   {Field: "user_id", NotFound: "TRIP_NOT_FOUND"},
		tripv1.TripService_GetNavigation_FullMethodName:  driver("driver_id", "TRIP_NOT_FOUND"),
		tripv1.TripService_GetTrip_FullMethodName:        {NotFound: "TRIP_NOT_FOUND"},
		tripv1.TripService_MarkArrived_FullMethodName:    driver("driver_id", "TRIP_NOT_FOUND"),
		tripv1.TripService_StartTrip_FullMethodName:      driver("driver_id", "TRIP_NOT_FOUND"),
		tripv1.TripService_CompleteTrip_FullMethodName:   driver("driver_id", "TRIP_NOT_FOUND"),
	},
	DriverSupply: {
		supplyv1.DriverSupplyService_UpsertProfile_FullMethodName:     driver("driver_id", "DRIVER_NOT_FOUND"),
		supplyv1.DriverSupplyService_SubmitDocument_FullMethodName:    driver("driver_id", "DRIVER_NOT_FOUND"),
		supplyv1.DriverSupplyService_CreateUploadUrl_FullMethodName:   driver("driver_id", "DRIVER_NOT_FOUND"),
		supplyv1.DriverSupplyService_SubmitAppeal_FullMethodName:      driver("driver_id", "DRIVER_NOT_FOUND"),
		supplyv1.DriverSupplyService_AddVehicle_FullMethodName:        driver("driver_id", "DRIVER_NOT_FOUND"),
		supplyv1.DriverSupplyService_ListVehicles_FullMethodName:      driver("driver_id", "DRIVER_NOT_FOUND"),
		supplyv1.DriverSupplyService_GetServiceTypes_FullMethodName:   driver("driver_id", "DRIVER_NOT_FOUND"),
		supplyv1.DriverSupplyService_SetServiceTypeOff_FullMethodName: driver("driver_id", "DRIVER_NOT_FOUND"),
		supplyv1.DriverSupplyService_AcceptTerms_FullMethodName:       driver("driver_id", "DRIVER_NOT_FOUND"),
		supplyv1.DriverSupplyService_CompleteTraining_FullMethodName:  driver("driver_id", "DRIVER_NOT_FOUND"),
		supplyv1.DriverSupplyService_SubmitForReview_FullMethodName:   driver("driver_id", "DRIVER_NOT_FOUND"),
		supplyv1.DriverSupplyService_StartLiveness_FullMethodName:     driver("driver_id", "DRIVER_NOT_FOUND"),
		supplyv1.DriverSupplyService_SetPreferences_FullMethodName:    driver("driver_id", "DRIVER_NOT_FOUND"),
		supplyv1.DriverSupplyService_GoOnline_FullMethodName:          driver("driver_id", "DRIVER_NOT_FOUND"),
		supplyv1.DriverSupplyService_GoOffline_FullMethodName:         driver("driver_id", "DRIVER_NOT_FOUND"),
		supplyv1.DriverSupplyService_GetDriver_FullMethodName:         driver("driver_id", "DRIVER_NOT_FOUND"),
		// The liveness session is the caller's own: driver-supply checks it.
		supplyv1.DriverSupplyService_CompleteLiveness_FullMethodName: {Role: Driver},
	},
	Payments: {
		paymentsv1.PaymentsService_CreateSetupSession_FullMethodName: rider("owner_id", "PAYMENT_METHOD_NOT_FOUND"),
		paymentsv1.PaymentsService_ConfirmMethod_FullMethodName:      rider("owner_id", "SETUP_SESSION_NOT_FOUND"),
		paymentsv1.PaymentsService_ListMethods_FullMethodName:        rider("owner_id", "PAYMENT_METHOD_NOT_FOUND"),
		paymentsv1.PaymentsService_RemoveMethod_FullMethodName:       rider("owner_id", "PAYMENT_METHOD_NOT_FOUND"),
		paymentsv1.PaymentsService_SetDefault_FullMethodName:         rider("owner_id", "PAYMENT_METHOD_NOT_FOUND"),
		paymentsv1.PaymentsService_GetTripPayment_FullMethodName:     rider("", "CHARGE_NOT_FOUND"),
		paymentsv1.PaymentsService_ListRefunds_FullMethodName:        rider("", "REFUND_NOT_FOUND"),
		paymentsv1.PaymentsService_GetOutstanding_FullMethodName:     rider("rider_id", "CHARGE_NOT_FOUND"),
		paymentsv1.PaymentsService_PayOutstanding_FullMethodName:     rider("rider_id", "CHARGE_NOT_FOUND"),
		// Riders and drivers alike; payments checks owner_type against the role.
		paymentsv1.PaymentsService_CreateCheckout_FullMethodName:    {Field: "owner_id", NotFound: "CHECKOUT_NOT_FOUND"},
		paymentsv1.PaymentsService_GetCheckout_FullMethodName:       {NotFound: "CHECKOUT_NOT_FOUND"},
		paymentsv1.PaymentsService_RequestRefund_FullMethodName:     rider("rider_id", "TRIP_NOT_REFUNDABLE"),
		paymentsv1.PaymentsService_GetRefund_FullMethodName:         rider("", "REFUND_NOT_FOUND"),
		paymentsv1.PaymentsService_ListRefundReasons_FullMethodName: {Role: Rider},
		// The owner is the token's subject, rider or driver (TSD §5.14).
		paymentsv1.PaymentsService_GetBankAccount_FullMethodName:      {NotFound: "BANK_ACCOUNT_NOT_FOUND"},
		paymentsv1.PaymentsService_SetBankAccount_FullMethodName:      {NotFound: "BANK_ACCOUNT_NOT_FOUND"},
		paymentsv1.PaymentsService_ListPayouts_FullMethodName:         driver("driver_id", "PAYOUT_NOT_FOUND"),
		paymentsv1.PaymentsService_ConvertRefundToBank_FullMethodName: rider("rider_id", "REFUND_NOT_FOUND"),
	},
	Ledger: {
		ledgerv1.LedgerService_GetEarnings_FullMethodName:        driver("driver_id", "DRIVER_NOT_FOUND"),
		ledgerv1.LedgerService_GetDriverStatement_FullMethodName: driver("driver_id", "DRIVER_NOT_FOUND"),
		ledgerv1.LedgerService_GetDriverPosition_FullMethodName:  driver("driver_id", "DRIVER_NOT_FOUND"),
	},
	Dispatch: {
		dispatchv1.DispatchService_AcceptOffer_FullMethodName:    driver("driver_id", "OFFER_NOT_FOUND"),
		dispatchv1.DispatchService_DeclineOffer_FullMethodName:   driver("driver_id", "OFFER_NOT_FOUND"),
		dispatchv1.DispatchService_GetActiveOffer_FullMethodName: driver("driver_id", "OFFER_NOT_FOUND"),
	},
	Pricing: {
		pricingv1.PricingService_CreateQuotes_FullMethodName: rider("rider_id", "QUOTE_NOT_FOUND"),
		pricingv1.PricingService_ListVouchers_FullMethodName: rider("rider_id", "VOUCHER_NOT_FOUND"),
		pricingv1.PricingService_GetSurgeMap_FullMethodName:  {Role: Driver},
	},
}

// SubjectsFor returns the service's user rules.
func SubjectsFor(service string) authn.Subjects {
	out := authn.Subjects{}
	maps.Copy(out, subjects[service])
	return out
}
