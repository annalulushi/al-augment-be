# Fund ownership ledger

A small backend service that is the system of record for who owns a fund. It can:

- set up a fund with its initial owners
- show who owns it, today or on any date since it began
- record ownership changing hands, and reverse mistakes

Built with Go and Postgres. See [INTENT.md](./INTENT.md) for the write-up.

## Build and run

You need Docker, running. Nothing else.

```bash
docker compose up --build
```

This builds the service, starts Postgres, creates the schema and serves the API at `http://localhost:8080`. It is ready when the log says `listening`. If port 8080 is taken, put `PORT=9090` in front of the command.

Stop with Ctrl-C. Data is kept between runs; to erase it and remove all containers:

```bash
docker compose --profile test down -v
```

## Test

```bash
docker compose run --build --rm test
```

Tests run against a real, separate Postgres with Go's race detector on. They cover overselling, backdated and future transfers, reversals, retries and simultaneous sales.

## Walkthrough

To see everything at once, run `./scripts/demo.sh` in a second terminal. Or go step by step:

**1. Create two owners** and keep their ids.

```bash
get_id() { grep -m1 '"id"' | cut -d'"' -f4; }
ANN=$(curl -s localhost:8080/owners -d '{"name":"Ann"}' | get_id)
BOB=$(curl -s localhost:8080/owners -d '{"name":"Bob"}' | get_id)
```

**2. Set up a fund** that Ann owns outright.

```bash
FUND=$(curl -s localhost:8080/funds -d '{
  "name": "Fund I", "inception_date": "2026-01-01",
  "owners": [{"owner_id": "'$ANN'", "units": 1000}]
}' | get_id)
```

**3. Record a sale** of 250 units to Bob for $12,500.50.

```bash
curl -s localhost:8080/funds/$FUND/transfers -H 'Idempotency-Key: sale-1' -d '{
  "from_owner_id": "'$ANN'", "to_owner_id": "'$BOB'", "units": 250,
  "price_usd_cents": 1250050, "effective_date": "2026-06-30"
}'
```

**4. See who owns it** now (Ann 75%, Bob 25%), and the day before the sale (Ann 100%).

```bash
curl -s "localhost:8080/funds/$FUND/owners"
curl -s "localhost:8080/funds/$FUND/owners?as_of=2026-06-29"
```

**5. See the full history.** To undo a transfer, `POST` to `/funds/{fund}/transfers/{transfer}/reversal`.

```bash
curl -s "localhost:8080/funds/$FUND/transfers"
```

## How it works

- **The ledger is the only truth.** Holdings are added up from an append-only list of entries. No balance is stored, and the database rejects edits and deletes.
- **Nobody can go negative on any date.** A transfer is checked against the seller's balance on its date and every later date. Writes to a fund happen one at a time, so simultaneous sales cannot oversell.
- **Ownership is whole units.** Percentages are calculated from them. Price is an optional record in whole cents.
- **Transfers can be dated up to five business days ahead.** Weekends are skipped, but holidays are not.
- **Retries are safe.** Sending a transfer again with the same `Idempotency-Key` returns the original.

There is no authentication, so do not expose this service publicly. The full API, trade-offs and omissions are in [docs/design.md](docs/design.md).
