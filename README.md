# Wallet API

A small Go wallet service for the SafeAI take-home. It supports accounts, deposits,
transfers and balances, with persistent SQLite storage, concurrent-transfer tests,
and durable idempotency. All amounts are signed 64-bit **integer paise**: `100` is ₹1.

Hosted API: https://wallet-api-production-08c6dd88.up.railway.app

Open the hosted URL and click **Start demo** to test the wallet in your browser.
The page creates an isolated session, Alice and Bob's accounts, and ₹100.00 in
Alice's wallet. Transfer funds, add demo funds, replay a request, send four
concurrent retries, try an overdraft, or attempt unauthorized balance access.
The request inspector shows the actual HTTP status, JSON response, idempotency
key and replay header. No signup, installation or reviewer token is needed.

The frontend is plain HTML/CSS/JavaScript embedded in the Go binary. It uses the
same authenticated handlers and SQLite transaction engine as the persistent API.
Each session gets a separate private temporary database and randomly generated
Alice, Bob and cashier credentials. These cannot authenticate against the main
API or another session. Browser credentials stay in memory, with no local storage
or cookies; the page never embeds configured persistent wallet credentials.

Sessions expire after 20 minutes, are removed on reset or orderly shutdown, and
are swept within a minute after expiration. Restarting the service or refreshing
the page requires a fresh demo; an abandoned session expires automatically.
There are at most 32 active sessions and 600 authenticated requests per session.
Creation has a global burst of six and refills one slot every five seconds;
the shared 64-request admission limit also applies to demo operations. This is
a bounded public demo with fictional funds, not a real-money funding endpoint.

The persistent wallet endpoints still require credentials supplied privately
by the project owner. `/api-info` returns the JSON API overview and `/healthz`
provides liveness. Demo wallet routes live under `/demo/{session_id}`; wallet
writes still require idempotency keys. `POST /demo/sessions` with `{}` creates
the temporary session (a lifecycle operation, not an idempotent financial write),
and authenticated `DELETE /demo/{session_id}` ends it. Cross-origin lifecycle
requests are refused. The UI uses only same-origin assets and a restrictive CSP.

## Run

Requires Go 1.26.11 or newer and Make. An older Go installation with automatic
toolchain selection enabled downloads the required patch release on first run.
No database server or C compiler is required.

```sh
make run
```

The API listens on `http://127.0.0.1:8080`. The first run generates random demo
credentials in `.local/clients.json` and creates `.local/wallet.db`. Subsequent
runs reuse both files. These files are private to the local OS user and ignored
by Git. Tokens are never printed by the application.

In another terminal, run the demonstration (requires Python 3):

```sh
make demo
```

It creates Alice's and Bob's accounts, deposits 10,000 paise, transfers 2,500,
replays the transfer, verifies an insufficient-funds refusal, and checks that Bob
cannot read Alice's balance and Alice cannot issue deposits. Final balances are
7,500 and 2,500 paise. Each demonstration creates fresh accounts.

```sh
make test   # all tests with Go's race detector
make check  # go vet
make build  # bin/wallet
```

To exercise the frontend's event handlers against a running API without browser
automation, run `WALLET_PLAYGROUND_URL=http://127.0.0.1:8080 node scripts/playground-smoke.mjs`
(Node 22+). This checks the real request flow and cleans up its sessions; it is
not a visual browser test. Use the hosted HTTPS URL to verify a deployment.

## Railway deployment

Deploy one service from this repository. `railway.json` supplies the build,
startup, health check and single-replica settings. Attach a persistent volume at
`/data` **before deploying** so balances and idempotency records survive restarts.
Set `WALLET_CLIENTS_JSON` as a private service variable containing the same client
array described below. Use newly generated reviewer credentials, not local demo
credentials. Never put them in the repository or public URL.

If the hosting CLI does not apply file settings, set the service build command to
`go build -trimpath -o bin/wallet ./cmd/wallet`, start command to
`bin/wallet -behind-proxy -db /data/wallet.db`, and health-check path to `/healthz`.

The process reads Railway's `PORT`. The explicit `-behind-proxy` flag permits HTTP
inside the hosting network because Railway terminates public HTTPS; do not use
that flag on an unprotected public listener. Generate a Railway HTTPS domain for
the service and use `/healthz` for its health check. Database state must stay on
the attached volume. Free-plan availability remains subject to Railway's usage
allowance and idle sleep policy.

## Temporary live link

With ngrok installed and configured, use separate demo data and credentials:

```sh
make build
bin/wallet -demo -addr 127.0.0.1:18080 \
  -db .local/live-wallet.db -auth .local/live-clients.json
```

In another terminal:

```sh
ngrok http http://127.0.0.1:18080 --inspect=false
```

