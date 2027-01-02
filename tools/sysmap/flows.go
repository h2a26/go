package main

// flow is one complete flow, from the tap that starts it to the last thing it changes. A
// step names a real endpoint, RPC, event, phone message or job; compile refuses one that
// the source does not have, and adds what the source knows: the RPCs behind an endpoint and
// everybody who acts on an event.
type flow struct {
	ID, Title, Why string
	Steps          []step
}

type step struct {
	kind           string
	from, to, what string
	why            string
}

// The apps.
const (
	riderApp  = "rider app"
	driverApp = "driver app"
	console   = "ops console"
)

// tap is a request of an app: "METHOD /path" without /v1.
func tap(app, endpoint string) step { return step{kind: "tap", from: app, what: endpoint} }

// call is an RPC that a service makes while it works: "Service/Method".
func call(from, rpc, why string) step { return step{kind: "call", from: from, what: rpc, why: why} }

// event is an event a service writes; who acts on it is added.
func event(from, name string) step { return step{kind: "event", from: from, what: name} }

// phone is a message to an app, through push-router and device-gateway.
func phone(from, message string, apps ...string) step {
	to := ""
	for i, a := range apps {
		if i > 0 {
			to += ","
		}
		to += a
	}
	return step{kind: "phone", from: from, to: to, what: message}
}

// stream is a call of an app on its own connection to device-gateway.
func stream(app, rpc, why string) step { return step{kind: "stream", from: app, what: rpc, why: why} }

// job is a background job of a service, by its real name.
func job(service, name, why string) step {
	return step{kind: "job", from: service, what: name, why: why}
}

// out is a call to a system that is not ours.
func out(from, to, why string) step { return step{kind: "out", from: from, to: to, why: why} }

// when starts an alternative: what follows, up to the next when or done, happens only then.
func when(cond string) step { return step{kind: "when", why: cond} }

func done() step { return step{kind: "done"} }

