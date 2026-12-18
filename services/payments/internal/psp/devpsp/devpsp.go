// Package devpsp is a stand-in payment provider for a laptop (ADR-0015): it serves its own
// hosted card page and answers payments from fixed test cards. Nothing leaves the process
// and no card number is kept: the page turns the number into a token naming the card's
// behaviour, and only the last four digits are stored. It is wired only when ENV=local.
//
// Test cards (any future expiry, any CVC):
//
//	4111 1111 1111 1111   Visa, always succeeds
//	5555 5555 5555 4444   Mastercard, always succeeds
//	4000 0000 0000 0002   declines every payment (CARD_DECLINED)
//	4000 0000 0000 9995   authorises, then declines every capture and charge (INSUFFICIENT_FUNDS)
//
// Any other number that passes the Luhn check behaves like the first.
package devpsp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/payments/internal/psp"
)

// Name is the provider code on charges and ledger accounts (psp_clearing:devpsp).
const Name = "devpsp"

// Behaviours a token or hold carries.
const (
	ok       = "ok"
	declined = "declined"
	noFunds  = "nofunds"
)

var behaviours = map[string]string{"4000000000000002": declined, "4000000000009995": noFunds}

// ThreeDSCode is the stand-in's one 3-D Secure code (a step-up setup asks for it).
const ThreeDSCode = "123456"

// HoldTTL is how long an authorisation holds.
const HoldTTL = 7 * 24 * time.Hour

// Book records the money the stand-in moves, for its settlement batches (rails/sim).
type Book interface {
	RecordOp(ctx context.Context, rail, ref, kind string, amount int64, at time.Time) error
}

// PSP implements psp.PSP. BaseURL is where Handler is served, for the setup links.
type PSP struct {
	BaseURL string
	// Book, when set, records every payment and refund, so they are settled (ADR-0021 D3).
	Book Book

	mu       sync.Mutex
	setups   map[string]*setup
	results  map[string]psp.Result // by idempotency key
	captured map[string]bool       // holds already captured or voided
	paid     map[string]int64      // money taken, by hold or payment ref
	refunded map[string]int64      // money given back, by the same refs

	checkouts    map[string]*checkout // hosted FPX and DuitNow payments (checkout.go)
	checkoutKeys map[string]string    // by idempotency key
}

type setup struct {
	owner   string
	expires time.Time
	threeDS bool
	pending *psp.Card // entered, waiting for the 3-D Secure code
	card    *psp.Card
}

var _ psp.PSP = (*PSP)(nil)

// New returns a stand-in PSP whose page lives at baseURL.
func New(baseURL string) *PSP {
	return &PSP{BaseURL: strings.TrimRight(baseURL, "/"), setups: map[string]*setup{}, results: map[string]psp.Result{},
		captured: map[string]bool{}, paid: map[string]int64{}, refunded: map[string]int64{}}
}

func (*PSP) Name() string { return Name }

func (*PSP) Caps(string) psp.Caps { return psp.Caps{PreAuth: true, Recurring: true, Refund: true} }

