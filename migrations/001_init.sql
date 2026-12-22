create table owners (
    id         uuid primary key default gen_random_uuid(),
    name       text not null check (name <> ''),
    created_at timestamptz not null default clock_timestamp()
);

create table funds (
    id             uuid primary key default gen_random_uuid(),
    name           text not null check (name <> ''),
    inception_date date not null,
    created_at     timestamptz not null default clock_timestamp()
);

create unique index funds_name_key on funds (lower(name));

-- The single source of truth for ownership. Holdings are always summed from
-- these rows; no balance is stored anywhere.
create table ledger_entries (
    id              uuid primary key default gen_random_uuid(),
    seq             bigint generated always as identity unique,
    fund_id         uuid not null references funds (id),
    from_owner_id   uuid references owners (id),
    to_owner_id     uuid not null references owners (id),
    units           bigint not null check (units > 0),
    price_usd_cents bigint check (price_usd_cents >= 0),
    effective_date  date not null,
    recorded_at     timestamptz not null default clock_timestamp(),
    idempotency_key text,
    reverses_id     uuid,

    check (from_owner_id <> to_owner_id),

    -- Every row is exactly one of: an initial allocation (no sender),
    -- a transfer (has an idempotency key) or a reversal (points at a transfer).
    constraint ledger_entries_one_kind check (
        num_nonnulls(idempotency_key, reverses_id)
            = case when from_owner_id is null then 0 else 1 end
    ),

    -- A transfer can be reversed once, and only within its own fund.
    constraint ledger_entries_reversed_once unique (reverses_id),
    unique (id, fund_id),
    foreign key (reverses_id, fund_id) references ledger_entries (id, fund_id),

    constraint ledger_entries_idempotency_key unique (fund_id, idempotency_key)
);

create index ledger_entries_fund_date on ledger_entries (fund_id, effective_date);

create function reject_ledger_change() returns trigger language plpgsql as $$
begin
    raise exception 'ledger_entries is append-only: % is not allowed', tg_op;
end;
$$;

create trigger ledger_entries_append_only
    before update or delete or truncate on ledger_entries
    for each statement execute function reject_ledger_change();
