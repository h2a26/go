// Package postings holds the ledger's posting templates (payments-ledger TSD §5.6): pure
// functions from an event to a balanced journal. They map pricing's FareBreakdown lines
// 1:1 and never recalculate a price. Templates are code under change control (ADR-0012):
// a change to what any template posts bumps TemplateVersion.
package postings

import (
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/apperr"
)

// TemplateVersion is stamped on every journal posted by these templates.
const TemplateVersion = 1

// Reasons (ErrorInfo.reason).
const (
	ReasonUnbalanced     = "UNBALANCED_TRANSACTION"
	ReasonUnknownAccount = "UNKNOWN_ACCOUNT"
)

// Journal types.
const (
	TypeCompletion   = "TRIP_COMPLETION"
	TypeCancelFee    = "TRIP_CANCEL_FEE"
	TypeCompensation = "TRIP_COMPENSATION"
	TypeCapture      = "CHARGE_CAPTURED"
	TypeRefund       = "REFUND"
	TypeVoucherIssue = "VOUCHER_ISSUED"
	TypeCarried      = "CARRIED_COLLECTED"
	TypeWriteOff     = "WRITE_OFF"
	TypeVoucherExp   = "VOUCHER_EXPIRED"
	TypeSettlement   = "SETTLEMENT"
	TypeBankLine     = "BANK_LINE"
	// Payouts (slice E3b, TSD §5.14).
	TypePayoutReserved = "PAYOUT_RESERVED"
	TypePayoutPaid     = "PAYOUT_PAID"
	TypePayoutReversed = "PAYOUT_REVERSED"
	TypePayoutReturned = "PAYOUT_RETURNED"
	// Bank-transfer refunds and voucher conversion (slice E3c).
	TypeRefundSent       = "REFUND_SENT"
	TypeRefundPaid       = "REFUND_TRANSFER_PAID"
	TypeRefundRedirected = "REFUND_REDIRECTED"
	TypeVoucherCancelled = "VOUCHER_CANCELLED"
	// TypeDebtPaid is a driver paying commission debt by FPX or DuitNow (slice E4a).
	TypeDebtPaid = "DEBT_PAID"
	// Chargebacks (slice E4b): the debit when a dispute opens, then won or lost.
	TypeChargeback     = "CHARGEBACK"
	TypeChargebackWon  = "CHARGEBACK_WON"
	TypeChargebackLost = "CHARGEBACK_LOST"
)

// Line kinds. KindCashCollected is a memo on the earnings read model only: what the driver
// took in cash, which is not the platform's money and so never a ledger entry.
const (
	KindRiderTotal    = "RIDER_TOTAL"
	KindFare          = "FARE"
	KindSurge         = "SURGE"
	KindToll          = "TOLL"
	KindWaiting       = "WAITING"
	KindTopup         = "TOPUP"
	KindCommission    = "COMMISSION"
	KindBookingFee    = "BOOKING_FEE"
	KindSurcharge     = "SURCHARGE"
	KindPromo         = "PROMO"
	KindRounding      = "ROUNDING"
	KindCancelFee     = "CANCELLATION_FEE"
	KindCompensation  = "COMPENSATION"
	KindCapture       = "CAPTURE"
	KindCashCollected = "CASH_COLLECTED"
	KindRefund        = "REFUND"
	// KindRefundRecovery is a driver-liable refund taken back from earnings (PAY-BR-15).
	KindRefundRecovery = "REFUND_RECOVERY"
	// KindWriteOff is an unpaid balance written off in the accounts (PAY-BR-17); KindRecovery
	// is a payment received for one later.
	KindWriteOff = "WRITE_OFF"
	KindRecovery = "RECOVERY"
	// KindCarried is an earlier trip's cash fee collected on a later one (PAY-BR-13).
	KindCarried = "CARRIED_FEE"
	// KindVoucher is the part of a fare a refund voucher paid (PAY-BR-18).
	KindVoucher = "VOUCHER"
	// KindVoucherExpired is a voucher's unused amount at expiry.
	KindVoucherExpired = "VOUCHER_EXPIRED"
	// KindAdjustment is a line of a manual journal or a reversal (PAY-BR-21), and the
	// earnings line it makes for a driver.
	KindAdjustment = "ADJUSTMENT"
	// Settlement and bank lines (slice E2, TSD §5.13).
	KindSettlement  = "SETTLEMENT"
	KindPSPFee      = "PSP_FEE"
	KindUnexplained = "UNEXPLAINED"
	KindBank        = "BANK"
	// Payouts (slice E3b): the amount sent, the debt netted from it, the rail's fee and a
	// payout that failed or came back.
	KindPayout       = "PAYOUT"
	KindNetting      = "NETTING"
	KindPayoutFee    = "PAYOUT_FEE"
	KindPayoutReturn = "PAYOUT_RETURN"
	// KindRefundTransfer is a refund sent to a rider's bank account (slice E3c).
	KindRefundTransfer = "REFUND_TRANSFER"
	// KindVoucherCancelled is a voucher turned back into a refund owed (slice E3c).
	KindVoucherCancelled = "VOUCHER_CANCELLED"
	// KindDebtPayment is what a driver paid toward their debt (slice E4a).
	KindDebtPayment = "DEBT_PAYMENT"
	// KindChargeback is disputed money; KindChargebackFee the provider's fee for the dispute.
	KindChargeback    = "CHARGEBACK"
	KindChargebackFee = "CHARGEBACK_FEE"
)

// Memo reports whether an earnings kind is information only, outside the driver's net.
func Memo(kind string) bool { return kind == KindCashCollected }

// Side is a debit or a credit.
type Side string

// Sides.
const (
	Debit  Side = "D"
	Credit Side = "C"
)

// Line is one ledger entry.
type Line struct {
	Account string
	Side    Side
	Amount  int64
	Kind    string
	// Subject is the trip or charge the line is about.
	Subject string
}

// Earning is one change to the driver earnings read model (PAY-FR-06).
type Earning struct {
	DriverID string
	Date     string // business date, MYT, YYYY-MM-DD
	Kind     string
	Amount   int64 // signed: commission is negative
	Trips    int
}

