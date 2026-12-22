# Design

## API

Requests and responses are JSON. Dates are `YYYY-MM-DD`.

| Endpoint | Purpose |
| --- | --- |
| `POST /owners` | Create an owner: `name` |
| `GET /owners` | List owners |
| `POST /funds` | Set up a fund: `name`, `inception_date`, `owners: [{owner_id, units}]` |
| `GET /funds`, `GET /funds/{fund}` | List funds, or fetch one |
| `GET /funds/{fund}/owners?as_of=` | Who owns it at the end of a day; defaults to today |
| `POST /funds/{fund}/transfers` | Record a transfer: `from_owner_id`, `to_owner_id`, `units`, `effective_date`, optional `price_usd_cents`. Needs an `Idempotency-Key` header. Returns 201, or 200 for a retry |
| `GET /funds/{fund}/transfers` | The whole ledger, in the order recorded |
| `POST /funds/{fund}/transfers/{transfer}/reversal` | Undo a transfer, or cancel a future one |

Errors look like `{"error": {"code": "insufficient_units", "message": "..."}}`. The `code` is stable.

| Status | Meaning |
| --- | --- |
| 400 | The body is not the expected JSON, has an unknown field, or has a fraction where a whole number is required |
| 404 | The fund, transfer or endpoint in the URL does not exist |
| 409 | The request contradicts what is recorded: not enough units, already reversed, name or key already used |
| 422 | A value is not allowed, including an owner id in the body that does not exist |
| 500 | An unexpected failure. Details are logged, not returned |

## Data model

- `owners`: people or entities. Separate from funds because one owner can hold several.
- `funds`: name and inception date.
- `ledger_entries`: one row per movement of units, and the only source of ownership.

| Entry type | Sender | Marked by |
| --- | --- | --- |
| Allocation | none | created with the fund |
| Transfer | seller | `idempotency_key` |
| Reversal | the original buyer | `reverses_id` |

The database itself enforces positive units, different sender and receiver, exactly one entry type, at most one reversal per transfer, and no updates, deletes or truncation. A database administrator could still disable the trigger.

## Decisions

**Sum the ledger instead of storing balances.** A stored balance can disagree with history; a calculated one cannot. The cost is reading a fund's entries on each request. If a fund grew to very many entries, periodic snapshots would be the next step.

**Lock the fund while writing.** Every write to a fund's ledger locks its row, checks the balance, then inserts. This is easy to reason about, and transfers in different funds do not block each other. The cost is that writes within one fund queue up.

**Look forward as well as back.** The seller must have the units on the effective date and on every later date. This stops a backdated transfer from invalidating a later one. It also reserves units promised in a future-dated transfer.

**Reverse on the original date.** A reversal takes the original effective date, so ownership on past dates is corrected too. This means an answer about the past can change after a correction. `recorded_at` shows when each entry was made, but there is no query for "what did we believe on that day". If the buyer has already passed the units on, those transfers must be reversed first.

**Balances are end of day.** Entries dated the same day are netted together, so units received on a day can be passed on that same day. "Today" is the UTC date.

**Whole numbers only.** Units and cents are integers, capped at 2^53-1 so that every JSON client reads them exactly. Fractions are rejected, never rounded. Percentages are rounded to four decimals for display, so they may not add up to exactly 100; units are authoritative.

## Left out

- **Authentication and audit identity.** A production system of record must know who recorded each entry.
- **Issuing and redeeming units** after setup. The total is fixed when the fund is created.
- **Fractional units.** Would need a decimal type throughout.
- **Market holidays** in the five-business-day limit.
- **Pagination** of list endpoints.
- **Editing owners and funds**, such as renames.