func random(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// CreateSetup implements psp.PSP.
func (p *PSP) CreateSetup(_ context.Context, ownerID string, opts psp.SetupOptions) (psp.Setup, error) {
	id := "devset_" + random(12)
	exp := time.Now().Add(30 * time.Minute)
	p.mu.Lock()
	p.setups[id] = &setup{owner: ownerID, expires: exp, threeDS: opts.ThreeDS}
	p.mu.Unlock()
	return psp.Setup{ID: id, URL: p.BaseURL + "/setup/" + id, ExpiresAt: exp}, nil
}

// SetupResult implements psp.PSP.
func (p *PSP) SetupResult(_ context.Context, id string) (psp.Card, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s, found := p.setups[id]
	if !found {
		return psp.Card{}, false, apperr.New(apperr.NotFound, "", "setup session unknown to the PSP")
	}
	if s.card == nil {
		return psp.Card{}, false, nil
	}
	return *s.card, true, nil
}

// once returns the result stored under key, or runs fn and stores what it returns.
func (p *PSP) once(key string, fn func() psp.Result) psp.Result {
	p.mu.Lock()
	defer p.mu.Unlock()
	if r, seen := p.results[key]; seen {
		return r
	}
	r := fn()
	p.results[key] = r
	return r
}

// A token is devtok_{behaviour}_{random}; a hold is devauth_{behaviour}_{amount}_{random}.
func behaviourOf(ref string) string {
	parts := strings.Split(ref, "_")
	if len(parts) < 3 {
		return ""
	}
	return parts[1]
}

// Authorise implements psp.PSP.
// book records a successful payment or refund; a failure makes the outcome unknown to the
// caller, who retries with the same key and gets the same answer, recorded again.
func (p *PSP) book(ctx context.Context, res psp.Result, kind string, amount int64) (psp.Result, error) {
	if !res.OK || p.Book == nil {
		return res, nil
	}
	if err := p.Book.RecordOp(ctx, Name, res.Ref, kind, amount, time.Now()); err != nil {
		return psp.Result{}, err
	}
	return res, nil
}

func (p *PSP) Authorise(_ context.Context, token string, amount int64, key string) (psp.Result, error) {
	b := behaviourOf(token)
	if b == "" {
		return psp.Result{}, apperr.New(apperr.Invalid, "", "not a devpsp token")
	}
	return p.once(key, func() psp.Result {
		if b == declined {
			return psp.Result{Code: "CARD_DECLINED"}
		}
		return psp.Result{OK: true, Ref: fmt.Sprintf("devauth_%s_%d_%s", b, amount, random(8)), ExpiresAt: time.Now().Add(HoldTTL)}
	}), nil
}

// Capture implements psp.PSP.
func (p *PSP) Capture(ctx context.Context, hold string, amount int64, key string) (psp.Result, error) {
	parts := strings.Split(hold, "_")
	if len(parts) != 4 || parts[0] != "devauth" {
		return psp.Result{}, apperr.New(apperr.Invalid, "", "not a devpsp hold")
	}
	held, _ := strconv.ParseInt(parts[2], 10, 64)
	res := p.once(key, func() psp.Result {
		switch {
		case amount > held:
			return psp.Result{Code: "AMOUNT_TOO_LARGE"}
		case p.captured[hold]:
			return psp.Result{Code: "HOLD_ALREADY_USED"}
		case parts[1] != ok:
			return psp.Result{Code: "INSUFFICIENT_FUNDS"}
		}
		p.captured[hold] = true
		ref := "devpay_" + random(8)
		p.paid[hold], p.paid[ref] = amount, amount
		return psp.Result{OK: true, Ref: ref}
	})
	return p.book(ctx, res, "PAYMENT", amount)
}

// Void implements psp.PSP.
func (p *PSP) Void(_ context.Context, hold, key string) error {
	p.once(key, func() psp.Result {
		p.captured[hold] = true
		return psp.Result{OK: true}
	})
	return nil
}

// ChargeMIT implements psp.PSP.
func (p *PSP) ChargeMIT(ctx context.Context, token string, amount int64, key string) (psp.Result, error) {
	b := behaviourOf(token)
	if b == "" {
		return psp.Result{}, apperr.New(apperr.Invalid, "", "not a devpsp token")
	}
	res := p.once(key, func() psp.Result {
		switch {
		case amount <= 0:
			return psp.Result{Code: "AMOUNT_INVALID"}
		case b == declined:
			return psp.Result{Code: "CARD_DECLINED"}
		case b == noFunds:
			return psp.Result{Code: "INSUFFICIENT_FUNDS"}
		}
		ref := "devpay_" + random(8)
		p.paid[ref] = amount
		return psp.Result{OK: true, Ref: ref}
	})
	return p.book(ctx, res, "PAYMENT", amount)
}

// Refund implements psp.PSP: at most what the ref took, less earlier refunds. A ref the
// stand-in has not seen (it keeps nothing across restarts) is REFUND_UNKNOWN_PAYMENT.
func (p *PSP) Refund(ctx context.Context, ref string, amount int64, key string) (psp.Result, error) {
	res := p.once(key, func() psp.Result {
		paid, seen := p.paid[ref]
		switch {
		case amount <= 0:
			return psp.Result{Code: "AMOUNT_INVALID"}
		case !seen:
			return psp.Result{Code: "REFUND_UNKNOWN_PAYMENT"}
		case p.refunded[ref]+amount > paid:
			return psp.Result{Code: "REFUND_EXCEEDS_PAYMENT"}
		}
		p.refunded[ref] += amount
		return psp.Result{OK: true, Ref: "devref_" + random(8)}
	})
	return p.book(ctx, res, "REFUND", amount)
}

// Handler serves the hosted card page: GET /setup/{id} shows the form, POST saves the card.
func (p *PSP) Handler() http.Handler {
	mux := http.NewServeMux()
	p.checkoutHandlers(mux)
	mux.HandleFunc("GET /setup/{id}", func(w http.ResponseWriter, r *http.Request) {
		p.page(w, r.PathValue("id"), "", http.StatusOK)
	})
	mux.HandleFunc("POST /setup/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		card, msg := parseCard(r)
		if msg != "" {
			p.page(w, id, msg, http.StatusUnprocessableEntity)
			return
		}
		p.mu.Lock()
		s, found := p.setups[id]
		live := found && time.Now().Before(s.expires)
		challenge := live && s.threeDS
		switch {
		case challenge:
			s.pending = &card
		case live:
			s.card = &card
		}
		p.mu.Unlock()
		if !live || card.Token == "" {
			http.Error(w, "setup session unknown or expired", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if challenge {
			_ = threeDS.Execute(w, map[string]string{"ID": id})
			return
		}
		_ = done.Execute(w, card)
	})
	// The 3-D Secure step of a step-up setup: the cardholder's code, then the card is saved
	// as authenticated.
	mux.HandleFunc("POST /setup/{id}/3ds", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		p.mu.Lock()
		s, found := p.setups[id]
		var card *psp.Card
		ok := found && time.Now().Before(s.expires) && s.pending != nil && r.PostFormValue("code") == ThreeDSCode
		if ok {
			c := *s.pending
			c.Authenticated = true
			s.card, s.pending, card = &c, nil, &c
		}
		p.mu.Unlock()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if !ok {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = threeDS.Execute(w, map[string]string{"ID": id, "Msg": "That code is not right."})
			return
		}
		_ = done.Execute(w, card)
	})
	return mux
}

// parseCard reads the form. The number is used for its behaviour, brand and last four
// digits, then dropped; it is never logged or stored.
func parseCard(r *http.Request) (psp.Card, string) {
	number := strings.ReplaceAll(strings.ReplaceAll(r.PostFormValue("number"), " ", ""), "-", "")
	if len(number) < 12 || len(number) > 19 || !luhn(number) {
		return psp.Card{}, "That card number is not valid."
	}
	mm, yy, _ := strings.Cut(r.PostFormValue("expiry"), "/")
	month, err1 := strconv.Atoi(strings.TrimSpace(mm))
	year, err2 := strconv.Atoi(strings.TrimSpace(yy))
	if year < 100 {
		year += 2000
	}
	now := time.Now()
	if err1 != nil || err2 != nil || month < 1 || month > 12 || year < now.Year() || (year == now.Year() && month < int(now.Month())) {
		return psp.Card{}, "The expiry must be a future MM/YY."
	}
	if c := r.PostFormValue("cvc"); len(c) < 3 || len(c) > 4 {
		return psp.Card{}, "The CVC is 3 or 4 digits."
	}
	b, found := behaviours[number]
	if !found {
		b = ok
	}
	brand := "visa"
	if number[0] == '5' || number[0] == '2' {
		brand = "mastercard"
	}
	return psp.Card{Token: "devtok_" + b + "_" + random(12), Brand: brand, Last4: number[len(number)-4:], ExpMonth: month,
		ExpYear: year, Fingerprint: "devfp_" + random(6)}, ""
}

func luhn(s string) bool {
	sum := 0
	for i := range len(s) {
		d := int(s[len(s)-1-i] - '0')
		if d < 0 || d > 9 {
			return false
		}
		if i%2 == 1 {
			if d *= 2; d > 9 {
				d -= 9
			}
		}
		sum += d
	}
	return sum%10 == 0
}

func (p *PSP) page(w http.ResponseWriter, id, msg string, status int) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = form.Execute(w, map[string]string{"ID": id, "Msg": msg})
}