Share the HTTPS URL returned by ngrok. The root URL shows the API overview;
wallet requests still require credentials. Request inspection is disabled so
the tunnel's local inspector does not record bearer tokens or request bodies.
Share reviewer credentials privately, never in a URL or public repository.

To exercise that live API, set `WALLET_DEMO_URL` to the returned HTTPS URL and
`WALLET_DEMO_AUTH` to `.local/live-clients.json`, then run `make demo`.

This is a temporary tunnel to the local machine. It stops working if the machine
sleeps, loses its connection, or either process exits. For an enduring reviewer
link, deploy on a personal host with persistent local storage and HTTPS.

## Authentication and authorization

Every wallet endpoint requires `Authorization: Bearer <token>`. Credentials map to a
server-configured principal; clients cannot choose an owner in JSON. The demo has
three principals:

| Principal | Permissions |
| --- | --- |
| `alice` | Create accounts, read own balances, transfer from own accounts |
| `bob` | Create accounts, read own balances, transfer from own accounts |
| `cashier` | Normal own-account permissions plus depositing into any account |

Transfers may credit another principal's account. Reading or spending another
principal's balance returns `404`, the same response as a missing account.
Deposit permission does **not** grant access to other principals' balances or
permission to spend their funds. Account ownership is immutable in this API.

The cashier is a trusted funding service for this exercise. A deposit does not
verify an external bank payment. A real integration must authenticate and
reconcile payment-provider confirmations before issuing deposits.

For manual requests, load the local demo credentials without displaying them:

```sh
ALICE_TOKEN=$(python3 -c 'import json; print(next(c["token"] for c in json.load(open(".local/clients.json")) if c["id"] == "alice"))')
curl http://127.0.0.1:8080/accounts \
  -H "Authorization: Bearer $ALICE_TOKEN" \
  -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: alice-account-1' \
  -d '{}'
```

Treat the credentials file and any shell variables containing tokens as secrets.
Do not enable shell tracing or commit local data. Account IDs are random 128-bit
lowercase hexadecimal strings; knowing an ID does not grant permission.

## API

`GET /` is a public API overview with request formats and authentication
instructions. `GET /healthz` is a public process-liveness check for hosting and
uptime monitoring; it does not verify database readiness. Neither exposes account
data or credentials. Provide reviewer credentials separately from a public link.

All writes require **one** `Idempotency-Key` header containing 1–128 ASCII letters,
digits, dots, underscores, colons or hyphens. Use a fresh UUID for each new logical
request and reuse it when retrying that request. Send `Content-Type:
application/json` on writes, including an empty object for account creation.

| Method and path | Request JSON | Success |
| --- | --- | --- |
| `POST /accounts` | `{}` | `201`: `id`, `balance_paise: 0`, `created_at` |
| `POST /accounts/{id}/deposits` | `{"amount_paise":10000}` | `201`: deposit record and resulting `balance_paise` |
| `POST /transfers` | `{"from_account_id":"…","to_account_id":"…","amount_paise":2500}` | `201`: transfer record |
| `GET /accounts/{id}/balance` | No body | `200`: `account_id`, `balance_paise` |

A transfer response is:

```json
{
  "id": "553bbf399011bd18274c990c7c551f60",
  "kind": "transfer",
  "from_account_id": "19e8bd868d6512caa7da10a690b5452a7",
  "to_account_id": "81ac90842874117ff723591e89c15f84c",
  "amount_paise": 2500,
  "created_at": "2026-12-02T05:00:00Z"
}
```

Example error:

```json
{"error":{"code":"insufficient_funds","message":"The source account has insufficient funds."}}
```

| Status | Meaning |
| --- | --- |
| `400` | Invalid JSON, fields, account IDs, amount, self-transfer or idempotency key |
| `401` | Missing or invalid credentials |
| `403` | Caller lacks deposit permission |
| `404` | Account missing or inaccessible; unknown route |
| `405` | Unsupported HTTP method |
| `409` | Insufficient funds, balance overflow or idempotency conflict |
| `413` | Body exceeds 4 KiB |
| `415` | Write request is not JSON |
| `500` | Unexpected internal failure |
| `503` | Admission limit, database contention or request timeout |

Error responses omit database and credential details. Responses carry
`Cache-Control: no-store`, `X-Content-Type-Options: nosniff` and a generated
`X-Request-ID`. Structured request logs contain the route template, status,
method, duration and request ID, excluding tokens, bodies and idempotency keys.

## Correctness and storage

The application consists of HTTP handlers, domain types/validation, and a SQL
store that owns whole wallet transactions. `internal/store/schema.sql` is the
embedded initial migration; `PRAGMA user_version` tracks the schema version.

- `accounts` stores an owner, current balance and creation time.
- `operations` records every successful deposit and transfer.
- `idempotency` stores the authenticated principal, key, normalized request
  fingerprint and original response body.

