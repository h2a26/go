package devpsp

import (
	"context"
	"html/template"
	"net/http"
	"time"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/payments/internal/psp"
)

// Hosted FPX and DuitNow checkouts (TSD §5.15). The page lets the payer pick a bank (FPX)
// or confirm a scan (DuitNow), then pay or cancel. The bank TESTFAIL declines.

// FailBank is the test bank whose payments are declined.
const FailBank = "TESTFAIL"

type checkout struct {
	method  string
	amount  int64
	expires time.Time
	result  *psp.Result
}

var _ psp.Checkouts = (*PSP)(nil)

// CreateCheckout implements psp.Checkouts.
func (p *PSP) CreateCheckout(_ context.Context, method string, amount int64, key string, ttl time.Duration) (psp.Checkout, error) {
	if amount <= 0 || (method != "FPX" && method != "DUITNOW") {
		return psp.Checkout{}, apperr.New(apperr.Invalid, "", "a checkout needs FPX or DUITNOW and an amount")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.checkouts == nil {
		p.checkouts, p.checkoutKeys = map[string]*checkout{}, map[string]string{}
	}
	id, seen := p.checkoutKeys[key]
	if !seen {
		id = "devco_" + random(12)
		p.checkoutKeys[key] = id
		p.checkouts[id] = &checkout{method: method, amount: amount, expires: time.Now().Add(ttl)}
	}
	return psp.Checkout{ID: id, URL: p.BaseURL + "/checkout/" + id, ExpiresAt: p.checkouts[id].expires}, nil
}

// CheckoutResult implements psp.Checkouts.
func (p *PSP) CheckoutResult(_ context.Context, id string) (psp.Result, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, found := p.checkouts[id]
	if !found {
		return psp.Result{}, false, apperr.New(apperr.NotFound, "", "checkout unknown to the PSP")
	}
	if c.result == nil {
		return psp.Result{}, false, nil
	}
	return *c.result, true, nil
}

// pay settles a checkout the payer finished on the page.
func (p *PSP) pay(ctx context.Context, id, bank string, cancel bool) (*checkout, int) {
	p.mu.Lock()
	c, found := p.checkouts[id]
	switch {
	case !found || time.Now().After(c.expires):
		p.mu.Unlock()
		return nil, http.StatusNotFound
	case c.result != nil:
		p.mu.Unlock()
		return c, http.StatusOK
	case cancel:
		c.result = &psp.Result{Code: "PAYER_CANCELLED"}
	case bank == FailBank:
		c.result = &psp.Result{Code: "BANK_DECLINED"}
	default:
		ref := "devpay_" + random(8)
		p.paid[ref] = c.amount
		c.result = &psp.Result{OK: true, Ref: ref}
	}
	res := *c.result
	p.mu.Unlock()
	if _, err := p.book(ctx, res, "PAYMENT", c.amount); err != nil {
		return nil, http.StatusInternalServerError
	}
	return c, http.StatusOK
}

func (p *PSP) checkoutHandlers(mux *http.ServeMux) {
	mux.HandleFunc("GET /checkout/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		p.mu.Lock()
		c, found := p.checkouts[id]
		live := found && time.Now().Before(c.expires) && c.result == nil
		var view map[string]any
		if live {
			view = map[string]any{"ID": id, "Method": c.method, "Amount": float64(c.amount) / 100}
		}
		p.mu.Unlock()
		if !live {
			http.Error(w, "checkout unknown, expired or finished", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = checkoutPage.Execute(w, view)
	})
	mux.HandleFunc("POST /checkout/{id}", func(w http.ResponseWriter, r *http.Request) {
		c, status := p.pay(r.Context(), r.PathValue("id"), r.PostFormValue("bank"), r.PostFormValue("action") == "cancel")
		if c == nil {
			http.Error(w, "checkout unknown or expired", status)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = checkoutDone.Execute(w, map[string]any{"OK": c.result.OK})
	})
}

var checkoutPage = template.Must(template.New("checkout").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width">
<title>Pay (local test PSP)</title></head><body style="font:16px system-ui;max-width:24rem;margin:2rem auto;padding:0 1rem">
<h1>Pay RM {{printf "%.2f" .Amount}}</h1>
<p style="font-size:.85rem;color:#555">Local test {{.Method}} page. No money moves. The bank TESTFAIL declines.</p>
<form method="post" action="/checkout/{{.ID}}">
{{if eq .Method "FPX"}}<label for="bank">Bank</label>
<select id="bank" name="bank"><option>MBB</option><option>CIMB</option><option>PBB</option><option>TESTFAIL</option></select>
{{else}}<p>Scan the DuitNow QR in your banking app, then confirm here.</p>{{end}}
<button type="submit" name="action" value="pay">Pay</button>
<button type="submit" name="action" value="cancel">Cancel</button></form></body></html>`))

var checkoutDone = template.Must(template.New("checkoutDone").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Payment</title></head><body style="font:16px system-ui;max-width:24rem;margin:2rem auto">
<h1>{{if .OK}}Paid{{else}}Not paid{{end}}</h1><p>Return to the app to finish.</p></body></html>`))