var form = template.Must(template.New("form").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width">
<title>Add a card (local test PSP)</title>
<style>body{font:16px system-ui;max-width:24rem;margin:2rem auto;padding:0 1rem}label{display:block;margin:.8rem 0 .2rem}
input{width:100%;padding:.5rem;font:inherit}button{margin-top:1rem;padding:.6rem 1rem;font:inherit}.err{color:#b00020}
.note{font-size:.85rem;color:#555}</style></head><body>
<h1>Add a card</h1>
<p class="note">Local test payment page. Use a test card such as 4111 1111 1111 1111, never a real one.</p>
{{if .Msg}}<p class="err" role="alert">{{.Msg}}</p>{{end}}
<form method="post" action="/setup/{{.ID}}" autocomplete="off">
<label for="number">Card number</label><input id="number" name="number" inputmode="numeric" required>
<label for="expiry">Expiry (MM/YY)</label><input id="expiry" name="expiry" required>
<label for="cvc">CVC</label><input id="cvc" name="cvc" inputmode="numeric" required>
<button type="submit">Save card</button></form></body></html>`))

var threeDS = template.Must(template.New("3ds").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width">
<title>Verify your card (local test PSP)</title></head><body style="font:16px system-ui;max-width:24rem;margin:2rem auto">
<h1>Verify it's you</h1>
<p>Your bank asks for a one-time code (3-D Secure). On this local test page the code is 123456.</p>
{{if .Msg}}<p style="color:#b00020" role="alert">{{.Msg}}</p>{{end}}
<form method="post" action="/setup/{{.ID}}/3ds" autocomplete="off">
<label for="code">Code</label><input id="code" name="code" inputmode="numeric" required>
<button type="submit">Verify</button></form></body></html>`))

var done = template.Must(template.New("done").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Card saved</title></head><body style="font:16px system-ui;max-width:24rem;margin:2rem auto">
<h1>Card saved</h1><p>{{.Brand}} ending {{.Last4}}. Return to the app to finish.</p></body></html>`))
