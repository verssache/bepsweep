<h1 align="center">BepSweep</h1>

<p align="center">
  <b>A self-hosted USDT payment processor for BNB Smart Chain, in one binary.</b><br>
  Issue invoices, collect deposits at a unique address per payment, and settle
  with a double-entry ledger that proves every satoshi. Your node, your keys,
  your books.
</p>

<p align="center">
  <a href="https://github.com/verssache/bepsweep/stargazers"><img src="https://img.shields.io/github/stars/verssache/bepsweep?color=1f6feb" alt="Stars"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-1f6feb" alt="License"></a>
  <img src="https://img.shields.io/badge/Go-1.25%2B-1f6feb" alt="Go">
  <img src="https://img.shields.io/badge/chain-BNB%20Smart%20Chain-1f6feb" alt="Chain">
  <img src="https://img.shields.io/badge/database-PostgreSQL-1f6feb" alt="PostgreSQL">
</p>

<p align="center">
  <a href="#quick-start">Quick start</a> ·
  <a href="#the-api">API</a> ·
  <a href="#money-model">Ledger</a> ·
  <a href="#deposit-addresses">Contracts</a> ·
  <a href="#operations">Operations</a>
</p>

---

## Why BepSweep

Most self-hosted crypto gateways are a websocket listener that adds to a balance
column. That works until a restart, a reorg, or a retry turns into missing money.
BepSweep is built around the three things that actually protect funds: a
durable cursor, a canonical receipt check, and a ledger that balances.

- **Deposits survive everything.** The source of truth is a resumable block
  cursor advanced with `eth_getLogs`. The websocket only wakes the loop early;
  losing the socket costs seconds, not money.
- **No credit for ghost transfers.** A deposit settles only when its receipt
  still exists *and* its block hash is still canonical. Reorged blocks are
  dropped and the cursor rewinds.
- **The ledger is the ledger.** Every journal balances to zero. A user's balance
  is a cache written in the same transaction as the entries it derives from.
- **One address per payment.** Counterfactual CREATE2 forwarders mean receiving
  needs no per-user gas, and two invoices can never be confused.
- **A leaked hot key is recoverable.** The factory pins the collector; the
  operator can only sweep *into* it, and rotates through a timelocked owner.

> [!NOTE]
> Deposits and collection only. Withdrawals are deliberately out of scope.

---

## Why it is built this way

| Decision | Reason |
|---|---|
| Block cursor in Postgres, not socket state | A crash replays from the last committed block instead of losing the gap |
| `UNIQUE(chain_id, tx_hash, log_index)` for transfer identity | A transaction can contain several transfers; `tx_hash` alone silently drops the rest |
| `NUMERIC(78,0)` base units everywhere | `float64` stops being exact at 0.009 USDT and stack traces never show the loss |
| Idempotency key per journal | Retries and restarts cannot double-credit, even under concurrency |
| Receipt + block-hash verification before credit | This is the single check that defeats both reorg credits and a lying RPC |
| Ledger-first balances | Reconciliation becomes arithmetic instead of archaeology |
| Immutable collector in the factory | A compromised operator key can move funds only to the treasury |

---

## Quick start

```bash
cp .env.example .env
go run ./cmd/deploy-factory --dry-run   # prints the init code hash
go run ./cmd/deploy-factory             # deploy the factory
go run ./cmd/bepsweep                  # start the daemon
```

Requirements: **Go 1.25+**, **PostgreSQL 15+**, a BSC RPC endpoint. `solc` is only
needed when the Solidity source changes. A Telegram token is optional — the HTTP
API and the chain ingest run headless without it.

On boot the daemon refuses to start when `CREATE2_INIT_CODE_HASH` disagrees with
the compiled `Forwarder` artifact and the configured token/collector. Accepting
deposits at an address the factory will never deploy is a real bug class, so it
is a startup failure rather than a runtime surprise.

**Local stack**

```bash
docker compose -f deploy/docker-compose.yml up -d
DATABASE_URL=postgres://bepsweep:bepsweep@localhost:5432/bepsweep_pay \
  go run ./cmd/bepsweep
```

`deploy/Caddyfile` shows a TLS reverse proxy for the API.

---

## The API

Issue a key once, then create payment intents:

```bash
curl -sX POST localhost:8080/v1/api-keys \
  -H "Authorization: Bearer $API_BOOTSTRAP_KEY" -d '{"name":"shop"}'

curl -sX POST localhost:8080/v1/invoices \
  -H "Authorization: Bearer $KEY" \
  -d '{"amount":"12.50","external_id":"order-77","description":"Pro plan"}'
```

```json
{
  "id": 1, "external_id": "order-77", "status": "pending",
  "amount_wei": "12500000000000000000", "amount": "12.50",
  "received_wei": "0", "remaining_wei": "12500000000000000000",
  "payment_address": "0x…", "chain_id": 56,
  "expires_at": "…", "created_at": "…"
}
```

`amount_wei` is authoritative. `amount` is a two-decimal convenience string and
never the value you reconcile on.