var flows = []flow{
	{"sign-in", "Sign in", "A phone number and a code open a session; the token carries who it is, so no service asks identity again.", []step{
		tap(riderApp, "POST /auth/otp"),
		out("identity", "SMS provider", "send the code"),
		tap(riderApp, "POST /auth/verify"),
		when("first sign-in with this number"),
		event("identity", "AccountCreated"),
		done(),
		tap(riderApp, "POST /auth/refresh"),
		when("signed out, or the session is taken back"),
		tap(riderApp, "POST /auth/logout"),
		event("identity", "SessionRevoked"),
		done(),
	}},
	{"quote", "Choose a place and see the price", "Nothing is stored but the signed quote, which lives ten minutes.", []step{
		tap(riderApp, "GET /nearby-vehicles"),
		tap(riderApp, "POST /places/search"),
		out("maps", "Photon", "search the map's names"),
		tap(riderApp, "POST /places/at"),
		tap(riderApp, "POST /quotes"),
		call("pricing", "MapsService/LookupZones", "the city and the zones"),
		call("pricing", "MapsService/Route", "distance and time"),
		out("maps", "Valhalla", "the road network"),
		call("pricing", "LocationService/NearbySupply", "cars near the pickup"),
		call("pricing", "MapsService/Matrix", "how long until pickup"),
		job("pricing", "pricing:surge:", "the surge map the quote reads, every minute"),
	}},
	{"booking", "Book, find a driver, accept", "The trip and its events are one transaction; the search and the card hold run side by side.", []step{
		tap(riderApp, "POST /trips"),
		call("trip", "PricingService/ClaimQuote", "check and use the quote"),
		call("trip", "MapsService/ReverseGeocode", "names of pickup and drop-off"),
		event("trip", "TripRequested"),
		out("payments", "PSP", "hold the fare (Temporal workflow AuthoriseTrip)"),
		event("trip", "JobRequested"),
		call("dispatch", "SafetyService/GetBlocks", "drivers this rider does not get"),
		call("dispatch", "LocationService/Nearby", "free drivers of the type"),
		call("dispatch", "MapsService/Matrix", "pickup times"),
		event("dispatch", "OfferSent"),
		phone("dispatch", "OfferCreated", driverApp),
		stream(driverApp, "DeviceService/Ack", "the offer is on the screen"),
		event("device-gateway", "DeliveryAcked"),
		tap(driverApp, "POST /offers/{offerId}/accept"),
		call("dispatch", "DriverSupplyService/GetOnlineStatus", "the car"),
		call("dispatch", "TripService/AssignDriver", "one driver per trip, one trip per driver"),
		event("trip", "DriverAssigned"),
		phone("trip", "TripUpdated", riderApp),
		when("declined or not answered"),
		tap(driverApp, "POST /offers/{offerId}/decline"),
		call("dispatch", "DriverSupplyService/SetOffline", "after too many unanswered offers"),
		done(),
	}},
	{"no-driver", "No driver is found", "Everything the booking took is given back: the card hold, the promo or voucher, a fee carried over.", []step{
		event("dispatch", "NoDriverFound"),
		event("trip", "TripCancelled"),
		phone("trip", "TripUpdated", riderApp),
		out("payments", "PSP", "give the hold back (Temporal workflow CollectTrip)"),
		when("dispatch never answered"),
		job("trip", "search-sweeper", "ends a search that is twice over its time"),
		done(),
	}},
	{"ride", "Drive to the pickup and ride", "Positions go through Kafka once and serve the map, the fare and the ride check.", []step{
		stream(driverApp, "DeviceService/ReportLocations", "every one to two seconds"),
		event("device-gateway", "LocationPing"),
		phone("location", "DriverPosition", riderApp),
		tap(riderApp, "GET /trips/{tripId}/route"),
		call("trip", "LocationService/GetPosition", "where the car is"),
		call("trip", "MapsService/Route", "the way and the arrival time"),
		tap(driverApp, "POST /trips/{tripId}/navigation"),
		tap(driverApp, "POST /trips/{tripId}/arrived"),
		event("trip", "DriverArrived"),
		phone("trip", "TripUpdated", riderApp),
		tap(driverApp, "POST /trips/{tripId}/start"),
		event("trip", "TripStarted"),
	}},
	{"fare", "Complete, pay, earn", "The fare comes from the way driven, matched to the road; money moves only after it is final.", []step{
		tap(driverApp, "POST /trips/{tripId}/complete"),
		event("trip", "TripCompleted"),
		call("trip", "LocationService/GetTrace", "the positions of the trip"),
		call("trip", "MapsService/MatchTrace", "the way on the road"),
		call("trip", "PricingService/FinalizeFare", "the final fare"),
		event("trip", "FareFinalized"),
		phone("trip", "TripUpdated", riderApp, driverApp),
		when("paid by card"),
		out("payments", "PSP", "take the money (Temporal workflow CollectTrip)"),
		event("payments", "ChargeCaptured"),
		done(),
		when("the card fails for good"),
		event("payments", "ChargeFailed"),
		event("payments", "RiderOutstandingChanged"),
		done(),
		event("ledger", "JournalPosted"),
		event("payments", "DriverDebtStatusChanged"),
		tap(riderApp, "GET /trips/{tripId}/receipt"),
		tap(driverApp, "GET /earnings"),
		when("the fare was not worked out"),
		job("trip", "fare-sweeper", "tries again"),
		done(),
	}},
	{"cancel", "Cancel", "The fee shown is the fee taken. A driver who cancels is freed at once, and the trip searches again.", []step{
		tap(riderApp, "GET /trips/{tripId}/cancel-preview"),
		call("trip", "PricingService/GetFeeSchedule", "the fees of the type"),
		tap(riderApp, "POST /trips/{tripId}/cancel"),
		event("trip", "JobCancelled"),
		event("trip", "TripCancelled"),
		phone("trip", "TripUpdated", driverApp),
		when("the driver cancels"),
		tap(driverApp, "POST /trips/{tripId}/cancel"),
		event("trip", "DriverUnassigned"),
		event("trip", "JobRequested"),
		phone("trip", "TripUpdated", riderApp),
		done(),
	}},
	{"onboarding", "Become a driver", "Papers, car, face check, training and terms; then a person decides.", []step{
		tap(driverApp, "PUT /me/profile"),
		tap(driverApp, "POST /vehicles"),
		tap(driverApp, "POST /documents/uploads"),
		tap(driverApp, "POST /documents"),
		tap(driverApp, "POST /liveness/{sessionId}/complete"),
		call("driver-supply", "IdentityService/ConfirmDevice", "this phone is the driver's"),
		tap(driverApp, "POST /training"),
		tap(driverApp, "POST /terms"),
		tap(driverApp, "POST /onboarding/submit"),
		tap(console, "GET /review-queue"),
		tap(console, "POST /documents/{documentId}/review"),
		event("driver-supply", "DriverApproved"),
		when("a paper runs out"),
		job("driver-supply", "document-expiry", "reminds, then suspends"),
		event("driver-supply", "DocumentExpired"),
		event("driver-supply", "DriverSuspended"),
		done(),
	}},
	{"online", "Go online and offline", "A driver is free for offers only while the app reports positions.", []step{
		tap(driverApp, "POST /online"),
		call("driver-supply", "SafetyService/CheckRisk", "no open flag"),
		event("driver-supply", "DriverWentOnline"),
		stream(driverApp, "DeviceService/Subscribe", "offers and trip messages come here"),
		tap(driverApp, "POST /offline"),
		event("driver-supply", "DriverWentOffline"),
		when("no position for five minutes"),
		job("driver-supply", "sweeper", "takes the driver offline"),
		phone("driver-supply", "ShiftEnded", driverApp),
		done(),
	}},
	{"debt", "Pay what is owed", "A rider pays a failed fare, a driver pays commission from cash trips.", []step{
		tap(riderApp, "GET /outstanding"),
		when("the rider pays by card"),
		tap(riderApp, "POST /outstanding/pay"),
		out("payments", "PSP", "charge the card"),
		done(),
		when("the rider pays by FPX or DuitNow"),
		tap(riderApp, "POST /outstanding/checkout"),
		out("payments", "PSP", "open the payment page"),
		tap(riderApp, "GET /checkouts/{checkoutId}"),
		done(),
		event("payments", "ChargeCaptured"),
		event("payments", "RiderOutstandingChanged"),
		when("the driver pays the commission"),
		tap(driverApp, "GET /balance"),
		tap(driverApp, "POST /debt/checkout"),
		event("payments", "DriverDebtPaid"),
		event("ledger", "JournalPosted"),
		event("payments", "DriverDebtStatusChanged"),
		done(),
		job("payments", "payments:checkout-sweep", "finishes a page the app never asked about again"),
	}},
	{"refund", "Refund and voucher", "Small clear cases are decided by rule, the others by a person; the money goes back the way it came.", []step{
		tap(riderApp, "POST /trips/{tripId}/refund-requests"),
		call("payments", "TripService/GetTrip", "whose trip, and when"),
		call("payments", "SafetyService/CheckRisk", "no open flag"),
		call("payments", "TripService/GetFareInputs", "what the fare was made of"),
		call("payments", "PricingService/ReviewFare", "work the fare out again"),
		when("a person decides"),
		tap(console, "GET /refunds/queue"),
		tap(console, "POST /refunds/{refundId}/review"),
		done(),
		when("back to the card"),
		out("payments", "PSP", "refund (Temporal workflow RefundToMethod)"),
		done(),
		event("payments", "Refunded"),
		when("as a voucher"),
		event("pricing", "VoucherIssued"),
		tap(riderApp, "GET /me/vouchers"),
		done(),
		when("the rider wants the voucher as money"),
		tap(riderApp, "POST /refunds/{refundId}/to-bank"),
		call("payments", "PricingService/CancelVoucher", "once, and unused"),
		event("pricing", "VoucherCancelled"),
		out("payments", "bank rail", "transfer"),
		event("payments", "RefundSent"),
		event("payments", "RefundTransferSettled"),
		done(),
		job("payments", "payments:refund-sweep", "starts an approved refund again"),
	}},
	{"payout", "Pay the drivers", "Yesterday's earnings, less what the driver owes, every day.", []step{
		tap(driverApp, "PUT /bank-account"),
		call("payments", "DriverSupplyService/CheckLegalName", "the account is the driver's"),
		job("ledger", "ledger:day-close", "closes the day"),
		job("payments", "payments:payout-batch", "makes the day's payouts"),
		call("payments", "LedgerService/GetPayables", "what each driver is owed"),
		call("payments", "LedgerService/LookupJournals", "the last payout is in the books"),
		event("payments", "PayoutRequested"),
		job("payments", "payments:payout-submit", "sends them"),
		out("payments", "bank rail", "transfer"),
		job("payments", "payments:payout-events", "reads the answers"),
		event("payments", "PayoutSettled"),
		when("the bank sends it back"),
		event("payments", "PayoutFailed"),
		event("payments", "PayoutReturned"),
		done(),
		tap(driverApp, "GET /payouts"),
		tap(driverApp, "GET /statements"),
		when("someone holds the payouts"),
		tap(console, "POST /payouts/holds"),
		tap(console, "POST /payouts/holds/{holdId}/approve-release"),
		done(),
	}},
	{"books", "Settle, reconcile, dispute", "Every instruction is found again in the provider's report and the bank statement, or it is a break.", []step{
		job("payments", "payments:recon", "compares our instructions with the reports"),
		out("payments", "PSP", "settlement report"),
		out("payments", "bank rail", "bank statement"),
		call("payments", "LedgerService/LookupJournals", "is it in the books"),
		event("payments", "SettlementBatchReconciled"),
		event("payments", "BankLineReconciled"),
		call("payments", "LedgerService/ReportReconStatus", "the day may close"),
		tap(console, "GET /recon/breaks"),
		tap(console, "POST /recon/breaks/{breakId}/resolve"),
		when("a rider disputes a charge at the bank"),
		job("payments", "payments:dispute-events", "reads the disputes"),
		event("payments", "ChargebackOpened"),
		tap(console, "POST /chargebacks/{chargebackId}/submit"),
		event("payments", "ChargebackClosed"),
		done(),
	}},
	{"sos", "SOS and safety cases", "It works with everything else down: no rate limit, no version gate, and a way around trust-safety.", []step{
		tap(riderApp, "POST /trips/{tripId}/sos"),
		call("trust-safety", "TripService/GetTrip", "who is in the car"),
		event("trust-safety", "SosRaised"),
		event("trust-safety", "CaseOpened"),
		event("trust-safety", "RiskFlagged"),
		when("trust-safety does not answer"),
		event("rider-bff", "SosFallback"),
		done(),
		tap(console, "GET /safety/cases"),
		tap(console, "POST /safety/cases/{caseId}/ack"),
		tap(console, "GET /safety/cases/{caseId}/evidence"),
		tap(console, "POST /safety/cases/{caseId}/resolve"),
		event("trust-safety", "CaseResolved"),
		tap(console, "POST /safety/flags/{flagId}/clear"),
		event("trust-safety", "RiskFlagged"),
		job("trust-safety", "ts-sla", "raises a case nobody took"),
	}},
	{"ride-check", "Ride check and shared trip", "A long stop or another way asks both people; no answer becomes a case.", []step{
		event("trust-safety", "RideTripStarted"),
		call("trust-safety", "TripService/GetTrip", "the planned way"),
		phone("trust-safety", "RideCheckPrompted", riderApp, driverApp),
		tap(riderApp, "POST /ride-checks/{checkId}/answer"),
		when("help, or no answer"),
		job("trust-safety", "ts-ridecheck-sweep", "finds the unanswered ones"),
		event("trust-safety", "RideCheckEscalated"),
		event("trust-safety", "CaseOpened"),
		done(),
		when("the rider shares the trip"),
		tap(riderApp, "POST /trips/{tripId}/share-link"),
		tap("anyone with the link", "GET /s/{token}"),
		call("trust-safety", "TripService/GetLiveRoute", "the arrival time"),
		done(),
	}},
	{"phone", "A message reaches a phone", "Messages are hints, the server's state is the truth: after a gap the app asks for all of it at once.", []step{
		stream("any app", "DeviceService/Subscribe", "one connection per phone"),
		phone("trip", "TripUpdated", "any app"),
		stream("any app", "DeviceService/Ack", "delivered"),
		event("device-gateway", "DeliveryAcked"),
		when("the connection was lost"),
		stream("any app", "DeviceService/Sync", "what is so now"),
		call("device-gateway", "TripService/GetActiveTrip", "the trip"),
		call("device-gateway", "DispatchService/GetActiveOffer", "an open offer"),
		call("device-gateway", "DriverSupplyService/GetOnlineStatus", "online or not"),
		done(),
	}},
	{"params", "Change a price or a rule", "Two people for money and risk; running services take the new version within seconds.", []step{
		tap(console, "GET /params/{service}"),
		tap(console, "POST /params/{service}/{name}/proposals"),
		event("ops-bff", "AuditRecorded"),
		tap(console, "POST /params/{service}/{name}/versions/{version}/approve"),
		event("pricing", "ParamsActivated"),
	}},
}
