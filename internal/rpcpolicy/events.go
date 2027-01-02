package rpcpolicy

import (
	"google.golang.org/protobuf/proto"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	dispatchv1 "github.com/h2a26/go/gen/rh/dispatch/v1"
	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	identityv1 "github.com/h2a26/go/gen/rh/identity/v1"
	ledgerv1 "github.com/h2a26/go/gen/rh/ledger/v1"
	locationv1 "github.com/h2a26/go/gen/rh/location/v1"
	mapsv1 "github.com/h2a26/go/gen/rh/maps/v1"
	opsv1 "github.com/h2a26/go/gen/rh/ops/v1"
	paramsv1 "github.com/h2a26/go/gen/rh/params/v1"
	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
)

// EventProducers names, per topic, the services whose events consumers accept (threat
// model TM-22): a record whose CloudEvents source is not listed goes to the consumer's
// DLQ without being applied. With MSK, IAM produce ACLs enforce the same table at the
// broker (AWS deployment phase). Topics nobody consumes yet are absent.
var EventProducers = map[string][]string{
	"location.driver.ping.v1":       {DeviceGateway}, // tools/pingsend and fleetsim stand in for the gateway
	"device.outbound.v1":            {Trip, Dispatch, Location, TrustSafety, DriverSupply},
	"device.delivery.acked.v1":      {DeviceGateway},
	"dispatch.job.requested.v1":     {Trip, Dispatch}, // dispatch's own region mailbox
	"dispatch.offer.lifecycle.v1":   {Dispatch},
	"dispatch.decision.logged.v1":   {Dispatch},
	"trip.trip.lifecycle.v1":        {Trip},
	"supply.driver.status.v1":       {DriverSupply},
	"identity.account.lifecycle.v1": {Identity},
	"identity.session.revoked.v1":   {Identity},
	"pricing.surge.updated.v1":      {Pricing},
	"pricing.promo.lifecycle.v1":    {Pricing},
	"maps.trace.matched.v1":         {Maps},
	"payment.charge.lifecycle.v1":   {Payments},
	"payment.account.status.v1":     {Payments},
	"payment.settlement.v1":         {Payments},
	"payment.payout.lifecycle.v1":   {Payments},
	"ledger.journal.posted.v1":      {Ledger},
	"ops.audit.v1":                  {OpsBFF},
	"safety.case.lifecycle.v1":      {TrustSafety},
	"safety.ridecheck.trips.v1":     {TrustSafety},                                                                    // internal: ride check's trips, co-partitioned with the pings
	"safety.sos.fallback.v1":        {RiderBFF, DriverBFF},                                                            // only when trust-safety cannot take an SOS
	"platform.params.activated.v1":  {Trip, DriverSupply, Pricing, Dispatch, Payments, Identity, TrustSafety, Ledger}, // maps has no outbox: NOTIFY only
}

// EventTypes is what each topic carries. tools/sysmap checks it against the services'
// source and draws the event catalog (docs/02-hla/system-map.md) from it.
var EventTypes = map[string][]proto.Message{
	"location.driver.ping.v1":     {&locationv1.LocationPing{}},
	"device.outbound.v1":          {&devicev1.OutboundMessage{}},
	"device.delivery.acked.v1":    {&devicev1.DeliveryAcked{}},
	"dispatch.job.requested.v1":   {&dispatchv1.JobRequested{}, &dispatchv1.JobCancelled{}, &dispatchv1.OfferClosed{}, &dispatchv1.OfferDelivered{}},
	"dispatch.offer.lifecycle.v1": {&dispatchv1.OfferSent{}, &dispatchv1.OfferAccepted{}, &dispatchv1.OfferDeclined{}, &dispatchv1.OfferExpired{}, &dispatchv1.OfferWithdrawn{}, &dispatchv1.NoDriverFound{}},
	"dispatch.decision.logged.v1": {&dispatchv1.DecisionLogged{}},
	"trip.trip.lifecycle.v1": {&tripv1.TripRequested{}, &tripv1.DriverAssigned{}, &tripv1.DriverArrived{}, &tripv1.DriverUnassigned{},
		&tripv1.TripStarted{}, &tripv1.TripCompleted{}, &tripv1.FareFinalized{}, &tripv1.TripCancelled{}},
	"supply.driver.status.v1": {&supplyv1.DriverApproved{}, &supplyv1.DriverSuspended{}, &supplyv1.DriverReactivated{}, &supplyv1.DriverDeactivated{},
		&supplyv1.DriverWentOnline{}, &supplyv1.DriverWentOffline{}, &supplyv1.DriverAttributesChanged{}, &supplyv1.DocumentExpiring{},
		&supplyv1.DocumentExpired{}, &supplyv1.ServiceTypesChanged{}},
	"identity.account.lifecycle.v1": {&identityv1.AccountCreated{}, &identityv1.AccountLocked{}},
	"identity.session.revoked.v1":   {&identityv1.SessionRevoked{}},
	"pricing.surge.updated.v1":      {&pricingv1.SurgeUpdated{}},
	"pricing.promo.lifecycle.v1": {&pricingv1.PromoRedeemed{}, &pricingv1.PromoConsumed{}, &pricingv1.PromoReleased{},
		&pricingv1.VoucherIssued{}, &pricingv1.VoucherConsumed{}, &pricingv1.VoucherExpired{}, &pricingv1.VoucherCancelled{}},
	"maps.trace.matched.v1": {&mapsv1.TraceMatched{}},
	"payment.charge.lifecycle.v1": {&paymentsv1.ChargeAuthorized{}, &paymentsv1.ChargeCaptured{}, &paymentsv1.ChargeFailed{}, &paymentsv1.ChargeVoided{},
		&paymentsv1.Refunded{}, &paymentsv1.ItemWrittenOff{}, &paymentsv1.DriverDebtPaid{}, &paymentsv1.ChargebackOpened{}, &paymentsv1.ChargebackClosed{}},
	"payment.account.status.v1": {&paymentsv1.RiderOutstandingChanged{}, &paymentsv1.DriverDebtStatusChanged{}},
	"payment.settlement.v1":     {&paymentsv1.SettlementBatchReconciled{}, &paymentsv1.BankLineReconciled{}},
	"payment.payout.lifecycle.v1": {&paymentsv1.BankAccountChanged{}, &paymentsv1.PayoutRequested{}, &paymentsv1.PayoutSettled{}, &paymentsv1.PayoutFailed{},
		&paymentsv1.PayoutReturned{}, &paymentsv1.RefundSent{}, &paymentsv1.RefundTransferSettled{}, &paymentsv1.RefundRedirected{}},
	"ledger.journal.posted.v1": {&ledgerv1.JournalPosted{}},
	"ops.audit.v1":             {&opsv1.AuditRecorded{}},
	"safety.case.lifecycle.v1": {&safetyv1.SosRaised{}, &safetyv1.CaseOpened{}, &safetyv1.CaseResolved{}, &safetyv1.RiskFlagged{},
		&safetyv1.RideCheckEscalated{}},
	"safety.ridecheck.trips.v1":    {&safetyv1.RideTripStarted{}, &safetyv1.RideTripEnded{}},
	"safety.sos.fallback.v1":       {&safetyv1.SosFallback{}},
	"platform.params.activated.v1": {&paramsv1.ParamsActivated{}},
}
