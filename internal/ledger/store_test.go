package ledger

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/annalulushi/al-augment-be/internal/testdb"
	"github.com/annalulushi/al-augment-be/migrations"
)

// Tests run on a fixed Wednesday, so five business days ahead is 2026-03-11.
const (
	inception = Date("2026-01-01")
	today     = Date("2026-03-04")
	latest    = Date("2026-03-11")
)

// fixture is a fund where Ann holds 600 units, Bob 400 and Cat none.
type fixture struct {
	*Store
	t             *testing.T
	pool          *pgxpool.Pool
	fund          Fund
	ann, bob, cat string
	keys          int
}

func setup(t *testing.T) *fixture {
	t.Helper()
	t.Parallel() // safe: every test has its own schema
	pool := testdb.New(t)
	clock := func() time.Time { return time.Date(2026, 3, 4, 15, 0, 0, 0, time.UTC) }
	f := &fixture{Store: NewStore(pool, clock), t: t, pool: pool}
	f.ann, f.bob, f.cat = f.owner("Ann"), f.owner("Bob"), f.owner("Cat")

	var err error
	f.fund, err = f.CreateFund(t.Context(), NewFund{
		Name: "Fund I", InceptionDate: inception,
		Owners: []Allocation{{f.ann, 600}, {f.bob, 400}},
	})
	if err != nil {
		t.Fatalf("create fund: %v", err)
	}
	return f
}

func (f *fixture) owner(name string) string {
	f.t.Helper()
	o, err := f.CreateOwner(f.t.Context(), name)
	if err != nil {
		f.t.Fatalf("create owner %s: %v", name, err)
	}
	return o.ID
}

func (f *fixture) transfer(from, to string, units int64, on Date) (Entry, error) {
	f.keys++
	e, _, err := f.RecordTransfer(f.t.Context(), f.fund.ID, fmt.Sprintf("key-%d", f.keys),
		NewTransfer{FromOwnerID: from, ToOwnerID: to, Units: units, EffectiveDate: on})
	return e, err
}

func (f *fixture) mustTransfer(from, to string, units int64, on Date) Entry {
	f.t.Helper()
	e, err := f.transfer(from, to, units, on)
	if err != nil {
		f.t.Fatalf("transfer: %v", err)
	}
	return e
}

// wantUnits checks every holding on a date. Owners with no units must be absent.
func (f *fixture) wantUnits(on Date, want map[string]int64) {
	f.t.Helper()
	o, err := f.Ownership(f.t.Context(), f.fund.ID, on)
	if err != nil {
		f.t.Fatalf("ownership on %s: %v", on, err)
	}
	got := map[string]int64{}
	for _, h := range o.Owners {
		got[h.OwnerID] = h.Units
	}
	if !maps.Equal(got, want) {
		f.t.Errorf("ownership on %s = %v, want %v", on, got, want)
	}
	if o.TotalUnits != 1000 {
		f.t.Errorf("total units on %s = %d, want 1000", on, o.TotalUnits)
	}
}

func (f *fixture) entryCount() int {
	f.t.Helper()
	entries, err := f.ListEntries(f.t.Context(), f.fund.ID)
	if err != nil {
		f.t.Fatalf("list entries: %v", err)
	}
	return len(entries)
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	var refusal *Error
	if !errors.As(err, &refusal) || refusal.Code != code {
		t.Errorf("error = %v, want code %q", err, code)
	}
}