// Journal is one balanced transaction and its read-model effects.
type Journal struct {
	Ref        string
	Type       string
	Version    int
	OccurredAt time.Time
	Lines      []Line
	Earnings   []Earning
	// Reverses is the transaction a reversal mirrors (PAY-BR-21).
	Reverses string
}

// Account codes.
func RiderReceivable(riderID string) string { return "rider_receivable:" + riderID }
func DriverPayable(driverID string) string  { return "driver_payable:" + driverID }
func DriverCommissionReceivable(driverID string) string {
	return "driver_commission_receivable:" + driverID
}
func PSPClearing(psp string) string { return "psp_clearing:" + psp }

// RefundPayable is a refund owed to a rider that has not reached them yet (a voucher not
// yet issued, a bank transfer not yet made). Never a balance the rider can spend (REG-04).
func RefundPayable(riderID string) string { return "refund_payable:" + riderID }

// VoucherLiability is what a refund issued as a voucher still owes the rider in rides
// (PAY-BR-18), per refund: the voucher and any remainder of it draw on the same account.
func VoucherLiability(refundID string) string { return "voucher_liability:" + refundID }

// Platform accounts.
const (
	RevenueCommission   = "revenue:commission"
	RevenueBookingFee   = "revenue:booking_fee"
	RevenueSurcharge    = "revenue:surcharge"
	RevenueRounding     = "revenue:rounding"
	RevenueCancellation = "revenue:cancellation"
	ExpensePromo        = "expense:promo"
	ExpenseTopup        = "expense:driver_topup"
	ExpenseCompensation = "expense:driver_compensation"
	ExpenseRefunds      = "expense:refunds"
	ExpenseGoodwill     = "expense:goodwill"
	// RevenueVoucherBreakage is provisional: Finance decides the treatment of expired
	// vouchers (PAY FSD open question).
	RevenueVoucherBreakage = "revenue:voucher_breakage"
	// ExpenseFailedCapture is bad debt: a rider's unpaid balance written off (PAY-BR-17);
	// RevenueRecovery is what such a rider pays later.
	ExpenseFailedCapture = "expense:failed_capture"
	RevenueRecovery      = "revenue:bad_debt_recovery"
)

// Accounts ADR-0021 adds for settlement, payouts and opening balances (slice E1 makes them
// known, so manual journals can use them; later slices post to them).
const (
	PayoutClearing       = "payout_clearing"
	Suspense             = "suspense"
	EquityOpening        = "equity:opening"
	ExpensePSPFees       = "expense:psp_fees"
	ExpensePayoutFees    = "expense:payout_fees"
	ExpenseChargebacks   = "expense:chargebacks"
	ExpenseDriverBadDebt = "expense:driver_bad_debt"
)

// BankOperating is the account payouts and bank-transfer refunds leave from.
const BankOperating = "operating"

// Bank is one of the platform's own bank accounts (operating, collection, payout).
func Bank(name string) string { return "bank:" + name }

// SettlementClearing is what a rail has settled to us and the bank has not yet shown.
func SettlementClearing(rail string) string { return "settlement_clearing:" + rail }

// DisputeClearing holds disputed money until the dispute is decided (slice E4b).
func DisputeClearing(psp string) string { return "dispute_clearing:" + psp }

// Classes of account.
const (
	Asset     = "ASSET"
	Liability = "LIABILITY"
	Equity    = "EQUITY"
	Revenue   = "REVENUE"
	Expense   = "EXPENSE"
)

// NormalSide is the side a class grows on.
func NormalSide(class string) Side {
	if class == Asset || class == Expense {
		return Debit
	}
	return Credit
}

// Family is an account kind with one account per owner or name: its code is
// Prefix + ":" + the owner's UUID (Owner set) or a name.
type Family struct {
	Prefix, Class, Owner string
	Maintained           bool
}

// Families are the account kinds the ledger knows, by structure. The chart of accounts
// (PAY-P-17) names and groups them but cannot change them.
var Families = []Family{
	{"rider_receivable", Asset, "RIDER", true},
	{"driver_payable", Liability, "DRIVER", true},
	{"driver_commission_receivable", Asset, "DRIVER", true},
	{"refund_payable", Liability, "RIDER", true},
	{"voucher_liability", Liability, "REFUND", true},
	{"psp_clearing", Asset, "", false},
	{"bank", Asset, "", false},
	{"settlement_clearing", Asset, "", false},
	{"dispute_clearing", Asset, "", false},
}

// Singles are the single accounts outside the revenue, expense and equity families.
var Singles = map[string]string{PayoutClearing: Liability, Suspense: Liability}

// Platform lists every revenue, expense and equity account the code posts to; the chart of
// accounts must keep each of them.
var Platform = []string{RevenueCommission, RevenueBookingFee, RevenueSurcharge, RevenueRounding, RevenueCancellation,
	RevenueVoucherBreakage, RevenueRecovery, ExpensePromo, ExpenseTopup, ExpenseCompensation, ExpenseRefunds,
	ExpenseGoodwill, ExpenseFailedCapture, ExpensePSPFees, ExpensePayoutFees, ExpenseChargebacks,
	ExpenseDriverBadDebt, EquityOpening}

// Account describes an account code: how it is kept and who owns it.
type Account struct {
	Code       string
	Kind       string // ASSET, LIABILITY, REVENUE, EXPENSE
	OwnerType  string // RIDER, DRIVER, REFUND or ""
	OwnerID    string
	NormalSide Side
	// Maintained accounts keep a running balance (per-user accounts); hot platform
	// accounts are aggregated from entries instead (ADR-0012).
	Maintained bool
}

