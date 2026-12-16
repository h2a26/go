package domain

// Lines are the rider's fare lines (FSD §1), in sen.
type Lines struct {
	Base, Distance, Time, MinimumAdj int64
	Surge                            int64
	BookingFee, Tolls, Surcharges    int64
	Waiting                          int64
	Promo                            int64 // positive: taken off
	Rounding                         int64
	Carried                          int64
	Voucher                          int64 // positive: paid by a refund voucher (PAY-BR-18)
}

// TripFare is max(minimum, base + per_km × km + per_min × min).
func (l Lines) TripFare() int64 { return l.Base + l.Distance + l.Time + l.MinimumAdj }

// Surged is the trip fare times the surge multiplier.
func (l Lines) Surged() int64 { return l.TripFare() + l.Surge }

// PromoBase is what a promo may discount: the surged fare, booking fee and surcharges.
// Tolls (at cost), waiting and carried fees are never discounted.
func (l Lines) PromoBase() int64 { return l.Surged() + l.BookingFee + l.Surcharges }

// beforeRounding is the rider total without rounding and carried fees.
func (l Lines) beforeRounding() int64 {
	return l.Surged() + l.BookingFee + l.Tolls + l.Surcharges + l.Waiting - l.Promo
}

// Total is what the rider pays.
func (l Lines) Total() int64 { return l.beforeRounding() + l.Rounding + l.Carried - l.Voucher }

// withVoucher applies up to amount of a refund voucher to a settled fare, last: at most
// the total, rounded down to RM 0.10 so the total stays a whole RM 0.10 (TSD §5.5 step 11).
func withVoucher(l Lines, amount int64) Lines {
	l.Voucher = 0
	if amount > 0 {
		l.Voucher = max(0, min(amount, l.Total())/10*10)
	}
	return l
}

// Round10 rounds sen to the nearest RM 0.10, halves up (PRC-BR-12).
func Round10(v int64) int64 {
	if v < 0 {
		return -Round10(-v)
	}
	return (v + 5) / 10 * 10
}

// divRound is a/b rounded half up, for non-negative a and positive b.
func divRound(a, b int64) int64 { return (a + b/2) / b }

// fareLines computes the trip-fare and surge lines for a distance and duration.
func fareLines(r FareRule, distanceM, durationS int, surgeX10 int) Lines {
	l := Lines{
		Base:       r.BaseMinor,
		Distance:   divRound(r.PerKmMinor*int64(distanceM), 1000),
		Time:       divRound(r.PerMinMinor*int64(durationS), 60),
		BookingFee: r.BookingFeeMinor,
	}
	l.MinimumAdj = max(0, r.MinimumMinor-(l.Base+l.Distance+l.Time))
	l.Surge = divRound(l.TripFare()*int64(max(surgeX10, 10)-10), 10)
	return l
}

// settle applies the promo and rounding to l, whose other lines are final.
func settle(l Lines, promo *Promo, maxDiscount int64) Lines {
	l.Promo = 0
	if promo != nil {
		l.Promo = min(promo.Discount(l.PromoBase()), maxDiscount)
	}
	pre := l.beforeRounding()
	l.Rounding = Round10(pre) - pre
	return l
}

// QuoteInput is what an upfront quote is computed from.
type QuoteInput struct {
	Rule                    FareRule
	DistanceM               int
	DurationS, DurationP90S int
	Range                   bool // low ETA confidence or degraded routing (PRC-FR-04)
	SurgeX10                int
	Tolls, Surcharges       int64
	Promo                   *Promo
	Carried                 int64
	Voucher                 int64 // the rider's refund voucher, applied last
}

// Upfront is a tier's quoted fare: for a range, Lines are the high bound (what the rider
// is charged at most) and Low the low bound.
type Upfront struct {
	Lines, Low Lines
	IsRange    bool
}

// Total is the most the rider pays.
func (u Upfront) Total() int64 { return u.Lines.Total() }

// DriverEstimate is what the driver nets if the trip goes as quoted: the surged fare and
// planned tolls less commission, at the p50 bound of a range (Finalize's driver lines with
// the quoted route as actuals, before waiting and top-up). Shown on the offer.
func (u Upfront) DriverEstimate(r FareRule) int64 {
	l := u.Low
	return l.Surged() + l.Tolls - divRound(l.Surged()*int64(r.CommissionBP), 10000)
}

// Quote prices one tier (FSD §1). A range is computed at the p50 and p90 durations.
func Quote(in QuoteInput) Upfront {
	at := func(durS int) Lines {
		l := fareLines(in.Rule, in.DistanceM, durS, in.SurgeX10)
		l.Tolls, l.Surcharges, l.Carried = in.Tolls, in.Surcharges, in.Carried
		return withVoucher(settle(l, in.Promo, 1<<62), in.Voucher)
	}
	u := Upfront{Lines: at(in.DurationS)}
	u.Low = u.Lines
	if in.Range && in.DurationP90S > in.DurationS {
		u.Lines, u.IsRange = at(in.DurationP90S), true
	}
	return u
}

// Promo is a campaign's discount terms (PRC-BR-11).
type Promo struct {
	CampaignID string
	Kind       string // PromoPercent or PromoFixed
	Value      int64  // percent, or sen
	CapMinor   int64  // PERCENT only; 0 = no cap
}

// Promo kinds.
const (
	PromoPercent = "PERCENT"
	PromoFixed   = "FIXED"
)

// Discount is the amount taken off base, never more than base.
func (p Promo) Discount(base int64) int64 {
	var d int64
	switch p.Kind {
	case PromoPercent:
		d = base * p.Value / 100
		if p.CapMinor > 0 {
			d = min(d, p.CapMinor)
		}
	case PromoFixed:
		d = p.Value
	}
	return max(0, min(d, base))
}
