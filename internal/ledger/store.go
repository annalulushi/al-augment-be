package ledger

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store reads and writes the ledger in Postgres.
type Store struct {
	pool *pgxpool.Pool
	now  func() time.Time
}

// NewStore takes the clock as an argument so that date rules can be tested.
func NewStore(pool *pgxpool.Pool, now func() time.Time) *Store {
	return &Store{pool: pool, now: now}
}

// querier is satisfied by both a pool and a transaction.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// ---- Owners ----

func (s *Store) CreateOwner(ctx context.Context, name string) (Owner, error) {
	name, err := cleanText("name", name)
	if err != nil {
		return Owner{}, err
	}
	o := Owner{Name: name}
	err = s.pool.QueryRow(ctx,
		`insert into owners (name) values ($1) returning id::text, created_at`, name).
		Scan(&o.ID, &o.CreatedAt)
	if err != nil {
		return Owner{}, fmt.Errorf("insert owner: %w", err)
	}
	return o, nil
}

func (s *Store) ListOwners(ctx context.Context) ([]Owner, error) {
	rows, err := s.pool.Query(ctx,
		`select id::text, name, created_at from owners order by created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("list owners: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (o Owner, err error) {
		err = row.Scan(&o.ID, &o.Name, &o.CreatedAt)
		return o, err
	})
}

// requireOwners refuses the request unless every id is a known owner.
func requireOwners(ctx context.Context, q querier, ids ...string) error {
	var missing string
	err := q.QueryRow(ctx, `
		select id::text from unnest($1::text[]::uuid[]) as wanted (id)
		where not exists (select from owners where owners.id = wanted.id)
		limit 1`, ids).Scan(&missing)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check owners: %w", err)
	}
	return refuse(Invalid, "owner_not_found", "owner %s does not exist", missing)
}

// ---- Funds ----

// CreateFund records a fund and its initial owners, or nothing at all.
func (s *Store) CreateFund(ctx context.Context, in NewFund) (Fund, error) {
	in, err := in.clean(dateOf(s.now()))
	if err != nil {
		return Fund{}, err
	}
	fund := Fund{Name: in.Name, InceptionDate: in.InceptionDate}
	ownerIDs := make([]string, len(in.Owners))
	units := make([]int64, len(in.Owners))
	for i, a := range in.Owners {
		ownerIDs[i], units[i] = a.OwnerID, a.Units
		fund.TotalUnits += a.Units
	}

	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := requireOwners(ctx, tx, ownerIDs...); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `
			insert into funds (name, inception_date) values ($1, $2::text::date)
			returning id::text, created_at`, in.Name, string(in.InceptionDate)).
			Scan(&fund.ID, &fund.CreatedAt)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.ConstraintName == "funds_name_key" {
			return refuse(Conflict, "fund_name_taken", "a fund named %q already exists", in.Name)
		}
		if err != nil {
			return fmt.Errorf("insert fund: %w", err)
		}
		_, err = tx.Exec(ctx, `
			insert into ledger_entries (fund_id, to_owner_id, units, effective_date)
			select $1::text::uuid, a.owner_id::uuid, a.units, $2::text::date
			from unnest($3::text[], $4::bigint[]) with ordinality as a (owner_id, units, n)
			order by a.n`,
			fund.ID, string(in.InceptionDate), ownerIDs, units)
		if err != nil {
			return fmt.Errorf("insert allocations: %w", err)
		}
		return nil
	})
	if err != nil {
		return Fund{}, err
	}
	return fund, nil
}

// Transfers never change a fund's total, so it is the sum of its allocations.
const selectFund = `
	select f.id::text, f.name, f.inception_date::text, f.created_at,
	       (select sum(units)::bigint from ledger_entries e
	        where e.fund_id = f.id and e.from_owner_id is null)
	from funds f `

func scanFund(row pgx.CollectableRow) (f Fund, err error) {
	err = row.Scan(&f.ID, &f.Name, &f.InceptionDate, &f.CreatedAt, &f.TotalUnits)
	return f, err
}

func (s *Store) ListFunds(ctx context.Context) ([]Fund, error) {
	rows, err := s.pool.Query(ctx, selectFund+`order by f.created_at, f.id`)
	if err != nil {
		return nil, fmt.Errorf("list funds: %w", err)
	}
	return pgx.CollectRows(rows, scanFund)
}

func (s *Store) GetFund(ctx context.Context, id string) (Fund, error) {
	return getFund(ctx, s.pool, id, "")
}

func getFund(ctx context.Context, q querier, id, lock string) (Fund, error) {
	id, err := cleanID("fund id", id)
	if err != nil {
		return Fund{}, err
	}
	rows, err := q.Query(ctx, selectFund+`where f.id = $1::text::uuid `+lock, id)
	if err != nil {
		return Fund{}, fmt.Errorf("get fund: %w", err)
	}
	fund, err := pgx.CollectExactlyOneRow(rows, scanFund)
	if errors.Is(err, pgx.ErrNoRows) {
		return Fund{}, refuse(NotFound, "fund_not_found", "fund %s does not exist", id)
	}
	if err != nil {
		return Fund{}, fmt.Errorf("get fund: %w", err)
	}
	return fund, nil
}

// lockFund makes the caller the only writer to this fund until tx ends. Every
// change to a fund's ledger must hold this lock while it checks balances.
func lockFund(ctx context.Context, tx pgx.Tx, id string) (Fund, error) {
	return getFund(ctx, tx, id, "for update of f")
}

// checkInRange refuses dates before inception or too far in the future.
func (s *Store) checkInRange(field string, d Date, fund Fund) error {
	latest := dateOf(addBusinessDays(s.now(), MaxBusinessDaysAhead))
	if d < fund.InceptionDate || d > latest {
		return refuse(Invalid, "date_out_of_range",
			"%s must be from %s (the fund's inception) to %s (%d business days from today)",
			field, fund.InceptionDate, latest, MaxBusinessDaysAhead)
	}
	return nil
}

// ---- Ownership ----

// Ownership returns who owns the fund at the end of asOf, or today if empty.
func (s *Store) Ownership(ctx context.Context, fundID string, asOf Date) (Ownership, error) {
	if asOf == "" {
		asOf = dateOf(s.now())
	}
	if err := asOf.validate("as_of"); err != nil {
		return Ownership{}, err
	}
	fund, err := s.GetFund(ctx, fundID)
	if err != nil {
		return Ownership{}, err
	}
	if err := s.checkInRange("as_of", asOf, fund); err != nil {
		return Ownership{}, err
	}

	rows, err := s.pool.Query(ctx, `
		with movements as (
			select to_owner_id as owner_id, units from ledger_entries
			where fund_id = $1::text::uuid and effective_date <= $2::text::date
			union all
			select from_owner_id, -units from ledger_entries
			where fund_id = $1::text::uuid and effective_date <= $2::text::date
			  and from_owner_id is not null
		), holdings as (
			select owner_id, sum(units) as units from movements
			group by owner_id having sum(units) <> 0
		)
		select o.id::text, o.name, h.units::bigint,
		       round(h.units * 100 / sum(h.units) over (), 4)::text
		from holdings h join owners o on o.id = h.owner_id
		order by h.units desc, o.name, o.id`, fund.ID, string(asOf))
	if err != nil {
		return Ownership{}, fmt.Errorf("get ownership: %w", err)
	}
	holdings, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (h Holding, err error) {
		err = row.Scan(&h.OwnerID, &h.Name, &h.Units, &h.Percent)
		return h, err
	})
	if err != nil {
		return Ownership{}, fmt.Errorf("get ownership: %w", err)
	}

	result := Ownership{FundID: fund.ID, AsOf: asOf, Owners: holdings}
	for _, h := range holdings {
		result.TotalUnits += h.Units
	}
	if result.TotalUnits != fund.TotalUnits {
		return Ownership{}, fmt.Errorf("ledger for fund %s is corrupt: holdings on %s sum to %d, expected %d",
			fund.ID, asOf, result.TotalUnits, fund.TotalUnits)
	}
	return result, nil
}

// requireAvailable refuses unless the owner can give up units on the given date
// without going negative then or on any later date. Looking ahead is what stops
// a backdated transfer from spending units that were already passed on, and
// what reserves units promised in a future-dated transfer.
//
// The caller must hold the fund lock.
func requireAvailable(ctx context.Context, tx pgx.Tx, fundID, ownerID string, on Date, units int64) error {
	var available int64
	err := tx.QueryRow(ctx, `
		with daily as (
			select effective_date as day,
			       sum(case when to_owner_id = $2::text::uuid then units else -units end) as net
			from ledger_entries
			where fund_id = $1::text::uuid and $2::text::uuid in (from_owner_id, to_owner_id)
			group by effective_date
		), balances as (
			select day, sum(net) over (order by day) as balance from daily
		)
		select least(
			coalesce((select sum(net) from daily where day <= $3::text::date), 0),
			(select min(balance) from balances where day > $3::text::date)
		)::bigint`, fundID, ownerID, string(on)).Scan(&available)
	if err != nil {
		return fmt.Errorf("check available units: %w", err)
	}
	if available < units {
		return refuse(Conflict, "insufficient_units",
			"owner %s has %d units available to give up from %s onward, but %d are needed",
			ownerID, available, on, units)
	}
	return nil
}

// ---- Ledger entries ----

const entryColumns = `
	id::text, fund_id::text, from_owner_id::text, to_owner_id::text, units,
	price_usd_cents, effective_date::text, recorded_at, reverses_id::text `

func scanEntry(row pgx.CollectableRow) (e Entry, err error) {
	err = row.Scan(&e.ID, &e.FundID, &e.FromOwnerID, &e.ToOwnerID, &e.Units,
		&e.PriceUSDCents, &e.EffectiveDate, &e.RecordedAt, &e.ReversesID)
	switch {
	case e.FromOwnerID == nil:
		e.Type = TypeAllocation
	case e.ReversesID != nil:
		e.Type = TypeReversal
	default:
		e.Type = TypeTransfer
	}
	return e, err
}

// oneEntry runs a query that returns entryColumns for at most one row. It
// returns pgx.ErrNoRows if there is none.
func oneEntry(ctx context.Context, q querier, sql string, args ...any) (Entry, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return Entry{}, err
	}
	return pgx.CollectExactlyOneRow(rows, scanEntry)
}

// ListEntries returns the fund's whole ledger in the order it was recorded.
func (s *Store) ListEntries(ctx context.Context, fundID string) ([]Entry, error) {
	fund, err := s.GetFund(ctx, fundID)
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `select `+entryColumns+`
		from ledger_entries where fund_id = $1::text::uuid order by seq`, fund.ID)
	if err != nil {
		return nil, fmt.Errorf("list entries: %w", err)
	}
	return pgx.CollectRows(rows, scanEntry)
}

// RecordTransfer moves units between owners. Repeating a call with the same key
// returns the original entry with created=false instead of moving units again.
func (s *Store) RecordTransfer(ctx context.Context, fundID, key string, in NewTransfer) (entry Entry, created bool, err error) {
	if key, err = cleanText("Idempotency-Key", key); err != nil {
		return Entry{}, false, err
	}
	if in, err = in.clean(); err != nil {
		return Entry{}, false, err
	}

	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		fund, err := lockFund(ctx, tx, fundID)
		if err != nil {
			return err
		}

		entry, err = oneEntry(ctx, tx, `select `+entryColumns+` from ledger_entries
			where fund_id = $1::text::uuid and idempotency_key = $2`, fund.ID, key)
		if err == nil {
			if !entry.matches(in) {
				return refuse(Conflict, "idempotency_key_reused",
					"this Idempotency-Key was already used for a different transfer")
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("look up idempotency key: %w", err)
		}

		if err := s.checkInRange("effective_date", in.EffectiveDate, fund); err != nil {
			return err
		}
		if err := requireOwners(ctx, tx, in.FromOwnerID, in.ToOwnerID); err != nil {
			return err
		}
		if err := requireAvailable(ctx, tx, fund.ID, in.FromOwnerID, in.EffectiveDate, in.Units); err != nil {
			return err
		}
		entry, err = oneEntry(ctx, tx, `
			insert into ledger_entries
				(fund_id, from_owner_id, to_owner_id, units, price_usd_cents, effective_date, idempotency_key)
			values ($1::text::uuid, $2::text::uuid, $3::text::uuid, $4, $5, $6::text::date, $7)
			returning `+entryColumns,
			fund.ID, in.FromOwnerID, in.ToOwnerID, in.Units, in.PriceUSDCents, string(in.EffectiveDate), key)
		if err != nil {
			return fmt.Errorf("insert transfer: %w", err)
		}
		created = true
		return nil
	})
	if err != nil {
		return Entry{}, false, err
	}
	return entry, created, nil
}

// ReverseTransfer undoes a transfer by recording its mirror image on the same
// effective date, so ownership reads as if the transfer never happened while
// both entries stay in the ledger.
func (s *Store) ReverseTransfer(ctx context.Context, fundID, transferID string) (Entry, error) {
	transferID, err := cleanID("transfer id", transferID)
	if err != nil {
		return Entry{}, err
	}

	var reversal Entry
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		fund, err := lockFund(ctx, tx, fundID)
		if err != nil {
			return err
		}
		original, err := oneEntry(ctx, tx, `select `+entryColumns+` from ledger_entries
			where fund_id = $1::text::uuid and id = $2::text::uuid`, fund.ID, transferID)
		if errors.Is(err, pgx.ErrNoRows) {
			return refuse(NotFound, "transfer_not_found", "transfer %s does not exist in this fund", transferID)
		}
		if err != nil {
			return fmt.Errorf("get transfer: %w", err)
		}
		if original.Type != TypeTransfer {
			return refuse(Conflict, "not_reversible", "only transfers can be reversed; this entry is a %s", original.Type)
		}

		var reversed bool
		if err := tx.QueryRow(ctx, `select exists (
			select from ledger_entries where reverses_id = $1::text::uuid)`, original.ID).Scan(&reversed); err != nil {
			return fmt.Errorf("check for reversal: %w", err)
		}
		if reversed {
			return refuse(Conflict, "already_reversed", "transfer %s has already been reversed", original.ID)
		}

		if err := requireAvailable(ctx, tx, fund.ID, original.ToOwnerID, original.EffectiveDate, original.Units); err != nil {
			return err
		}
		reversal, err = oneEntry(ctx, tx, `
			insert into ledger_entries
				(fund_id, from_owner_id, to_owner_id, units, effective_date, reverses_id)
			select fund_id, to_owner_id, from_owner_id, units, effective_date, id
			from ledger_entries where id = $1::text::uuid
			returning `+entryColumns, original.ID)
		if err != nil {
			return fmt.Errorf("insert reversal: %w", err)
		}
		return nil
	})
	if err != nil {
		return Entry{}, err
	}
	return reversal, nil
}