SQLite uses WAL, foreign keys, `synchronous=FULL`, a three-second busy timeout and
immediate write transactions. Configuration applies to every pooled connection.
STRICT tables reject noninteger stored balances; CHECK constraints reject
negative balances and invalid operation shapes. SQL parameters carry all inputs.

A transfer checks ownership, checks for a prior idempotent result, verifies the
destination, conditionally debits the source, conditionally credits the
destination, and inserts both the operation and response record. All these steps
share one transaction. A source cannot become negative, and destination addition
is guarded by `MaxInt64 - amount` before SQLite evaluates it. Any error rolls
everything back. A success response is sent only after commit.

SQLite allows one writer at a time. An immediate transaction acquires the write
reservation before inspecting wallet state, so competing transfers cannot spend
the same funds. This also serializes duplicate-key requests across independent
database connections. Reads see committed balances. Transfers conserve money;
deposits are the only supported operation that increases its total.

SQLite fits a small service with one deployment and local durable storage. It
keeps setup to one command while providing transactional guarantees. PostgreSQL
would be appropriate for multiple application instances or greater write
concurrency, using row locks acquired in consistent account-ID order. Deploy the
SQLite database on persistent local storage, not a shared network filesystem.

## Idempotency semantics

- Keys are scoped to a principal across **all** write endpoints, including
  account creation. Separate principals can safely use the same key.
- The fingerprint covers operation type, account IDs and amount. JSON whitespace
  and property order do not affect it. Unknown or duplicate fields are rejected.
- An identical retry returns the original `201` status and byte-for-byte response
  body, with `Idempotency-Replayed: true`. New results use `false`.
- Reusing a successful key for different parameters returns `409` after access
  checks. Current permissions are checked before returning a replay.
- Only successful results reserve keys. A refused transfer can be retried after
  funding the account. Transient failures do not leave partial reservations.
- Responses and money changes commit atomically and survive restart. If the
  connection drops after commit, retrying the same key recovers the saved result.
- Original response balances describe the original operation, not the current
  balance. Use the balance endpoint for a fresh value.
- Keys have no expiry in this exercise. The table grows with successful writes;
  a production retention policy must define how long retries remain protected.

On network failures, `500` or `503`, the client should retry with the **same key**
and bounded backoff. A lost response does not prove the transaction failed. This
provides at-most-one committed effect per principal/key, not an exactly-once
network-delivery guarantee.

## Security configuration

For a non-demo run, provision a JSON array of client objects in a `0600` file:
`id`, a unique cryptographically random 32-byte `token` encoded as 64 hexadecimal
characters, and `can_deposit`. The process refuses missing, weak-format,
duplicate or publicly readable credentials. Tokens are hashed in memory for
comparison. Rotating a token while retaining the principal ID preserves account
ownership and idempotency history; restart the service to load the new file.

```sh
bin/wallet -auth /private/path/clients.json -db /private/path/wallet.db
```

Plain HTTP defaults to loopback only. Other listeners require
`-tls-cert` and `-tls-key`, or explicit `-behind-proxy` for a hosting platform
that terminates HTTPS and restricts direct access. Demo mode is always restricted
to loopback. The HTTP
server sets read, header, write and idle timeouts and limits header size. Requests
have a five-second context deadline, bodies are limited to 4 KiB, and at most 64
non-static requests enter the application concurrently. Each DB pool has four
connections. This bounds application work; a public deployment also needs an
edge connection limit and rate limiting appropriate to its users.

Static API tokens are a deliberately small trusted-client authentication model.
There is no signup, password recovery, dynamic token revocation, or full identity
provider. Database and credentials files are not encrypted at rest; their host
and backups must be protected. Never publish the privileged demo deposit API as
a real-money funding endpoint.

## Tests and tradeoffs

Tests run against real temporary SQLite files. They cover successful, refused
and exact-balance transfers; ownership and deposit authorization; overflow;
rollback after injected operation-history and idempotency-write failures;
simultaneous overspending attempts through two database handles; simultaneous
duplicate deposits and transfers; opposing transfers that conserve total funds;
restart persistence; key scope and conflicts; current permissions on replay;
strict JSON, duplicate headers, request limits, credentials, and secret-free
logging. The race detector checks application data races in addition to the
database invariant assertions.

To check reachable known Go vulnerabilities:

```sh
go run golang.org/x/vuln/cmd/govulncheck@latest ./...
```

One thing I would change for a production wallet is to introduce a balanced,
immutable ledger with reconciliation and explicit reversal entries. The current
operation history is useful for inspection, but current balances remain the
authoritative state and this is not a complete accounting system. Multi-currency
support, payment-provider integration, backups/recovery drills and a managed
identity provider would be separate requirements.
