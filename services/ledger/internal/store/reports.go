package store

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/ledger/internal/chart"
	"github.com/h2a26/go/services/ledger/internal/postings"
)

// balancesAsOf returns each account's debit-positive balance at the end of business date
// date: the last closing on or before the close, plus the open days' movements up to date
// (TSD §5.12). account limits it to one account ("" for all).
func (s Store) balancesAsOf(ctx context.Context, date, account string) (map[string]int64, error) {
	rows, err := s.Pool.Query(ctx, `WITH p AS (SELECT closed_through FROM ledger_period),
		snap AS (
		  SELECT DISTINCT ON (b.account_id) b.account_id, b.closing_minor
		  FROM account_balances_daily b, p
		  WHERE p.closed_through IS NOT NULL AND b.business_date <= LEAST($1::date, p.closed_through)
		    AND ($2 = '' OR b.account_id = (SELECT id FROM accounts WHERE code = $2))
		  ORDER BY b.account_id, b.business_date DESC),
		open AS (
		  SELECT e.account_id, sum(CASE e.direction WHEN 'D' THEN e.amount_minor ELSE -e.amount_minor END) AS m
		  FROM ledger_entries e JOIN journal_transactions j ON j.id = e.txn_id, p
		  WHERE j.accounting_date <= $1::date AND (p.closed_through IS NULL OR j.accounting_date > p.closed_through)
		    AND ($2 = '' OR e.account_id = (SELECT id FROM accounts WHERE code = $2))
		  GROUP BY e.account_id)
		SELECT a.code, coalesce(s.closing_minor, 0) + coalesce(o.m, 0)
		FROM accounts a LEFT JOIN snap s ON s.account_id = a.id LEFT JOIN open o ON o.account_id = a.id
		WHERE s.account_id IS NOT NULL OR o.account_id IS NOT NULL`, date, account)
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	var code string
	var bal int64
	_, err = pgx.ForEachRow(rows, []any{&code, &bal}, func() error {
		out[code] = bal
		return nil
	})
	return out, err
}

// final reports whether every day up to date is closed.
func (s Store) final(ctx context.Context, date string) (bool, error) {
	through, err := s.ClosedThrough(ctx)
	return through != "" && date <= through, err
}

// entryOf is the chart entry an account belongs to; an account the chart no longer lists
// (a platform account Finance removed) gets an entry of its own.
func entryOf(ch chart.Chart, code string) chart.Entry {
	if e, ok := ch.Lookup(code); ok {
		return e
	}
	a, _ := postings.Describe(code)
	return chart.Entry{Key: code, Name: code + " (not in the chart)", Class: a.Kind, ReportLine: "Not in the chart"}
}

// TrialRow is one chart entry's balance.
type TrialRow struct {
	Entry         chart.Entry
	Accounts      int
	Debit, Credit int64
}

// Trial is a trial balance.
type Trial struct {
	Rows          []TrialRow
	Debit, Credit int64
	Final         bool
}

// TrialBalance sums balances at the end of date by chart entry.
func (s Store) TrialBalance(ctx context.Context, date string) (Trial, error) {
	bals, err := s.balancesAsOf(ctx, date, "")
	if err != nil {
		return Trial{}, err
	}
	ch := s.chart()
	net, count, entries := map[string]int64{}, map[string]int{}, map[string]chart.Entry{}
	for code, b := range bals {
		e := entryOf(ch, code)
		net[e.Key] += b
		count[e.Key]++
		entries[e.Key] = e
	}
	var t Trial
	for _, k := range slices.Sorted(mapsKeysOf(net)) {
		r := TrialRow{Entry: entries[k], Accounts: count[k]}
		if net[k] >= 0 {
			r.Debit = net[k]
		} else {
			r.Credit = -net[k]
		}
		t.Debit += r.Debit
		t.Credit += r.Credit
		t.Rows = append(t.Rows, r)
	}
	slices.SortStableFunc(t.Rows, func(a, b TrialRow) int { return classOrder(a.Entry.Class) - classOrder(b.Entry.Class) })
	t.Final, err = s.final(ctx, date)
	return t, err
}

func classOrder(c string) int {
	return slices.Index([]string{postings.Asset, postings.Liability, postings.Equity, postings.Revenue, postings.Expense}, c)
}

