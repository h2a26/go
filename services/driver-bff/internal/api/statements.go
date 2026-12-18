package api

import (
	"context"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/h2a26/go/gen/openapi/driverapi"
	ledgerv1 "github.com/h2a26/go/gen/rh/ledger/v1"
	"github.com/h2a26/go/internal/apperr"
)

// myt is Malaysia time, in which business days and statement periods run.
var myt = time.FixedZone("MYT", 8*60*60)

// period is a statement's first and last business date: Monday to Sunday, or a calendar
// month (PAY-BR-10).
func period(kind string, start time.Time) (time.Time, time.Time, error) {
	switch {
	case kind == string(driverapi.WEEK) && start.Weekday() == time.Monday:
		return start, start.AddDate(0, 0, 6), nil
	case kind == string(driverapi.MONTH) && start.Day() == 1:
		return start, start.AddDate(0, 1, -1), nil
	}
	return time.Time{}, time.Time{}, apperr.New(apperr.Invalid, "STATEMENT_PERIOD",
		"a WEEK starts on a Monday and a MONTH on the 1st")
}

// GetStatement is a driver's week or month statement from the ledger (TSD §5.14). A period
// not yet over, or not yet closed, is provisional.
func (a *API) GetStatement(ctx context.Context, r driverapi.GetStatementRequestObject) (driverapi.GetStatementResponseObject, error) {
	from, to, err := period(string(r.Params.Period), r.Params.Start.Time)
	if err != nil {
		return nil, err
	}
	res, err := a.Ledger.GetDriverStatement(ctx, &ledgerv1.GetDriverStatementRequest{DriverId: me(ctx).UserID,
		From: from.Format(time.DateOnly), To: to.Format(time.DateOnly)})
	if err != nil {
		return nil, err
	}
	today, _ := time.Parse(time.DateOnly, time.Now().In(myt).Format(time.DateOnly))
	out := driverapi.GetStatement200JSONResponse{Period: string(r.Params.Period), Start: openapi_types.Date{Time: from},
		End: openapi_types.Date{Time: to}, OpeningMinor: res.GetOpeningMinor(), ClosingMinor: res.GetClosingMinor(),
		Earnings: []driverapi.StatementLine{}, Deductions: []driverapi.StatementLine{},
		PayoutsPaidMinor: res.GetPayoutsPaidMinor(), PayoutsReturnedMinor: res.GetPayoutsReturnedMinor(), DebtPaidMinor: res.GetDebtPaidMinor(),
		Provisional: res.GetProvisional() || !to.Before(today)}
	for _, l := range res.GetEarnings() {
		out.Earnings = append(out.Earnings, driverapi.StatementLine{Kind: l.GetKind(), AmountMinor: l.GetAmountMinor()})
	}
	for _, l := range res.GetDeductions() {
		out.Deductions = append(out.Deductions, driverapi.StatementLine{Kind: l.GetKind(), AmountMinor: l.GetAmountMinor()})
	}
	return out, nil
}
