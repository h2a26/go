package api

import "github.com/h2a26/go/internal/bffkit"

// Staff roles (FSD Ops Console §1).
const (
	CSL1       = "cs_l1"
	CSL2       = "cs_l2"
	Onboarding = "onboarding_reviewer"
	Safety     = "safety_agent"
	SafetyLead = "safety_lead"
	Finance    = "finance"
	CityOps    = "city_ops"
	Admin      = "admin"
)

// Routes is ops-bff's policy table: who may call each route (FSD Ops Console §1). Admin
// assigns roles and holds break-glass; it does not get every action by default.
func Routes() bffkit.Routes {
	read := func(roles ...string) bffkit.Policy { return bffkit.Policy{Roles: roles} }
	write := func(roles ...string) bffkit.Policy { return bffkit.Policy{Roles: roles, Mutating: true} }
	return bffkit.Routes{
		"GET /v1/auth/login":    {Public: true, Class: "login"},
		"GET /v1/auth/callback": {Public: true, Class: "login"},
		"POST /v1/auth/logout":  {},
		"GET /v1/me":            {},

		"GET /v1/trips/{tripId}":         read(CSL1, CSL2, Safety, SafetyLead, Finance, CityOps),
		"POST /v1/trips/{tripId}/cancel": write(CSL2, Safety, SafetyLead),

		"GET /v1/drivers/{driverId}":          read(CSL1, CSL2, Onboarding, Safety, SafetyLead),
		"POST /v1/drivers/{driverId}/suspend": write(Safety, SafetyLead),
		// For good, so the lead's alone (SAF-BR-12).
		"POST /v1/drivers/{driverId}/deactivate": write(SafetyLead),
		// A suspension from a safety case ends with its flag, which the lead clears.
		"POST /v1/drivers/{driverId}/reactivate": write(Safety, SafetyLead),
		// Refusing a driver in review is the reviewer's (DRV-BR-14); appeals are the lead's (DRV-BR-13).
		"POST /v1/drivers/{driverId}/reject": write(Onboarding),
		"GET /v1/appeals":                    read(SafetyLead),
		"POST /v1/appeals/{appealId}/decide": write(SafetyLead),

		"GET /v1/review-queue":                   read(Onboarding),
		"POST /v1/documents/{documentId}/review": write(Onboarding),
		"GET /v1/documents/{documentId}/photos":  read(Onboarding),

		"GET /v1/ops-map": read(CityOps, Safety, SafetyLead),

		// Safety cases (OPS-FR-07): trust-safety keeps P1 resolution and clearing a flag to the
		// safety lead (SAF-BR-12).
		"GET /v1/safety/cases":                   read(Safety, SafetyLead),
		"GET /v1/safety/cases/{caseId}":          read(Safety, SafetyLead),
		"POST /v1/safety/cases/{caseId}/assign":  write(Safety, SafetyLead),
		"POST /v1/safety/cases/{caseId}/ack":     write(Safety, SafetyLead),
		"POST /v1/safety/cases/{caseId}/notes":   write(Safety, SafetyLead),
		"POST /v1/safety/cases/{caseId}/resolve": write(Safety, SafetyLead),
		"POST /v1/safety/cases/{caseId}/actions": write(Safety, SafetyLead),
		// Evidence reads are audited (SAF-BR-13); legal holds are the lead's.
		"GET /v1/safety/cases/{caseId}/evidence": read(Safety, SafetyLead),
		"POST /v1/safety/cases/{caseId}/holds":   write(SafetyLead),
		// The disclosure log (SAF-BR-11): the safety lead approves every disclosure.
		"GET /v1/safety/data-requests":                        read(SafetyLead),
		"POST /v1/safety/data-requests":                       write(SafetyLead),
		"POST /v1/safety/data-requests/{requestId}/disclosed": write(SafetyLead),
		"GET /v1/safety/holds":                                read(SafetyLead),
		"POST /v1/safety/holds/{holdId}/renew":                write(SafetyLead),
		"POST /v1/safety/holds/{holdId}/lift":                 write(SafetyLead),
		"POST /v1/safety/flags/{flagId}/clear":                write(SafetyLead),

		// Refunds (OPS-FR-04): payments enforces each role's limit (OPS-P-01/02) and that
		// the requester does not review their own.
		"GET /v1/trips/{tripId}/refunds":     read(CSL1, CSL2, Finance),
		"POST /v1/trips/{tripId}/refunds":    write(CSL1, CSL2, Finance),
		"GET /v1/refunds/queue":              read(CSL1, CSL2, Finance),
		"GET /v1/refunds/{refundId}":         read(CSL1, CSL2, Finance),
		"POST /v1/refunds/{refundId}/review": write(CSL1, CSL2, Finance),

		// The ledger of record (PAY-FR-14, PAY-BR-21..23): Finance's. The ledger enforces
		// four-eyes between Finance users.
		"GET /v1/ledger/trial-balance":                       read(Finance),
		"GET /v1/ledger/statements":                          read(Finance),
		"GET /v1/ledger/account-history":                     read(Finance),
		"GET /v1/ledger/journal":                             read(Finance),
		"GET /v1/ledger/days":                                read(Finance),
		"GET /v1/ledger/adjustments":                         read(Finance),
		"POST /v1/ledger/adjustments":                        write(Finance),
		"POST /v1/ledger/adjustments/{adjustmentId}/approve": write(Finance),
		"POST /v1/ledger/adjustments/{adjustmentId}/reject":  write(Finance),
		"GET /v1/ledger/months":                              read(Finance),
		"POST /v1/ledger/months/{month}/propose-close":       write(Finance),
		"POST /v1/ledger/months/{month}/approve-close":       write(Finance),
		// Reconciliation (PAY-FR-10, PAY-BR-24..26): Finance's.
		"GET /v1/recon/instructions":              read(Finance),
		"GET /v1/recon/batches":                   read(Finance),
		"GET /v1/recon/breaks":                    read(Finance),
		"POST /v1/recon/breaks/{breakId}/resolve": write(Finance),
		"POST /v1/recon/run":                      write(Finance),

		"GET /v1/payouts":                                 read(Finance),
		"GET /v1/payouts/holds":                           read(Finance, SafetyLead),
		"POST /v1/payouts/holds":                          write(Finance, SafetyLead),
		"POST /v1/payouts/holds/{holdId}/release":         write(Finance),
		"POST /v1/payouts/holds/{holdId}/approve-release": write(Finance),
		"GET /v1/chargebacks":                             read(Finance),
		"GET /v1/chargebacks/{chargebackId}":              read(Finance),
		"POST /v1/chargebacks/{chargebackId}/submit":      write(Finance),
		"POST /v1/chargebacks/{chargebackId}/accept":      write(Finance),

		// Parameter sets (ADR-0018): four-eyes is enforced by the owning service, and so is
		// who may change which service's sets (internal/rpcpolicy): admin everywhere but the
		// ledger, whose sets are Finance's (PAY-BR-23).
		"GET /v1/params/{service}":                                    read(Admin, CityOps, Finance),
		"GET /v1/params/{service}/{name}/versions/{version}":          read(Admin, CityOps, Finance),
		"POST /v1/params/{service}/{name}/proposals":                  write(Admin, Finance),
		"POST /v1/params/{service}/{name}/versions/{version}/approve": write(Admin, Finance),
		"POST /v1/params/{service}/{name}/versions/{version}/reject":  write(Admin, Finance),
	}
}