func mapsKeysOf[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// Line is a statement line on its class's normal side.
type Line struct {
	Class, ReportLine string
	Amount            int64
}

// Statements are the balance sheet at To and profit and loss over From..To.
type Statements struct {
	BalanceSheet                []Line
	Assets, Liabilities, Equity int64
	EarningsToDate              int64
	ProfitAndLoss               []Line
	Revenue, Expense            int64
	Final                       bool
}

// Statements builds the balance sheet and profit and loss (TSD §5.12).
func (s Store) Statements(ctx context.Context, from, to string) (Statements, error) {
	end, err := s.balancesAsOf(ctx, to, "")
	if err != nil {
		return Statements{}, err
	}
	f, _ := time.Parse(time.DateOnly, from)
	start, err := s.balancesAsOf(ctx, f.AddDate(0, 0, -1).Format(time.DateOnly), "")
	if err != nil {
		return Statements{}, err
	}
	ch := s.chart()
	var st Statements
	bs, pl := map[[2]string]int64{}, map[[2]string]int64{}
	for code, b := range end {
		e := entryOf(ch, code)
		onNormal := b
		if postings.NormalSide(e.Class) == postings.Credit {
			onNormal = -b
		}
		switch e.Class {
		case postings.Asset:
			st.Assets += onNormal
			bs[[2]string{e.Class, e.ReportLine}] += onNormal
		case postings.Liability:
			st.Liabilities += onNormal
			bs[[2]string{e.Class, e.ReportLine}] += onNormal
		case postings.Equity:
			st.Equity += onNormal
			bs[[2]string{e.Class, e.ReportLine}] += onNormal
		case postings.Revenue:
			st.EarningsToDate += onNormal
		case postings.Expense:
			st.EarningsToDate -= onNormal
		}
	}
	for code := range mergeKeys(end, start) {
		e := entryOf(ch, code)
		if e.Class != postings.Revenue && e.Class != postings.Expense {
			continue
		}
		moved := end[code] - start[code]
		if e.Class == postings.Revenue {
			moved = -moved
			st.Revenue += moved
		} else {
			st.Expense += moved
		}
		pl[[2]string{e.Class, e.ReportLine}] += moved
	}
	st.BalanceSheet, st.ProfitAndLoss = lines(bs), lines(pl)
	st.Final, err = s.final(ctx, to)
	return st, err
}

func mergeKeys(a, b map[string]int64) map[string]bool {
	out := map[string]bool{}
	for k := range a {
		out[k] = true
	}
	for k := range b {
		out[k] = true
	}
	return out
}

func lines(m map[[2]string]int64) []Line {
	out := make([]Line, 0, len(m))
	for k, v := range m {
		out = append(out, Line{Class: k[0], ReportLine: k[1], Amount: v})
	}
	slices.SortFunc(out, func(a, b Line) int {
		if d := classOrder(a.Class) - classOrder(b.Class); d != 0 {
			return d
		}
		if a.ReportLine < b.ReportLine {
			return -1
		}
		if a.ReportLine > b.ReportLine {
			return 1
		}
		return 0
	})
	return out
}

// HistoryEntry is one entry on an account with the balance after it.
type HistoryEntry struct {
	Ref, Type, AccountingDate, Side, Kind, Subject string
	PostedAt                                       time.Time
	Amount, Running                                int64
}

// History is a page of an account's entries.
type History struct {
	Normal  postings.Side
	Opening int64
	Entries []HistoryEntry
	Next    string
}

type cursor struct {
	Date    string    `json:"d"`
	Posted  time.Time `json:"p"`
	Txn     string    `json:"t"`
	Line    int       `json:"l"`
	Running int64     `json:"r"`
}

// AccountHistory pages through an account's entries from..to, oldest first, with the
// opening balance and the running balance (debit-positive).
func (s Store) AccountHistory(ctx context.Context, code, from, to, token string, size int) (History, error) {
	a, err := postings.Describe(code)
	if err != nil {
		return History{}, err
	}
	if size <= 0 {
		size = 50
	}
	size = min(size, 200)
	f, _ := time.Parse(time.DateOnly, from)
	open, err := s.balancesAsOf(ctx, f.AddDate(0, 0, -1).Format(time.DateOnly), code)
	if err != nil {
		return History{}, err
	}
	h := History{Normal: a.NormalSide, Opening: open[code]}
	c := cursor{Running: h.Opening}
	if token != "" {
		b, err := base64.RawURLEncoding.DecodeString(token)
		if err != nil || json.Unmarshal(b, &c) != nil {
			return History{}, apperr.New(apperr.Invalid, "", "page_token is malformed")
		}
	}
	rows, err := s.Pool.Query(ctx, `SELECT r.external_ref, t.type, to_char(t.accounting_date, 'YYYY-MM-DD'), t.posted_at, e.txn_id::text, e.line,
		e.direction, e.amount_minor, e.line_kind, coalesce(e.subject_id::text, '')
		FROM ledger_entries e JOIN journal_transactions t ON t.id = e.txn_id JOIN journal_refs r ON r.txn_id = t.id
		WHERE e.account_id = (SELECT id FROM accounts WHERE code = $1) AND t.accounting_date BETWEEN $2 AND $3
		  AND ($4 = '' OR (t.accounting_date, t.posted_at, e.txn_id, e.line) > ($4::date, $5::timestamptz, $6::uuid, $7))
		ORDER BY t.accounting_date, t.posted_at, e.txn_id, e.line LIMIT $8`,
		code, from, to, c.Date, c.Posted, nullUUID(c.Txn), c.Line, size+1)
	if err != nil {
		return History{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var e HistoryEntry
		var txn string
		var line int
		if err := rows.Scan(&e.Ref, &e.Type, &e.AccountingDate, &e.PostedAt, &txn, &line, &e.Side, &e.Amount, &e.Kind, &e.Subject); err != nil {
			return History{}, err
		}
		if len(h.Entries) == size {
			b, _ := json.Marshal(c)
			h.Next = base64.RawURLEncoding.EncodeToString(b)
			break
		}
		if e.Side == string(postings.Debit) {
			c.Running += e.Amount
		} else {
			c.Running -= e.Amount
		}
		e.Running = c.Running
		c.Date, c.Posted, c.Txn, c.Line = e.AccountingDate, e.PostedAt, txn, line
		h.Entries = append(h.Entries, e)
	}
	return h, rows.Err()
}