// Describe parses an account code by structure; an unknown pattern is UNKNOWN_ACCOUNT.
// Whether a platform account may be posted to is the chart's call (PAY-BR-23).
func Describe(code string) (Account, error) {
	prefix, rest, cut := strings.Cut(code, ":")
	bad := func(why string) (Account, error) {
		return Account{}, apperr.New(apperr.Invalid, ReasonUnknownAccount, fmt.Sprintf("account %q: %s", code, why))
	}
	if class, ok := Singles[code]; ok {
		return Account{Code: code, Kind: class, NormalSide: NormalSide(class)}, nil
	}
	for _, f := range Families {
		if f.Prefix != prefix {
			continue
		}
		if !cut || rest == "" {
			return bad("no owner or name")
		}
		a := Account{Code: code, Kind: f.Class, NormalSide: NormalSide(f.Class), Maintained: f.Maintained}
		if f.Owner != "" {
			if _, err := uuid.Parse(rest); err != nil {
				return bad("owner is not a UUID")
			}
			a.OwnerType, a.OwnerID = f.Owner, rest
		} else if !validName(rest) {
			return bad("name must be lower-case letters, digits and _")
		}
		return a, nil
	}
	class := map[string]string{"revenue": Revenue, "expense": Expense, "equity": Equity}[prefix]
	if class == "" || !cut || !validName(rest) {
		return bad("unknown account")
	}
	return Account{Code: code, Kind: class, NormalSide: NormalSide(class)}, nil
}

