// Package ledgerclient is payments' ledger adapter: a driver's position for the debt
// status (TSD §5.5), reconciliation's ledger leg (§5.13), and the closed days' payables for
// the payout batch (§5.14).
package ledgerclient

import (
	"context"
	"time"

	"google.golang.org/grpc"

	ledgerv1 "github.com/h2a26/go/gen/rh/ledger/v1"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/services/payments/internal/payouts"
	"github.com/h2a26/go/services/payments/internal/recon"
)

// Timeout bounds one GetDriverPosition; the consumer retries.
const Timeout = 2 * time.Second

// Client implements app.Ledger.
type Client struct{ C ledgerv1.LedgerServiceClient }

// New wraps a connection from grpcx.Dial.
func New(conn grpc.ClientConnInterface) Client {
	return Client{C: ledgerv1.NewLedgerServiceClient(conn)}
}

// Position implements app.Ledger.
func (c Client) Position(ctx context.Context, driverID string) (int64, int64, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	r, err := c.C.GetDriverPosition(ctx, &ledgerv1.GetDriverPositionRequest{DriverId: driverID})
	if err != nil {
		return 0, 0, grpcx.FromStatus(err)
	}
	return r.GetPayableMinor(), r.GetCommissionReceivableMinor(), nil
}

// LookupJournals implements recon.Ledger.
func (c Client) LookupJournals(ctx context.Context, account string, refs []string) (map[string]recon.JournalAmount, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	r, err := c.C.LookupJournals(ctx, &ledgerv1.LookupJournalsRequest{AccountCode: account, ExternalRefs: refs})
	if err != nil {
		return nil, grpcx.FromStatus(err)
	}
	out := make(map[string]recon.JournalAmount, len(r.GetFound()))
	for _, j := range r.GetFound() {
		out[j.GetExternalRef()] = recon.JournalAmount{Debit: j.GetDebitMinor(), Credit: j.GetCreditMinor()}
	}
	return out, nil
}

// Posted implements payouts.Ledger.
func (c Client) Posted(ctx context.Context, refs []string) (map[string]bool, error) {
	found, err := c.LookupJournals(ctx, "", refs)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(found))
	for ref := range found {
		out[ref] = true
	}
	return out, nil
}

// ReportReconStatus implements recon.Ledger.
func (c Client) ReportReconStatus(ctx context.Context, days []recon.Day) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req := &ledgerv1.ReportReconStatusRequest{}
	for _, d := range days {
		req.Days = append(req.Days, &ledgerv1.ReconDay{Date: d.Date, OpenBreaks: int32(d.Count), OpenMinor: d.Minor})
	}
	_, err := c.C.ReportReconStatus(ctx, req)
	return grpcx.FromStatus(err)
}

// Payables implements payouts.Ledger.
func (c Client) Payables(ctx context.Context, day, after string) ([]payouts.Payable, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	r, err := c.C.GetPayables(ctx, &ledgerv1.GetPayablesRequest{Day: day, AfterDriverId: after})
	if err != nil {
		return nil, "", grpcx.FromStatus(err)
	}
	out := make([]payouts.Payable, 0, len(r.GetPayables()))
	for _, p := range r.GetPayables() {
		out = append(out, payouts.Payable{DriverID: p.GetDriverId(), ClosingPayable: p.GetClosingPayableMinor(),
			ClosingReceivable: p.GetClosingReceivableMinor(), CurrentPayable: p.GetCurrentPayableMinor(),
			CurrentReceivable: p.GetCurrentReceivableMinor()})
	}
	return out, r.GetNextAfterDriverId(), nil
}
