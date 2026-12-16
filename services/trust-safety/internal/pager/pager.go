// Package pager is the stand-in for the on-call tool's API (trust-safety TSD §5.1): it logs
// the page with the case ID and priority only, and counts it. The real adapter replaces it
// when the paging tool is chosen.
package pager

import (
	"context"
	"log/slog"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Log pages into the service log.
type Log struct{}

var pages, _ = otel.Meter("github.com/h2a26/go/services/trust-safety").Int64Counter("rh_safety_pages_total",
	metric.WithDescription("Pages sent about safety cases, by target"))

// Page implements app.Pager.
func (Log) Page(ctx context.Context, target, caseID string, priority int) {
	pages.Add(ctx, 1, metric.WithAttributes(attribute.String("target", target)))
	slog.WarnContext(ctx, "safety page", "target", target, "case_id", caseID, "priority", priority)
}