| Method | Path | Purpose |
|---|---|---|
| POST | `/v1/invoices` | create a payment intent with a dedicated address |
| GET | `/v1/invoices/{id}` | fetch by id |
| GET | `/v1/invoices/by-external-id/{id}` | fetch by merchant id |
| POST / GET / DELETE | `/v1/webhooks[/{id}]` | manage endpoints (secret returned once) |
| POST / GET | `/v1/api-keys` | issue and list keys |
| POST | `/v1/api-keys/{id}/revoke` | revoke a key |
| GET | `/healthz` | head, cursor, lag, chain connectivity |
| GET | `/metrics` | Prometheus text format |

### Webhooks

Events: `invoice.created`, `invoice.paid`, `invoice.expired`, `deposit.confirmed`.

```
X-BepSweep-Event: invoice.paid
X-BepSweep-Delivery: 42
X-BepSweep-Timestamp: 1700000000
X-BepSweep-Signature: hex(hmac_sha256(secret, timestamp + "." + raw_body))
```

Recompute the HMAC over the exact raw body and compare in constant time;
`services.VerifyWebhookSignature` is the reference. Deliveries are claimed with
`SKIP LOCKED`, retried with exponential backoff, and capped at
`WEBHOOK_MAX_ATTEMPTS`.

---

## Money model

Every journal balances, so `sum(delta_wei) = 0` per transaction:

```
deposit          user_liability +X   external_onchain -X
invoice payment  revenue        +X   external_onchain -X
service spend    user_liability -X   revenue          +X
referral reward  user_liability +X   referral_expense -X
```

User liability is what the platform owes. `/reconcile` snapshots it against the
collector balance plus funds still sitting in unswept deposit addresses, stores
the run, and alerts on any gap.

```mermaid
flowchart LR
  C["BSC<br/>HTTP · WSS · factory"]
  I["ingest<br/>cursor · reorg guard"]
  D[("ledger<br/>invoices · transfers")]
  S["API · webhooks · metrics"]

  C --> I --> D --> S
```

The websocket is a latency hint. Truth is the cursor, the canonical block hash,
and the ledger.

---

## Deposit addresses

A deposit address is the counterfactual address of a `Forwarder` whose token and
collector are immutables. Receiving costs the user no gas; the first collection
deploys and sweeps in one operator transaction:

```
deployAndSweep(salt) → new Forwarder{salt}(token, collector); Forwarder.sweep()
```

- `token` and `collector` are immutable — the factory cannot be repointed.
- Only `operator` triggers sweeps, and swept funds can only reach `collector`.
- `owner` rotates `operator` through a two-step, 2-day timelocked handover
  (`proposeOperator` / `acceptOperator`), so a leaked key is recoverable without
  redeploying.

Verify the factory on a block explorer with the compiler version, optimizer
settings, and constructor args `token, collector, operator, owner`.

---

## Operations

- `/collect` runs a sweep now; the cron schedule toggles from `/admin`.
- `/reconcile` stores a liability snapshot and alerts on drift.
- `/healthz` reports `degraded` when the cursor lags the head or the last ingest
  tick failed.
- Metrics worth paging on: `bepsweep_ingest_lag_blocks`,
  `bepsweep_pending_deposits`, `bepsweep_reorgs_detected_total`,
  `bepsweep_deposits_credited_total`, `bepsweep_user_liability_wei`,
  `bepsweep_collector_balance_wei`, `bepsweep_webhooks_failed_total`.

---

## Tests

```bash
go test ./...                                   # unit
TEST_DATABASE_URL=postgres://… go test ./...    # + database suites
```

The database suites cover the paths where money appears: exactly-once settlement,
invoice payments booked as revenue, referral vesting inside the settlement
transaction, overdraw rejection, idempotent debits, and the HTTP invoice contract.
The ingest suite reorgs a fake chain under the scanner and asserts the cursor
rewinds and transfers are dropped.

`scripts/smoke_bootstrap.sh` boots the real binary headless and drives the invoice
API end to end.

---

## Layout

```
cmd/bepsweep           daemon: compose services, own the lifecycle
cmd/deploy-factory      deploy the CREATE2 factory, print the init code hash
contracts/              Forwarder, ForwarderFactory, compiled artifacts
internal/chain          JSON-RPC: getLogs, receipts, headers, balanceOf
internal/ingest         block-cursor scanner, reorg handling, websocket wake
internal/services       payment routing, settlement, invoices, sweeps, webhooks
internal/database       schema + repositories (ledger, transfers, invoices, …)
internal/api            HTTP API, auth, health, metrics
internal/money          exact base-unit arithmetic
internal/observability  Prometheus registry
internal/telegram       optional Telegram chat surface
```

---

## Security notes

- Never commit `.env`; rotate the operator key if it leaks.
- Point `CREATE2_OWNER_ADDRESS` at a multisig at deploy time.
- Keep the operator wallet funded with BNB for sweep gas.
- Run PostgreSQL on a private network with backups.
- Deposits are read from the chain, never from user claims.

---

## Contributing

```bash
go build ./... && go vet ./...
go test ./...
TEST_DATABASE_URL=postgres://… go test ./...
```

The database suites truncate their tables — point `TEST_DATABASE_URL` at a
disposable database.

## License

Apache-2.0. See [LICENSE](LICENSE).
