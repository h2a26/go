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

		"GET /v1/trips/{tripId}":         read(CSL1, CSL2, Safety, Finance, CityOps),
		"POST /v1/trips/{tripId}/cancel": write(CSL2, Safety),

		"GET /v1/drivers/{driverId}":             read(CSL1, CSL2, Onboarding, Safety),
		"POST /v1/drivers/{driverId}/suspend":    write(Safety),
		"POST /v1/drivers/{driverId}/deactivate": write(Safety),
		"POST /v1/drivers/{driverId}/reactivate": write(Safety),

		"GET /v1/review-queue":                   read(Onboarding),
		"POST /v1/documents/{documentId}/review": write(Onboarding),

		"GET /v1/ops-map": read(CityOps, Safety),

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

		// Parameter sets (ADR-0018): four-eyes is enforced by the owning service.
		"GET /v1/params/{service}":                                    read(Admin, CityOps, Finance),
		"GET /v1/params/{service}/{name}/versions/{version}":          read(Admin, CityOps, Finance),
		"POST /v1/params/{service}/{name}/proposals":                  write(Admin),
		"POST /v1/params/{service}/{name}/versions/{version}/approve": write(Admin),
		"POST /v1/params/{service}/{name}/versions/{version}/reject":  write(Admin),
	}
}