func TestCreateFund(t *testing.T) {
	f := setup(t)
	if f.fund.TotalUnits != 1000 {
		t.Errorf("total units = %d, want 1000", f.fund.TotalUnits)
	}
	got, err := f.GetFund(t.Context(), f.fund.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Fund I" || got.InceptionDate != inception || got.TotalUnits != 1000 {
		t.Errorf("GetFund = %+v", got)
	}

	o, err := f.Ownership(t.Context(), f.fund.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if o.AsOf != today {
		t.Errorf("default as_of = %s, want %s", o.AsOf, today)
	}
	if len(o.Owners) != 2 || o.Owners[0].Name != "Ann" || o.Owners[0].Percent != "60.0000" ||
		o.Owners[1].Name != "Bob" || o.Owners[1].Percent != "40.0000" {
		t.Errorf("owners = %+v, want Ann 60%% then Bob 40%%", o.Owners)
	}
}

func TestCreateFundRefusals(t *testing.T) {
	f := setup(t)
	const stranger = "00000000-0000-0000-0000-000000000000"
	ok := []Allocation{{f.ann, 1}}
	tests := []struct {
		name string
		in   NewFund
		code string
	}{
		{"no name", NewFund{" ", inception, ok}, "invalid_text"},
		{"long name", NewFund{strings.Repeat("x", 201), inception, ok}, "invalid_text"},
		{"control character in name", NewFund{"a\x00b", inception, ok}, "invalid_text"},
		{"name taken in another case", NewFund{"FUND i", inception, ok}, "fund_name_taken"},
		{"no inception date", NewFund{"New", "", ok}, "invalid_date"},
		{"future inception date", NewFund{"New", "2026-03-05", ok}, "invalid_date"},
		{"no owners", NewFund{"New", inception, nil}, "owners_required"},
		{"malformed owner id", NewFund{"New", inception, []Allocation{{"ann", 1}}}, "invalid_id"},
		{"unknown owner", NewFund{"New", inception, []Allocation{{f.ann, 1}, {stranger, 1}}}, "owner_not_found"},
		{"duplicate owner", NewFund{"New", inception, []Allocation{{f.ann, 1}, {strings.ToUpper(f.ann), 1}}}, "duplicate_owner"},
		{"zero units", NewFund{"New", inception, []Allocation{{f.ann, 0}}}, "invalid_units"},
		{"negative units", NewFund{"New", inception, []Allocation{{f.ann, -5}}}, "invalid_units"},
		{"total too large", NewFund{"New", inception, []Allocation{{f.ann, MaxAmount}, {f.bob, 1}}}, "invalid_units"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := f.CreateFund(t.Context(), tt.in)
			wantCode(t, err, tt.code)
		})
	}

	funds, err := f.ListFunds(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(funds) != 1 {
		t.Errorf("%d funds exist after refused requests, want only the original", len(funds))
	}
}

// If the allocations cannot be written, the fund must not exist either.
func TestCreateFundIsAtomic(t *testing.T) {
	f := setup(t)
	if _, err := f.pool.Exec(t.Context(),
		`alter table ledger_entries add constraint fail_test check (units <> 13)`); err != nil {
		t.Fatal(err)
	}
	_, err := f.CreateFund(t.Context(), NewFund{"New", inception, []Allocation{{f.ann, 1}, {f.bob, 13}}})
	if err == nil {
		t.Fatal("create fund succeeded, want a failure")
	}
	funds, err := f.ListFunds(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(funds) != 1 {
		t.Errorf("%d funds exist, want 1: a half-created fund was left behind", len(funds))
	}
}

func TestLargestFundIsExact(t *testing.T) {
	f := setup(t)
	fund, err := f.CreateFund(t.Context(), NewFund{"Huge", inception, []Allocation{{f.ann, MaxAmount - 1}, {f.bob, 1}}})
	if err != nil {
		t.Fatal(err)
	}
	o, err := f.Ownership(t.Context(), fund.ID, today)
	if err != nil {
		t.Fatal(err)
	}
	if o.TotalUnits != MaxAmount || o.Owners[0].Units != MaxAmount-1 {
		t.Errorf("ownership = %+v, want exact units", o)
	}
}

func TestTransferChangesOwnershipFromItsDate(t *testing.T) {
	f := setup(t)
	f.mustTransfer(f.ann, f.cat, 100, "2026-02-10")

	f.wantUnits("2026-02-09", map[string]int64{f.ann: 600, f.bob: 400})
	f.wantUnits("2026-02-10", map[string]int64{f.ann: 500, f.bob: 400, f.cat: 100})
	f.wantUnits("2026-02-11", map[string]int64{f.ann: 500, f.bob: 400, f.cat: 100})
}

func TestTransferOfWholeStakeRemovesOwner(t *testing.T) {
	f := setup(t)
	f.mustTransfer(f.bob, f.ann, 400, today)
	f.wantUnits(today, map[string]int64{f.ann: 1000})
}

func TestTransferRefusals(t *testing.T) {
	f := setup(t)
	const stranger = "00000000-0000-0000-0000-000000000000"
	price := func(cents int64) *int64 { return &cents }
	tests := []struct {
		name string
		in   NewTransfer
		code string
	}{
		{"more than held", NewTransfer{f.ann, f.cat, 601, nil, today}, "insufficient_units"},
		{"from someone with none", NewTransfer{f.cat, f.ann, 1, nil, today}, "insufficient_units"},
		{"to self", NewTransfer{f.ann, strings.ToUpper(f.ann), 1, nil, today}, "same_owner"},
		{"zero units", NewTransfer{f.ann, f.cat, 0, nil, today}, "invalid_units"},
		{"negative units", NewTransfer{f.ann, f.cat, -1, nil, today}, "invalid_units"},
		{"negative price", NewTransfer{f.ann, f.cat, 1, price(-1), today}, "invalid_price"},
		{"price too large", NewTransfer{f.ann, f.cat, 1, price(MaxAmount + 1), today}, "invalid_price"},
		{"unknown receiver", NewTransfer{f.ann, stranger, 1, nil, today}, "owner_not_found"},
		{"unknown sender", NewTransfer{stranger, f.ann, 1, nil, today}, "owner_not_found"},
		{"no date", NewTransfer{f.ann, f.cat, 1, nil, ""}, "invalid_date"},
		{"impossible date", NewTransfer{f.ann, f.cat, 1, nil, "2026-02-30"}, "invalid_date"},
		{"before inception", NewTransfer{f.ann, f.cat, 1, nil, "2025-12-31"}, "date_out_of_range"},
		{"six business days ahead", NewTransfer{f.ann, f.cat, 1, nil, "2026-03-12"}, "date_out_of_range"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := f.RecordTransfer(t.Context(), f.fund.ID, "key "+tt.name, tt.in)
			wantCode(t, err, tt.code)
		})
	}

	_, _, err := f.RecordTransfer(t.Context(), stranger, "key", NewTransfer{f.ann, f.cat, 1, nil, today})
	wantCode(t, err, "fund_not_found")
	_, _, err = f.RecordTransfer(t.Context(), f.fund.ID, "", NewTransfer{f.ann, f.cat, 1, nil, today})
	wantCode(t, err, "invalid_text")

	if n := f.entryCount(); n != 2 {
		t.Errorf("ledger has %d entries after refused transfers, want 2", n)
	}
}

func TestPriceIsRecordedExactly(t *testing.T) {
	f := setup(t)
	for i, cents := range []int64{0, 1, 123_456_789, MaxAmount} {
		_, _, err := f.RecordTransfer(t.Context(), f.fund.ID, fmt.Sprint("price-", i),
			NewTransfer{f.ann, f.cat, 1, &cents, today})
		if err != nil {
			t.Fatal(err)
		}
	}
	f.mustTransfer(f.ann, f.cat, 1, today) // no price

	entries, err := f.ListEntries(t.Context(), f.fund.ID)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []int64{0, 1, 123_456_789, MaxAmount} {
		if got := entries[2+i].PriceUSDCents; got == nil || *got != want {
			t.Errorf("price %d was not returned exactly", want)
		}
	}
	if entries[6].PriceUSDCents != nil {
		t.Error("omitted price should stay null, not become a number")
	}
	f.wantUnits(today, map[string]int64{f.ann: 595, f.bob: 400, f.cat: 5})
}

// Ann sold everything in February, so she had nothing spare in January either.
func TestBackdatedTransferCannotBreakLaterOne(t *testing.T) {
	f := setup(t)
	f.mustTransfer(f.ann, f.bob, 600, "2026-02-01")
	_, err := f.transfer(f.ann, f.cat, 1, "2026-01-15")
	wantCode(t, err, "insufficient_units")
}

func TestBackdatedTransferWithinLaterBalanceIsAllowed(t *testing.T) {
	f := setup(t)
	f.mustTransfer(f.ann, f.bob, 500, "2026-02-01")
	f.mustTransfer(f.ann, f.cat, 100, "2026-01-15")
	f.wantUnits("2026-01-20", map[string]int64{f.ann: 500, f.bob: 400, f.cat: 100})
	f.wantUnits(today, map[string]int64{f.bob: 900, f.cat: 100})
}

// Units bought back later cannot cover a sale made before they were bought.
func TestTransferCannotSpendUnitsReceivedLater(t *testing.T) {
	f := setup(t)
	f.mustTransfer(f.ann, f.cat, 100, "2026-02-10")
	_, err := f.transfer(f.cat, f.bob, 100, "2026-02-09")
	wantCode(t, err, "insufficient_units")
	f.mustTransfer(f.cat, f.bob, 100, "2026-02-10") // same day is fine
}

func TestFutureTransfer(t *testing.T) {
	f := setup(t)
	pending := f.mustTransfer(f.ann, f.cat, 600, latest)

	f.wantUnits(today, map[string]int64{f.ann: 600, f.bob: 400})
	f.wantUnits("2026-03-10", map[string]int64{f.ann: 600, f.bob: 400})
	f.wantUnits(latest, map[string]int64{f.bob: 400, f.cat: 600})

	// Ann still owns the units today, but they are promised.
	_, err := f.transfer(f.ann, f.bob, 1, today)
	wantCode(t, err, "insufficient_units")

	// Reversing the pending transfer cancels it and frees them.
	if _, err := f.ReverseTransfer(t.Context(), f.fund.ID, pending.ID); err != nil {
		t.Fatalf("cancel future transfer: %v", err)
	}
	f.wantUnits(latest, map[string]int64{f.ann: 600, f.bob: 400})
	f.mustTransfer(f.ann, f.bob, 600, today)
}

func TestOwnershipDateRange(t *testing.T) {
	f := setup(t)
	for _, d := range []Date{"2025-12-31", "2026-03-12"} {
		_, err := f.Ownership(t.Context(), f.fund.ID, d)
		wantCode(t, err, "date_out_of_range")
	}
	_, err := f.Ownership(t.Context(), f.fund.ID, "yesterday")
	wantCode(t, err, "invalid_date")
}

func TestReversal(t *testing.T) {
	f := setup(t)
	mistake := f.mustTransfer(f.ann, f.cat, 100, "2026-02-10")
	reversal, err := f.ReverseTransfer(t.Context(), f.fund.ID, mistake.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reversal.Type != TypeReversal || reversal.ReversesID == nil || *reversal.ReversesID != mistake.ID ||
		reversal.EffectiveDate != mistake.EffectiveDate {
		t.Errorf("reversal = %+v", reversal)
	}

	// History now reads as though it never happened, but both entries remain.
	f.wantUnits("2026-02-10", map[string]int64{f.ann: 600, f.bob: 400})
	f.wantUnits(today, map[string]int64{f.ann: 600, f.bob: 400})
	if n := f.entryCount(); n != 4 {
		t.Errorf("ledger has %d entries, want 4", n)
	}

	_, err = f.ReverseTransfer(t.Context(), f.fund.ID, mistake.ID)
	wantCode(t, err, "already_reversed")
	_, err = f.ReverseTransfer(t.Context(), f.fund.ID, reversal.ID)
	wantCode(t, err, "not_reversible")
}

func TestReversalRefusals(t *testing.T) {
	f := setup(t)
	entries, err := f.ListEntries(t.Context(), f.fund.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.ReverseTransfer(t.Context(), f.fund.ID, entries[0].ID)
	wantCode(t, err, "not_reversible") // an allocation

	// Cat has already passed the units on, so they cannot be taken back.
	first := f.mustTransfer(f.ann, f.cat, 100, "2026-02-10")
	second := f.mustTransfer(f.cat, f.bob, 100, "2026-02-20")
	_, err = f.ReverseTransfer(t.Context(), f.fund.ID, first.ID)
	wantCode(t, err, "insufficient_units")

	// Unwinding newest first works.
	for _, id := range []string{second.ID, first.ID} {
		if _, err := f.ReverseTransfer(t.Context(), f.fund.ID, id); err != nil {
			t.Fatalf("reverse: %v", err)
		}
	}
	f.wantUnits(today, map[string]int64{f.ann: 600, f.bob: 400})

	// A transfer is only reachable through its own fund.
	other, err := f.CreateFund(t.Context(), NewFund{"Fund II", inception, []Allocation{{f.ann, 1}}})
	if err != nil {
		t.Fatal(err)
	}
	third := f.mustTransfer(f.ann, f.cat, 1, today)
	_, err = f.ReverseTransfer(t.Context(), other.ID, third.ID)
	wantCode(t, err, "transfer_not_found")
}

func TestIdempotency(t *testing.T) {
	f := setup(t)
	price := int64(5000)
	in := NewTransfer{f.ann, f.cat, 100, &price, today}

	first, created, err := f.RecordTransfer(t.Context(), f.fund.ID, "same", in)
	if err != nil || !created {
		t.Fatalf("first call: created=%v err=%v", created, err)
	}
	samePrice := price // equal value, different pointer
	in.PriceUSDCents = &samePrice
	again, created, err := f.RecordTransfer(t.Context(), f.fund.ID, "same", in)
	if err != nil || created || again.ID != first.ID {
		t.Errorf("retry: created=%v id=%s err=%v, want the original %s", created, again.ID, err, first.ID)
	}
	f.wantUnits(today, map[string]int64{f.ann: 500, f.bob: 400, f.cat: 100})

	different := in
	different.Units = 101
	_, _, err = f.RecordTransfer(t.Context(), f.fund.ID, "same", different)
	wantCode(t, err, "idempotency_key_reused")
	unpriced := in
	unpriced.PriceUSDCents = nil
	_, _, err = f.RecordTransfer(t.Context(), f.fund.ID, "same", unpriced)
	wantCode(t, err, "idempotency_key_reused")
}

// Ann has 600 units. Twenty simultaneous sales of 100 must yield exactly six.
func TestConcurrentTransfersCannotOversell(t *testing.T) {
	f := setup(t)
	errs := make([]error, 20)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() {
			_, _, errs[i] = f.RecordTransfer(context.Background(), f.fund.ID, fmt.Sprint("sale-", i),
				NewTransfer{f.ann, f.cat, 100, nil, today})
		})
	}
	wg.Wait()

	succeeded := 0
	for _, err := range errs {
		if err == nil {
			succeeded++
		} else {
			wantCode(t, err, "insufficient_units")
		}
	}
	if succeeded != 6 {
		t.Errorf("%d transfers succeeded, want 6", succeeded)
	}
	f.wantUnits(today, map[string]int64{f.bob: 400, f.cat: 600})
}

func TestConcurrentRetriesRecordOnce(t *testing.T) {
	f := setup(t)
	errs := make([]error, 10)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() {
			_, _, errs[i] = f.RecordTransfer(context.Background(), f.fund.ID, "same",
				NewTransfer{f.ann, f.cat, 100, nil, today})
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	f.wantUnits(today, map[string]int64{f.ann: 500, f.bob: 400, f.cat: 100})
}

func TestLedgerIsAppendOnly(t *testing.T) {
	f := setup(t)
	for _, sql := range []string{
		`update ledger_entries set units = 1`,
		`delete from ledger_entries`,
		`truncate ledger_entries`,
		`truncate funds cascade`,
	} {
		_, err := f.pool.Exec(t.Context(), sql)
		if err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("%s: error = %v, want an append-only refusal", sql, err)
		}
	}
	f.wantUnits(today, map[string]int64{f.ann: 600, f.bob: 400})
}

func TestMigrationsCanBeReapplied(t *testing.T) {
	f := setup(t)
	if err := migrations.Apply(t.Context(), f.pool); err != nil {
		t.Fatal(err)
	}
	f.wantUnits(today, map[string]int64{f.ann: 600, f.bob: 400})
}
