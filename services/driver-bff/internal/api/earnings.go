package api

import (
	"context"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/h2a26/go/gen/openapi/driverapi"
	ledgerv1 "github.com/h2a26/go/gen/rh/ledger/v1"
)

func lines(ls []*ledgerv1.EarningsLine) []driverapi.EarningsLine {
	out := make([]driverapi.EarningsLine, 0, len(ls))
	for _, l := range ls {
		out = append(out, driverapi.EarningsLine{Kind: l.GetKind(), AmountMinor: l.GetAmountMinor()})
	}
	return out
}

func (a *API) GetEarnings(ctx context.Context, r driverapi.GetEarningsRequestObject) (driverapi.GetEarningsResponseObject, error) {
	res, err := a.Ledger.GetEarnings(ctx, &ledgerv1.GetEarningsRequest{DriverId: me(ctx).UserID,
		FromDate: r.Params.From.Format(time.DateOnly), ToDate: r.Params.To.Format(time.DateOnly)})
	if err != nil {
		return nil, err
	}
	out := driverapi.GetEarnings200JSONResponse{Days: []driverapi.EarningsDay{}, Totals: lines(res.GetTotals()),
		NetMinor: res.GetNetMinor(), Trips: int(res.GetTrips())}
	for _, d := range res.GetDays() {
		day, err := time.Parse(time.DateOnly, d.GetDate())
		if err != nil {
			return nil, err
		}
		out.Days = append(out.Days, driverapi.EarningsDay{Date: openapi_types.Date{Time: day}, Trips: int(d.GetTrips()),
			Lines: lines(d.GetLines()), NetMinor: d.GetNetMinor()})
	}
	return out, nil
}

func (a *API) GetBalance(ctx context.Context, _ driverapi.GetBalanceRequestObject) (driverapi.GetBalanceResponseObject, error) {
	res, err := a.Ledger.GetDriverPosition(ctx, &ledgerv1.GetDriverPositionRequest{DriverId: me(ctx).UserID})
	if err != nil {
		return nil, err
	}
	return driverapi.GetBalance200JSONResponse{PayableMinor: res.GetPayableMinor(), OwedMinor: res.GetCommissionReceivableMinor(),
		NetMinor: res.GetNetMinor()}, nil
}
