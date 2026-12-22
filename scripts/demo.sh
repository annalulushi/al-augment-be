#!/usr/bin/env bash
# Walks through the whole story against a running server. Safe to run repeatedly.
set -euo pipefail

api="${API_URL:-http://localhost:8080}"
run="$(date +%s)-$$" # keeps the fund name and idempotency key unique per run

call() { curl -sS --fail-with-body "$@"; }
get_id() { grep -m1 '"id"' | cut -d'"' -f4; }
step() { printf '\n== %s\n' "$1"; }

step "Create two owners"
ann=$(call "$api/owners" -d '{"name":"Ann"}' | get_id)
bob=$(call "$api/owners" -d '{"name":"Bob"}' | get_id)
echo "Ann is $ann"
echo "Bob is $bob"

step "Set up a fund that Ann owns outright"
fund=$(call "$api/funds" -d '{
  "name": "Demo Fund '"$run"'",
  "inception_date": "2026-01-01",
  "owners": [{"owner_id": "'"$ann"'", "units": 1000}]
}' | get_id)
echo "Fund is $fund"

step "Ann sells 250 units to Bob for \$12,500.50, effective 2026-06-30"
sale=$(call "$api/funds/$fund/transfers" -H "Idempotency-Key: sale-$run" -d '{
  "from_owner_id": "'"$ann"'",
  "to_owner_id": "'"$bob"'",
  "units": 250,
  "price_usd_cents": 1250050,
  "effective_date": "2026-06-30"
}')
echo "$sale"

step "Who owns it now"
call "$api/funds/$fund/owners"

step "Who owned it the day before the sale"
call "$api/funds/$fund/owners?as_of=2026-06-29"

step "Reverse the sale"
call -X POST "$api/funds/$fund/transfers/$(echo "$sale" | get_id)/reversal"

step "Who owns it after the reversal"
call "$api/funds/$fund/owners"

step "The full ledger keeps every entry"
call "$api/funds/$fund/transfers"
