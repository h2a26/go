package rpcpolicy

// EventProducers names, per topic, the services whose events consumers accept (threat
// model TM-22): a record whose CloudEvents source is not listed goes to the consumer's
// DLQ without being applied. With MSK, IAM produce ACLs enforce the same table at the
// broker (AWS deployment phase). Topics nobody consumes yet are absent.
var EventProducers = map[string][]string{
	"location.driver.ping.v1":       {DeviceGateway}, // tools/pingsend and fleetsim stand in for the gateway
	"device.outbound.v1":            {Trip, Dispatch, Location, Payments, TrustSafety, DriverSupply},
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
