# Interpretation and Scope

First, I read the three minimum requirements in the problem statement: set up, view ownership, and record transactions. Then, I prompted Claude so we could collaborate on writing an implementation plan. In the first draft, I agreed with its recommendations regarding tech stack, units, and ownership.

For the second draft of the plan, I asked Claude to account for the project's ancillary requirements: run by a single shell command, test coverage, and [README.md](README.md).

There were three assumptions Claude asked me to give clarification on:

1. Units
2. Whether future-dated transfers should be supported
3. Whether we should include a reversal endpoint

The third draft is the one that Claude implemented--feel free to review it in the [transcript](.claude/transcript.md).

# Data Model and Invariants

## Ownership

The data models in this project are defined in [ledger.go](internal/ledger/ledger.go#80). A lightweight local Postgres database is defined in [store.go](internal/ledger/store.go). Claude-generated descriptions of the Fund, Owner, and Entry tables and a high-level diagram of their relationships is below.

- `owners`: people or entities. Separate from funds because one owner can hold several.
- `funds`: name and inception date.
- `ledger_entries`: one row per movement of units, and the only source of ownership.

```mermaid
erDiagram
    funds ||--|{ ledger_entries : "has"
    owners ||--o{ ledger_entries : "receives units (to)"
    owners |o--o{ ledger_entries : "gives up units (from)"
    ledger_entries |o--o| ledger_entries : "is reversed by"

    owners {
        uuid id PK
        text name
        timestamptz created_at
    }
    funds {
        uuid id PK
        text name UK "case-insensitive"
        date inception_date
        timestamptz created_at
    }
    ledger_entries {
        uuid id PK
        bigint seq UK "order recorded"
        uuid fund_id FK
        uuid from_owner_id FK "null for an allocation"
        uuid to_owner_id FK
        bigint units "above 0"
        bigint price_usd_cents "optional"
        date effective_date
        timestamptz recorded_at
        text idempotency_key UK "transfers only, unique per fund"
        uuid reverses_id FK, UK "reversals only"
    }
```

The migration runner also keeps a `schema_migrations` table, which lists the migrations already applied.

## Database-Level Invariants

- Units must be positive
- In each transaction, the sender and receiver must not be the same
- Each transfer can have at most one reversal
- Within each ledger, no updates, deletions, or truncations
- Each ledger is append-only

# Key Decisions

Regarding the assumptions listed in Interpretation and Scope, below are my decisions:

1. Units: I specified whole numbers, rounded to the nearest cent in USD because I didn't see a reason to over-complicate. In the next turn, I agreed with Claude's recommendation that ownership should be recorded in whole units--again, for simplicity.
2. Whether future-dated transfers should be supported: I said we should implement this, as long as the transfer is within 3-5 business days. In the next turn, we agreed on up to 5 days ahead, weekdays only--typical for a financial institution. I considered excluding US holidays, but since the investments are in private companies that aren't necessarily US-based, I saw no reason to artificially add complexity.
3. Whether we should include a reversal endpoint: I said yes even though it was out of scope, as any fiat-based ledger should always include reversal in case of user error or audits.

# Verification

## Unit Tests

See the following files:

- [httpapi_test.go](internal/httpapi/httpapi_test.go)
- [ledger_test.go](internal/ledger/ledger_test.go)
- [store_test.go](internal/ledger/store_test.go)

## Test Database

See [testdb.go](internal/testdb/testdb.go).

## Manual Testing

After Claude wrote the code, I did the following:

1. Ran unit tests via `docker compose run --build --rm test`.
2. Started the service via `docker compose up --build`.
3. Ran the demo script via `./scripts/demo.sh`.
   <details>
   <summary>The most relevant part of the output is excerpted here</summary>

```

== The full ledger keeps every entry
{
"transfers": [
{
"id": "40b99fa4-491f-4487-add9-2a1939825c98",
"type": "allocation",
"fund_id": "08d4d16f-4a51-4cdf-9111-de18b4a6d52e",
"from_owner_id": null,
"to_owner_id": "8770ad40-71a2-407f-88ea-e0d5ee0e3162",
"units": 1000,
"price_usd_cents": null,
"effective_date": "2026-01-01",
"recorded_at": "2026-12-22T21:59:09.41643Z",
"reverses_id": null
},
{
"id": "491997b4-1140-44ba-bf97-be247a049abd",
"type": "transfer",
"fund_id": "08d4d16f-4a51-4cdf-9111-de18b4a6d52e",
"from_owner_id": "8770ad40-71a2-407f-88ea-e0d5ee0e3162",
"to_owner_id": "678b711c-846a-4278-918f-4b6d15ea4d96",
"units": 250,
"price_usd_cents": 1250050,
"effective_date": "2026-06-30",
"recorded_at": "2026-12-22T21:59:09.429151Z",
"reverses_id": null
},
{
"id": "9dd4a1c9-b72a-4426-8ab2-c0bcfee2eca5",
"type": "reversal",
"fund_id": "08d4d16f-4a51-4cdf-9111-de18b4a6d52e",
"from_owner_id": "678b711c-846a-4278-918f-4b6d15ea4d96",
"to_owner_id": "8770ad40-71a2-407f-88ea-e0d5ee0e3162",
"units": 250,
"price_usd_cents": null,
"effective_date": "2026-06-30",
"recorded_at": "2026-12-22T21:59:09.46027Z",
"reverses_id": "491997b4-1140-44ba-bf97-be247a049abd"
}
]
}

```

</details>

4. Cloned the repo into a new directory and re-ran steps 1-3 to replicate the end-to-end flow.

# AI Usage

This document was written entirely by me. I explicitly chose not to send Claude the PDF prompt so you can better understand my 0-1 decision-making process.

See [transcript.md](.claude/transcript.md) for the conversation I had with Claude on December 22nd, 2026 that generated the code, and [design.md](docs/design.md) for the design doc Claude wrote.

## Claude Configuration

The only custom hook I have requires Claude to update the [README.md](README.md) and any relevant planning docs before each commit. I set this up in the spring of 2026 because I prefer to keep a strong paper trail due to the speed with which we can now write massive amounts of code. I also use Anthropic's `claude-md-management` plugin to keep agentic artifacts up to date.

# What Comes Next

Ranked in order of how I would prioritize:

- Add authentication and KYC identity verification, for user comfort and future-proofing via Stripe's [Identity](https://docs.stripe.com/identity) product.
- Non-USD support, to increase the number of potential clients via Stripe's [Financial Connections](https://docs.stripe.com/financial-connections) integration.
- Increased timeline for future transfers.
- Add support for non-ACH payments via Stripe's [Payment Element](https://docs.stripe.com/payments/payment-element). Within the US, this easily unlocks electronic payments via PayPal and BNPLs such as Klarna.
- Non-fiat currency support, which is essentially handled for free from a technical and product perspective for individuals via [Link](https://docs.stripe.com/payments/link/link-payment-methods), my area of expertise. Stripe's [fiat-to-crypto onramp](https://docs.stripe.com/crypto/onramp) has also been available since at least 2023.