// validName is a platform account's name part: 1 to 40 of a-z, 0-9 and _.
func validName(s string) bool {
	if s == "" || len(s) > 40 {
		return false
	}
	for _, c := range s {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

// myt is Malaysia time for business dates (no daylight saving).
var myt = time.FixedZone("MYT", 8*60*60)

// DayStart is the instant a business date (YYYY-MM-DD) begins in Malaysia.
func DayStart(date string) (time.Time, error) { return time.ParseInLocation(time.DateOnly, date, myt) }

// BusinessDate is the MYT date of t.
func BusinessDate(t time.Time) string { return t.In(myt).Format(time.DateOnly) }

// builder collects lines, skipping zero amounts and turning negative ones to the other side.
type builder struct {
	lines []Line
	earn  []Earning
	drv   string
	date  string
}

func (b *builder) add(account string, side Side, amount int64, kind, subject string) {
	switch {
	case amount == 0:
		return
	case amount < 0:
		amount = -amount
		side = map[Side]Side{Debit: Credit, Credit: Debit}[side]
	}
	b.lines = append(b.lines, Line{Account: account, Side: side, Amount: amount, Kind: kind, Subject: subject})
}

func (b *builder) earning(kind string, amount int64, trips int) {
	if amount == 0 && trips == 0 {
		return
	}
	b.earn = append(b.earn, Earning{DriverID: b.drv, Date: b.date, Kind: kind, Amount: amount, Trips: trips})
}

func (b *builder) journal(ref, typ string, at time.Time) (Journal, error) {
	j := Journal{Ref: ref, Type: typ, Version: TemplateVersion, OccurredAt: at, Lines: b.lines, Earnings: b.earn}
	return j, j.Check()
}

// Check enforces what every journal must satisfy: at least two lines, positive amounts,
// known accounts, and debits equal to credits (invariant 3).
func (j Journal) Check() error {
	if len(j.Lines) < 2 {
		return apperr.New(apperr.Invalid, ReasonUnbalanced, fmt.Sprintf("%s: fewer than two lines", j.Ref))
	}
	var d, c int64
	for _, l := range j.Lines {
		if l.Amount <= 0 {
			return apperr.New(apperr.Invalid, ReasonUnbalanced, fmt.Sprintf("%s: non-positive line %+v", j.Ref, l))
		}
		if _, err := Describe(l.Account); err != nil {
			return err
		}
		if l.Side == Debit {
			d += l.Amount
		} else {
			c += l.Amount
		}
	}
	if d != c {
		return apperr.New(apperr.Invalid, ReasonUnbalanced, fmt.Sprintf("%s: debits %d, credits %d", j.Ref, d, c))
	}
	return nil
}

func need(what string, ids ...string) error {
	for _, id := range ids {
		if _, err := uuid.Parse(id); err != nil {
			return apperr.New(apperr.Invalid, "", fmt.Sprintf("%s: missing or malformed id %q", what, id))
		}
	}
	return nil
}

// Completion posts a FareFinalized (ref trip:{id}:completion). Cashless: the rider owes
// the total and the driver is owed their lines. Cash: the driver collected the total and
// owes the platform's share; promo and top-up are paid to them. Carried fees are already
// receivable from their own trip and are left out of the rider total here. A refund
// voucher's line (already out of the rider total) is paid from its voucher liability: to
// the driver like promo for cash, alongside the rider's receivable for cashless.
func Completion(e *tripv1.FareFinalized) (Journal, error) {
	if err := need("FareFinalized", e.GetTripId(), e.GetRiderId(), e.GetDriverId()); err != nil {
		return Journal{}, err
	}
	bd := e.GetBreakdown()
	if bd == nil {
		return Journal{}, apperr.New(apperr.Invalid, "", "FareFinalized without a breakdown")
	}
	r, d := bd.GetRider(), bd.GetDriver()
	trip, rider, driver := e.GetTripId(), e.GetRiderId(), e.GetDriverId()
	at := time.UnixMilli(e.GetAtMs()).UTC()
	surge := min(r.GetSurgeMinor(), d.GetFareMinor())
	fare, toll, wait, topup, comm := d.GetFareMinor()-surge, d.GetTollsMinor(), d.GetWaitingMinor(), max(d.GetTopupMinor(), bd.GetTopupMinor()), d.GetCommissionMinor()
	book, sur, promo, round := r.GetBookingFeeMinor(), r.GetSurchargesMinor(), r.GetPromoMinor(), r.GetRoundingMinor()
	total := bd.GetRiderTotalMinor() - r.GetCarriedMinor()
	voucher := r.GetVoucherMinor()
	if voucher > 0 && bd.GetVoucherRefundId() == "" {
		return Journal{}, apperr.New(apperr.Invalid, "", "FareFinalized with a voucher line but no voucher refund")
	}
	liability := VoucherLiability(bd.GetVoucherRefundId())

	b := &builder{drv: driver, date: BusinessDate(at)}
	b.earning(KindFare, fare, 1)
	b.earning(KindSurge, surge, 0)
	b.earning(KindToll, toll, 0)
	b.earning(KindWaiting, wait, 0)
	b.earning(KindTopup, topup, 0)
	b.earning(KindCommission, -comm, 0)
	if strings.EqualFold(e.GetPaymentMethod(), "CASH") {
		b.add(DriverCommissionReceivable(driver), Debit, comm, KindCommission, trip)
		b.add(DriverCommissionReceivable(driver), Debit, book, KindBookingFee, trip)
		b.add(DriverCommissionReceivable(driver), Debit, sur, KindSurcharge, trip)
		b.add(ExpensePromo, Debit, promo, KindPromo, trip)
		b.add(liability, Debit, voucher, KindVoucher, trip)
		b.add(ExpenseTopup, Debit, topup, KindTopup, trip)
		b.add(RevenueCommission, Credit, comm, KindCommission, trip)
		b.add(RevenueBookingFee, Credit, book, KindBookingFee, trip)
		b.add(RevenueSurcharge, Credit, sur, KindSurcharge, trip)
		b.add(DriverPayable(driver), Credit, promo, KindPromo, trip)
		b.add(DriverPayable(driver), Credit, voucher, KindVoucher, trip)
		b.add(DriverPayable(driver), Credit, topup, KindTopup, trip)
		// Cash rounding stays with the driver, who collects the rounded total.
		b.earning(KindRounding, round, 0)
		b.earning(KindCashCollected, total, 0)
	} else {
		b.add(RiderReceivable(rider), Debit, total, KindRiderTotal, trip)
		b.add(liability, Debit, voucher, KindVoucher, trip)
		b.add(ExpensePromo, Debit, promo, KindPromo, trip)
		b.add(ExpenseTopup, Debit, topup, KindTopup, trip)
		b.add(DriverPayable(driver), Credit, fare, KindFare, trip)
		b.add(DriverPayable(driver), Credit, surge, KindSurge, trip)
		b.add(DriverPayable(driver), Credit, toll, KindToll, trip)
		b.add(DriverPayable(driver), Credit, wait, KindWaiting, trip)
		b.add(DriverPayable(driver), Credit, topup, KindTopup, trip)
		b.add(DriverPayable(driver), Debit, comm, KindCommission, trip)
		b.add(RevenueCommission, Credit, comm, KindCommission, trip)
		b.add(RevenueBookingFee, Credit, book, KindBookingFee, trip)
		b.add(RevenueSurcharge, Credit, sur, KindSurcharge, trip)
		b.add(RevenueRounding, Credit, round, KindRounding, trip)
	}
	return b.journal("trip:"+trip+":completion", TypeCompletion, at)
}

// Cancellation posts a TripCancelled with a fee: a rider-paid fee goes to the driver less
// commission (ref trip:{id}:cancel-fee); a platform-paid one is compensation (ref
// trip:{id}:compensation). ok is false when there is nothing to post.
func Cancellation(e *tripv1.TripCancelled) (j Journal, ok bool, err error) {
	fee := e.GetFeeSen()
	if fee <= 0 {
		return Journal{}, false, nil
	}
	if err := need("TripCancelled", e.GetTripId(), e.GetRiderId(), e.GetDriverId()); err != nil {
		return Journal{}, false, err
	}
	trip, driver := e.GetTripId(), e.GetDriverId()
	at := time.UnixMilli(e.GetAtMs()).UTC()
	b := &builder{drv: driver, date: BusinessDate(at)}
	if e.GetFeePayer() == "PLATFORM" {
		b.add(ExpenseCompensation, Debit, fee, KindCompensation, trip)
		b.add(DriverPayable(driver), Credit, fee, KindCompensation, trip)
		b.earning(KindCompensation, fee, 0)
		j, err = b.journal("trip:"+trip+":compensation", TypeCompensation, at)
		return j, err == nil, err
	}
	comm := e.GetFeeCommissionMinor()
	if comm < 0 || comm > fee {
		return Journal{}, false, apperr.New(apperr.Invalid, "", fmt.Sprintf("cancellation commission %d of fee %d", comm, fee))
	}
	b.add(RiderReceivable(e.GetRiderId()), Debit, fee, KindCancelFee, trip)
	b.add(DriverPayable(driver), Credit, fee, KindCancelFee, trip)
	b.add(DriverPayable(driver), Debit, comm, KindCommission, trip)
	b.add(RevenueCancellation, Credit, comm, KindCommission, trip)
	b.earning(KindCancelFee, fee, 0)
	b.earning(KindCommission, -comm, 0)
	j, err = b.journal("trip:"+trip+":cancel-fee", TypeCancelFee, at)
	return j, err == nil, err
}

// Capture posts a ChargeCaptured (ref charge:{id}:capture): the PSP owes us the amount, and
// it settles the rider's receivable for each trip it was allocated to.
func Capture(e *paymentsv1.ChargeCaptured) (Journal, error) {
	if err := need("ChargeCaptured", e.GetChargeId(), e.GetRiderId()); err != nil {
		return Journal{}, err
	}
	if e.GetPsp() == "" || e.GetAmountMinor() <= 0 {
		return Journal{}, apperr.New(apperr.Invalid, "", "ChargeCaptured without a PSP or an amount")
	}
	allocs := e.GetAllocations()
	if len(allocs) == 0 {
		allocs = []*paymentsv1.Allocation{{TripId: e.GetTripId(), AmountMinor: e.GetAmountMinor()}}
	}
	at := time.UnixMilli(e.GetAtMs()).UTC()
	b := &builder{}
	b.add(PSPClearing(e.GetPsp()), Debit, e.GetAmountMinor(), KindCapture, e.GetChargeId())
	for _, a := range allocs {
		if err := need("allocation", a.GetTripId()); err != nil {
			return Journal{}, err
		}
		if a.GetRecovery() {
			// Written off already: the receivable left the books, so this is income.
			b.add(RevenueRecovery, Credit, a.GetAmountMinor(), KindRecovery, a.GetTripId())
			continue
		}
		b.add(RiderReceivable(e.GetRiderId()), Credit, a.GetAmountMinor(), KindCapture, a.GetTripId())
	}
	return b.journal("charge:"+e.GetChargeId()+":capture", TypeCapture, at)
}

// Refund posts a Refunded (ref refund:{id}, PAY-BR-15/16): the liable party bears it and
// the money goes back through the PSP, or is owed to the rider until their voucher is
// issued. A driver-liable refund is taken from the driver's earnings net of the
// commission on the refunded part, which the platform gives back.
func Refund(e *paymentsv1.Refunded) (Journal, error) {
	if err := need("Refunded", e.GetRefundId(), e.GetTripId(), e.GetRiderId()); err != nil {
		return Journal{}, err
	}
	amount, comm := e.GetAmountMinor(), e.GetCommissionMinor()
	if amount <= 0 || comm < 0 || comm > amount {
		return Journal{}, apperr.New(apperr.Invalid, "", fmt.Sprintf("refund %d with commission %d", amount, comm))
	}
	trip := e.GetTripId()
	at := time.UnixMilli(e.GetAtMs()).UTC()
	b := &builder{}
	switch e.GetLiableParty() {
	case "DRIVER":
		if err := need("Refunded driver", e.GetDriverId()); err != nil {
			return Journal{}, err
		}
		b.drv, b.date = e.GetDriverId(), BusinessDate(at)
		b.add(DriverPayable(e.GetDriverId()), Debit, amount-comm, KindRefundRecovery, trip)
		b.add(RevenueCommission, Debit, comm, KindCommission, trip)
		b.earning(KindRefundRecovery, -(amount - comm), 0)
	case "PLATFORM":
		b.add(ExpenseRefunds, Debit, amount, KindRefund, trip)
	case "GOODWILL":
		b.add(ExpenseGoodwill, Debit, amount, KindRefund, trip)
	default:
		return Journal{}, apperr.New(apperr.Invalid, "", "Refunded with unknown liable party "+e.GetLiableParty())
	}
	switch e.GetDestination() {
	case "ORIGINAL_METHOD":
		if e.GetPsp() == "" {
			return Journal{}, apperr.New(apperr.Invalid, "", "a card refund without its PSP")
		}
		b.add(PSPClearing(e.GetPsp()), Credit, amount, KindRefund, trip)
	case "VOUCHER", "BANK_TRANSFER":
		b.add(RefundPayable(e.GetRiderId()), Credit, amount, KindRefund, trip)
	default:
		return Journal{}, apperr.New(apperr.Invalid, "", "Refunded with unknown destination "+e.GetDestination())
	}
	return b.journal("refund:"+e.GetRefundId(), TypeRefund, at)
}

// VoucherIssue posts a VoucherIssued (ref voucher:{id}:issued): the refund owed to the rider
// becomes a voucher liability. ok is false for the remainder of a part-used voucher, which
// moves no money.
func VoucherIssue(e *pricingv1.VoucherIssued) (j Journal, ok bool, err error) {
	if e.GetParentId() != "" {
		return Journal{}, false, nil
	}
	if err := need("VoucherIssued", e.GetVoucherId(), e.GetRefundId(), e.GetRiderId()); err != nil {
		return Journal{}, false, err
	}
	if e.GetAmountMinor() <= 0 {
		return Journal{}, false, apperr.New(apperr.Invalid, "", "VoucherIssued without an amount")
	}
	at := time.UnixMilli(e.GetAtMs()).UTC()
	b := &builder{date: BusinessDate(at)}
	b.add(RefundPayable(e.GetRiderId()), Debit, e.GetAmountMinor(), KindRefund, e.GetRefundId())
	b.add(VoucherLiability(e.GetRefundId()), Credit, e.GetAmountMinor(), KindRefund, e.GetRefundId())
	j, err = b.journal("voucher:"+e.GetVoucherId()+":issued", TypeVoucherIssue, at)
	return j, err == nil, err
}

// VoucherExpiry posts a VoucherExpired (ref voucher:{id}:expired): what was left of the
// voucher leaves the liability as provisional breakage.
func VoucherExpiry(e *pricingv1.VoucherExpired) (Journal, error) {
	if err := need("VoucherExpired", e.GetVoucherId(), e.GetRefundId(), e.GetRiderId()); err != nil {
		return Journal{}, err
	}
	if e.GetAmountMinor() <= 0 {
		return Journal{}, apperr.New(apperr.Invalid, "", "VoucherExpired without an amount")
	}
	at := time.UnixMilli(e.GetAtMs()).UTC()
	b := &builder{date: BusinessDate(at)}
	b.add(VoucherLiability(e.GetRefundId()), Debit, e.GetAmountMinor(), KindVoucherExpired, e.GetRefundId())
	b.add(RevenueVoucherBreakage, Credit, e.GetAmountMinor(), KindVoucherExpired, e.GetRefundId())
	return b.journal("voucher:"+e.GetVoucherId()+":expired", TypeVoucherExp, at)
}

// CarriedCollected posts the carried fees a cash trip's driver collected for the platform
// (ref trip:{id}:carried, PAY-BR-13): the driver now owes them, and each earlier trip's
// receivable closes. ok is false for a cashless trip (its capture's allocations close them)
// or a trip that carried none.
func CarriedCollected(e *tripv1.FareFinalized) (j Journal, ok bool, err error) {
	bd := e.GetBreakdown()
	items, total := bd.GetCarried(), bd.GetRider().GetCarriedMinor()
	if !strings.EqualFold(e.GetPaymentMethod(), "CASH") || total == 0 && len(items) == 0 {
		return Journal{}, false, nil
	}
	if err := need("FareFinalized", e.GetTripId(), e.GetRiderId(), e.GetDriverId()); err != nil {
		return Journal{}, false, err
	}
	var sum int64
	for _, it := range items {
		if err := need("carried item", it.GetFromTripId()); err != nil {
			return Journal{}, false, err
		}
		sum += it.GetAmountMinor()
	}
	if sum != total {
		return Journal{}, false, apperr.New(apperr.Invalid, "", fmt.Sprintf("carried items %d against a carried line of %d", sum, total))
	}
	at := time.UnixMilli(e.GetAtMs()).UTC()
	b := &builder{drv: e.GetDriverId(), date: BusinessDate(at)}
	b.add(DriverCommissionReceivable(e.GetDriverId()), Debit, total, KindCarried, e.GetTripId())
	for _, it := range items {
		b.add(RiderReceivable(e.GetRiderId()), Credit, it.GetAmountMinor(), KindCarried, it.GetFromTripId())
	}
	b.earning(KindCashCollected, total, 0)
	j, err = b.journal("trip:"+e.GetTripId()+":carried", TypeCarried, at)
	return j, err == nil, err
}

// WriteOff posts an ItemWrittenOff (ref trip:{id}:writeoff, PAY-BR-17): the trip's unpaid
// receivable becomes bad-debt expense. The rider still owes it in payments.
func WriteOff(e *paymentsv1.ItemWrittenOff) (Journal, error) {
	if err := need("ItemWrittenOff", e.GetTripId(), e.GetRiderId()); err != nil {
		return Journal{}, err
	}
	if e.GetAmountMinor() <= 0 {
		return Journal{}, apperr.New(apperr.Invalid, "", "ItemWrittenOff without an amount")
	}
	at := time.UnixMilli(e.GetAtMs()).UTC()
	b := &builder{}
	b.add(ExpenseFailedCapture, Debit, e.GetAmountMinor(), KindWriteOff, e.GetTripId())
	b.add(RiderReceivable(e.GetRiderId()), Credit, e.GetAmountMinor(), KindWriteOff, e.GetTripId())
	return b.journal("trip:"+e.GetTripId()+":writeoff", TypeWriteOff, at)
}

// Settlement posts a SettlementBatchReconciled (ref settle:{rail}:{batch}, TSD §5.13): the
// matched payments and refunds leave psp_clearing, the fees are an expense, money nobody
// explained goes to suspense, and the net waits in settlement_clearing for the bank.
func Settlement(e *paymentsv1.SettlementBatchReconciled) (Journal, error) {
	rail, batch := e.GetRail(), e.GetBatchId()
	if !validName(rail) || batch == "" || len(batch) > 100 {
		return Journal{}, apperr.New(apperr.Invalid, "", fmt.Sprintf("settlement batch %q of rail %q", batch, rail))
	}
	pay, ref, fee, unexp, net := e.GetPaymentsMinor(), e.GetRefundsMinor(), e.GetFeesMinor(), e.GetUnexplainedMinor(), e.GetNetMinor()
	cb := e.GetChargebacksMinor()
	if pay < 0 || ref < 0 || fee < 0 || net != pay-ref-fee-cb+unexp {
		return Journal{}, apperr.New(apperr.Invalid, ReasonUnbalanced,
			fmt.Sprintf("settlement %s: net %d is not payments %d - refunds %d - fees %d - chargebacks %d + unexplained %d",
				batch, net, pay, ref, fee, cb, unexp))
	}
	at := time.UnixMilli(e.GetAtMs()).UTC()
	b := &builder{}
	b.add(SettlementClearing(rail), Debit, net, KindSettlement, "")
	b.add(ExpensePSPFees, Debit, fee, KindPSPFee, "")
	b.add(PSPClearing(rail), Debit, ref, KindRefund, "")
	b.add(PSPClearing(rail), Debit, cb, KindChargeback, "") // negative when reversals outweigh debits
	b.add(PSPClearing(rail), Credit, pay, KindCapture, "")
	b.add(Suspense, Credit, unexp, KindUnexplained, "")
	return b.journal("settle:"+rail+":"+batch, TypeSettlement, at)
}

// BankLine posts a BankLineReconciled (ref bank:{account}:{bank_ref}): a settlement
// batch's payout moves from settlement_clearing into the bank; any other line is money
// nobody explained, held in suspense (PAY-BR-25).
func BankLine(e *paymentsv1.BankLineReconciled) (Journal, error) {
	acct, bref := e.GetAccount(), e.GetBankRef()
	if !validName(acct) || bref == "" || len(bref) > 100 || e.GetAmountMinor() == 0 {
		return Journal{}, apperr.New(apperr.Invalid, "", fmt.Sprintf("bank line %q of account %q", bref, acct))
	}
	other, kind := Suspense, KindUnexplained
	if e.GetBatchId() != "" {
		if !validName(e.GetRail()) {
			return Journal{}, apperr.New(apperr.Invalid, "", "a matched bank line without its rail")
		}
		other, kind = SettlementClearing(e.GetRail()), KindSettlement
	}
	at := time.UnixMilli(e.GetAtMs()).UTC()
	b := &builder{}
	b.add(Bank(acct), Debit, e.GetAmountMinor(), KindBank, "")
	b.add(other, Credit, e.GetAmountMinor(), kind, "")
	return b.journal("bank:"+acct+":"+bref, TypeBankLine, at)
}

// payoutIDs checks a payout event's payout and driver.
func payoutIDs(payout, driver, rail string) error {
	if _, err := uuid.Parse(payout); err != nil {
		return apperr.New(apperr.Invalid, "", fmt.Sprintf("payout %q", payout))
	}
	if _, err := uuid.Parse(driver); err != nil {
		return apperr.New(apperr.Invalid, "", fmt.Sprintf("payout %s: driver %q", payout, driver))
	}
	if !validName(rail) {
		return apperr.New(apperr.Invalid, "", fmt.Sprintf("payout %s: rail %q", payout, rail))
	}
	return nil
}

// PayoutReserved posts a PayoutRequested (ref payout:{id}:reserve, TSD §5.14): the netting
// settles the driver's debt to the platform and the amount waits in payout_clearing.
func PayoutReserved(e *paymentsv1.PayoutRequested) (Journal, error) {
	id, drv := e.GetPayoutId(), e.GetDriverId()
	if err := payoutIDs(id, drv, e.GetRail()); err != nil {
		return Journal{}, err
	}
	if e.GetAmountMinor() < 0 || e.GetNettingMinor() < 0 || e.GetAmountMinor()+e.GetNettingMinor() == 0 {
		return Journal{}, apperr.New(apperr.Invalid, ReasonUnbalanced, fmt.Sprintf("payout %s: amount %d, netting %d",
			id, e.GetAmountMinor(), e.GetNettingMinor()))
	}
	b := &builder{}
	b.add(DriverPayable(drv), Debit, e.GetNettingMinor(), KindNetting, id)
	b.add(DriverCommissionReceivable(drv), Credit, e.GetNettingMinor(), KindNetting, id)
	b.add(DriverPayable(drv), Debit, e.GetAmountMinor(), KindPayout, id)
	b.add(PayoutClearing, Credit, e.GetAmountMinor(), KindPayout, id)
	return b.journal("payout:"+id+":reserve", TypePayoutReserved, time.UnixMilli(e.GetAtMs()).UTC())
}

// PayoutPaid posts a PayoutSettled (ref payout:{id}:paid): the money left the operating
// account, and the rail's fee with it, which the platform bears.
func PayoutPaid(e *paymentsv1.PayoutSettled) (Journal, error) {
	id := e.GetPayoutId()
	if err := payoutIDs(id, e.GetDriverId(), e.GetRail()); err != nil {
		return Journal{}, err
	}
	if e.GetAmountMinor() <= 0 || e.GetFeeMinor() < 0 {
		return Journal{}, apperr.New(apperr.Invalid, ReasonUnbalanced, fmt.Sprintf("payout %s: amount %d, fee %d", id,
			e.GetAmountMinor(), e.GetFeeMinor()))
	}
	b := &builder{}
	b.add(PayoutClearing, Debit, e.GetAmountMinor(), KindPayout, id)
	b.add(Bank(BankOperating), Credit, e.GetAmountMinor(), KindBank, id)
	b.add(ExpensePayoutFees, Debit, e.GetFeeMinor(), KindPayoutFee, id)
	b.add(Bank(BankOperating), Credit, e.GetFeeMinor(), KindPayoutFee, id)
	return b.journal("payout:"+id+":paid", TypePayoutPaid, time.UnixMilli(e.GetAtMs()).UTC())
}

// PayoutReversed posts a PayoutFailed (ref payout:{id}:reversed): the amount goes back to
// the driver; the netting stands, as the debt was owed (PAY-BR-30).
func PayoutReversed(e *paymentsv1.PayoutFailed) (Journal, error) {
	id, drv := e.GetPayoutId(), e.GetDriverId()
	if err := payoutIDs(id, drv, e.GetRail()); err != nil {
		return Journal{}, err
	}
	if e.GetAmountMinor() <= 0 {
		return Journal{}, apperr.New(apperr.Invalid, ReasonUnbalanced, fmt.Sprintf("payout %s: amount %d", id, e.GetAmountMinor()))
	}
	b := &builder{}
	b.add(PayoutClearing, Debit, e.GetAmountMinor(), KindPayoutReturn, id)
	b.add(DriverPayable(drv), Credit, e.GetAmountMinor(), KindPayoutReturn, id)
	return b.journal("payout:"+id+":reversed", TypePayoutReversed, time.UnixMilli(e.GetAtMs()).UTC())
}

// PayoutReturned posts a PayoutReturned (ref payout:{id}:returned): the bank has the
// money back and the driver is owed it again.
func PayoutReturned(e *paymentsv1.PayoutReturned) (Journal, error) {
	id, drv := e.GetPayoutId(), e.GetDriverId()
	if err := payoutIDs(id, drv, e.GetRail()); err != nil {
		return Journal{}, err
	}
	if e.GetAmountMinor() <= 0 {
		return Journal{}, apperr.New(apperr.Invalid, ReasonUnbalanced, fmt.Sprintf("payout %s: amount %d", id, e.GetAmountMinor()))
	}
	b := &builder{}
	b.add(Bank(BankOperating), Debit, e.GetAmountMinor(), KindBank, id)
	b.add(DriverPayable(drv), Credit, e.GetAmountMinor(), KindPayoutReturn, id)
	return b.journal("payout:"+id+":returned", TypePayoutReturned, time.UnixMilli(e.GetAtMs()).UTC())
}

func refundIDs(refund, rider, rail string, amount int64) error {
	if err := need("refund transfer", refund, rider); err != nil {
		return err
	}
	if !validName(rail) {
		return apperr.New(apperr.Invalid, "", fmt.Sprintf("refund %s: rail %q", refund, rail))
	}
	if amount <= 0 {
		return apperr.New(apperr.Invalid, ReasonUnbalanced, fmt.Sprintf("refund %s: amount %d", refund, amount))
	}
	return nil
}

// RefundSent posts a RefundSent (ref refund:{id}:sent, TSD §5.14): the refund owed to the
// rider waits in payout_clearing while the rail pays it.
func RefundSent(e *paymentsv1.RefundSent) (Journal, error) {
	id, rider := e.GetRefundId(), e.GetRiderId()
	if err := refundIDs(id, rider, e.GetRail(), e.GetAmountMinor()); err != nil {
		return Journal{}, err
	}
	b := &builder{}
	b.add(RefundPayable(rider), Debit, e.GetAmountMinor(), KindRefundTransfer, id)
	b.add(PayoutClearing, Credit, e.GetAmountMinor(), KindRefundTransfer, id)
	return b.journal("refund:"+id+":sent", TypeRefundSent, time.UnixMilli(e.GetAtMs()).UTC())
}

// RefundTransferPaid posts a RefundTransferSettled (ref refund:{id}:paid): the money left
// the operating account, with the rail's fee, which the platform bears.
func RefundTransferPaid(e *paymentsv1.RefundTransferSettled) (Journal, error) {
	id := e.GetRefundId()
	if err := refundIDs(id, e.GetRiderId(), e.GetRail(), e.GetAmountMinor()); err != nil {
		return Journal{}, err
	}
	if e.GetFeeMinor() < 0 {
		return Journal{}, apperr.New(apperr.Invalid, ReasonUnbalanced, fmt.Sprintf("refund %s: fee %d", id, e.GetFeeMinor()))
	}
	b := &builder{}
	b.add(PayoutClearing, Debit, e.GetAmountMinor(), KindRefundTransfer, id)
	b.add(Bank(BankOperating), Credit, e.GetAmountMinor(), KindBank, id)
	b.add(ExpensePayoutFees, Debit, e.GetFeeMinor(), KindPayoutFee, id)
	b.add(Bank(BankOperating), Credit, e.GetFeeMinor(), KindPayoutFee, id)
	return b.journal("refund:"+id+":paid", TypeRefundPaid, time.UnixMilli(e.GetAtMs()).UTC())
}

// RefundRedirect posts a RefundRedirected (ref refund:{id}:redirected): the refund is owed
// to the rider again, from payout_clearing if the transfer failed or from the bank if it
// came back; pricing's voucher then takes it from refund_payable.
func RefundRedirect(e *paymentsv1.RefundRedirected) (Journal, error) {
	id, rider := e.GetRefundId(), e.GetRiderId()
	if err := refundIDs(id, rider, e.GetRail(), e.GetAmountMinor()); err != nil {
		return Journal{}, err
	}
	from := PayoutClearing
	if e.GetReturned() {
		from = Bank(BankOperating)
	}
	b := &builder{}
	b.add(from, Debit, e.GetAmountMinor(), KindRefundTransfer, id)
	b.add(RefundPayable(rider), Credit, e.GetAmountMinor(), KindRefundTransfer, id)
	return b.journal("refund:"+id+":redirected", TypeRefundRedirected, time.UnixMilli(e.GetAtMs()).UTC())
}

// VoucherCancel posts a VoucherCancelled (ref voucher:{id}:cancelled): the voucher's amount
// is owed to the rider again, to be sent by bank transfer.
func VoucherCancel(e *pricingv1.VoucherCancelled) (Journal, error) {
	if err := need("VoucherCancelled", e.GetVoucherId(), e.GetRefundId(), e.GetRiderId()); err != nil {
		return Journal{}, err
	}
	if e.GetAmountMinor() <= 0 {
		return Journal{}, apperr.New(apperr.Invalid, "", "VoucherCancelled without an amount")
	}
	at := time.UnixMilli(e.GetAtMs()).UTC()
	b := &builder{}
	b.add(VoucherLiability(e.GetRefundId()), Debit, e.GetAmountMinor(), KindVoucherCancelled, e.GetRefundId())
	b.add(RefundPayable(e.GetRiderId()), Credit, e.GetAmountMinor(), KindVoucherCancelled, e.GetRefundId())
	return b.journal("voucher:"+e.GetVoucherId()+":cancelled", TypeVoucherCancelled, at)
}

// DebtPaid posts a DriverDebtPaid (ref debt:{checkout}:paid, TSD §5.15): the provider holds
// the money until it settles, and the driver owes that much less.
func DebtPaid(e *paymentsv1.DriverDebtPaid) (Journal, error) {
	if err := need("DriverDebtPaid", e.GetCheckoutId(), e.GetDriverId()); err != nil {
		return Journal{}, err
	}
	if !validName(e.GetPsp()) || e.GetAmountMinor() <= 0 {
		return Journal{}, apperr.New(apperr.Invalid, "", fmt.Sprintf("debt payment %d through %q", e.GetAmountMinor(), e.GetPsp()))
	}
	at := time.UnixMilli(e.GetAtMs()).UTC()
	b := &builder{drv: e.GetDriverId(), date: BusinessDate(at)}
	b.add(PSPClearing(e.GetPsp()), Debit, e.GetAmountMinor(), KindDebtPayment, e.GetCheckoutId())
	b.add(DriverCommissionReceivable(e.GetDriverId()), Credit, e.GetAmountMinor(), KindDebtPayment, e.GetCheckoutId())
	return b.journal("debt:"+e.GetCheckoutId()+":paid", TypeDebtPaid, at)
}

// ChargebackOpened posts cb:{id}:debit (PAY-BR-33): the provider took the disputed amount
// and its fee from what it owes the platform. The amount waits in dispute_clearing for the
// outcome; the fee is an expense either way.
func ChargebackOpened(e *paymentsv1.ChargebackOpened) (Journal, error) {
	if err := need("ChargebackOpened", e.GetChargebackId()); err != nil {
		return Journal{}, err
	}
	psp, amount, fee := e.GetPsp(), e.GetAmountMinor(), e.GetFeeMinor()
	if !validName(psp) || amount <= 0 || fee < 0 {
		return Journal{}, apperr.New(apperr.Invalid, "", fmt.Sprintf("chargeback %d with fee %d through %q", amount, fee, psp))
	}
	at := time.UnixMilli(e.GetAtMs()).UTC()
	b := &builder{date: BusinessDate(at)}
	b.add(DisputeClearing(psp), Debit, amount, KindChargeback, e.GetChargebackId())
	b.add(ExpenseChargebacks, Debit, fee, KindChargebackFee, e.GetChargebackId())
	b.add(PSPClearing(psp), Credit, amount+fee, KindChargeback, e.GetChargebackId())
	return b.journal("cb:"+e.GetChargebackId()+":debit", TypeChargeback, at)
}

// ChargebackClosed posts cb:{id}:won (the amount owed back by the provider) or cb:{id}:lost
// (the amount is the platform's expense; the driver's earnings never change).
func ChargebackClosed(e *paymentsv1.ChargebackClosed) (Journal, error) {
	if err := need("ChargebackClosed", e.GetChargebackId()); err != nil {
		return Journal{}, err
	}
	psp, amount := e.GetPsp(), e.GetAmountMinor()
	if !validName(psp) || amount <= 0 {
		return Journal{}, apperr.New(apperr.Invalid, "", fmt.Sprintf("chargeback %d through %q", amount, psp))
	}
	at := time.UnixMilli(e.GetAtMs()).UTC()
	b := &builder{date: BusinessDate(at)}
	id := e.GetChargebackId()
	switch e.GetOutcome() {
	case "WON":
		b.add(PSPClearing(psp), Debit, amount, KindChargeback, id)
		b.add(DisputeClearing(psp), Credit, amount, KindChargeback, id)
		return b.journal("cb:"+id+":won", TypeChargebackWon, at)
	case "LOST":
		b.add(ExpenseChargebacks, Debit, amount, KindChargeback, id)
		b.add(DisputeClearing(psp), Credit, amount, KindChargeback, id)
		return b.journal("cb:"+id+":lost", TypeChargebackLost, at)
	}
	return Journal{}, apperr.New(apperr.Invalid, "", fmt.Sprintf("chargeback outcome %q", e.GetOutcome()))
}
