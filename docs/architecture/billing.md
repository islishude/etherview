# Accounts, billing and settlement

[Architecture overview](overview.md).

This topic owns account identity, credit and settlement authority.
See [operator procedures](../operations/billing.md) and
[acceptance requirements](../testing/billing.md) for execution and validation.

- [API keys and account maintenance](#api-keys-and-account-maintenance)
- [Prepaid credit and top-up identity](#prepaid-credit-and-top-up-identity)
- [Multi-payment funding policy](#multi-payment-funding-policy)
- [Standalone multi-chain facilitator](#standalone-multi-chain-facilitator)
- [Top-up progress](#top-up-progress)

## API keys and account maintenance

- Operators create, rotate, list, and revoke deployment-wide API keys through
  the single CLI. An explicitly enabled Cookie-authenticated account boundary
  additionally manages only its own scoped keys. Its list and creation tabs
  are separate; users must revoke a key before soft-deleting it from their list.
  Soft deletion retains the revoked credential row and all billing references. Plaintext appears only in
  create/rotate output. Rotation locks the active PostgreSQL row and commits
  the replacement digest plus old-key revocation in one transaction, preserving
  owner, name, scopes, and quota policy.

- The same maintenance-role graph conditionally owns writer-only user-auth and
  prepaid-billing cleanup. It releases only expired usage reservations, reopens
  or expires the matching top-up intent when a pre-settlement payment lease
  expires, and expires untouched intents. Each account update and durable state
  transition is one PostgreSQL statement with `SKIP LOCKED` candidates; it
  never refunds committed usage or guesses a settling outcome. Split
  maintenance processes load no session pepper, billing fingerprint pepper, or
  facilitator header Secret. Failures emit only `user_auth_cleanup_failed`,
  `x402_billing_expiry_failed`, or `prepaid_billing_expiry_failed` before a
  bounded retry.

## Prepaid credit and top-up identity

- Ordinary explorer reads remain free. Only the account top-up payment
  endpoint accepts `PAYMENT-SIGNATURE`. With billing enabled, the 28
  [native developer reads](api.md#developer-reads) reserve a user's
  six-decimal credit after API-key quota and parameter validation.
  `internal/apiops` owns the stable operation IDs, weights and price table.
  ABI and source preflight on `/v2/api` reuse the corresponding native
  operations, dispatcher and account ledger. Submission and polling carry
  no credit charge. The resource digest retains its
  original `/v2/api?` encoding for historical comparisons, even when only
  a native route serves the operation. New prices affect only
  new reservations. Prices derive from explicit catalog complexity weights times
  `billing.base_price_atomic`; missing query prices fail closed. Personal billing
  converts whole-token decimal input exactly to atomic units and displays the
  complete price schedule. Request-rate quotas remain one token per request.
  Operator keys have no owner and retain a quota-controlled credit bypass.
  A successful HTTP 200 response must contain a V2 success envelope,
  a native JSON result or exactly 131072 verified blob bytes. A failed
  lookup, panic, cancellation or capture error releases the reservation.
  A committed debit precedes response delivery. An uncertain commit
  requires ledger inspection. HEAD cannot charge for a native read.
  A charge freezes the operation, complexity weight, atomic price, key and
  resource digest under the account and request ID. A duplicate from another
  authorized key of that account can read the prior outcome without receiving
  reservation ownership. Changed inputs conflict. An administrator adjustment
  records a separate credit or debit with actor, time, reason and request ID.
  Repeating the same command returns the current balance.
  Browser administration also revalidates the acting session before recording
  a role, status or session-revocation change in `user_admin_actions`.

- The first beneficiary, activity or log page uses the historical resource for
  page 1 with the same normalized filters, sort direction and page size.
  Contract evidence uses the same address or ordered address list.
  Continuations include the frozen cursor in place of a page number. Empty pages (including resumable log scans),
  failed batches and stale cursors release the hold. A native count lookup succeeds and costs one
  base unit once Core supplies the transaction count. Trace and Token counts depend on their own
  publications.

- Current ETH balances cost two base units for a single lookup and 40 for
  a batch, including a one-item batch. Its digest preserves order and
  duplicates. Each ERC-20 point read costs two units. The digest retains
  the default tag. New reads use `account.tokenbalance` or
  `stats.tokensupply`. Historical `token.tokenbalance` and
  `token.tokensupply` rows retain their original IDs and prices. A failed batch releases the entire
  reservation even when some positions have proofs.

- First funding costs ten base units. Each transaction status lookup
  costs one, including a proven failure. An absent status bit releases
  the hold. Token information costs two units. Holder pages and counts
  cost five and one respectively. A supplied release ID is part of the
  resource digest. Each verified holding or inventory page costs 100
  units. The first page retains the original page and offset encoding.
  Subsequent pages use the cursor. Empty pages, withdrawn releases and
  unverified windows release the reservation. Free explorer inventories
  and Holder reads retain their original access and cost.

- The superseded `features.x402_billing`, `billing.routes`, coarse request-
  payment limiter settings, native quota wrapper, and HTTP payment dispatcher
  do not exist. Stale YAML and environment keys fail configuration loading.
  The payment ledger accepts new reservations only through the account-top-up
  method; legacy request rows remain readable, immutable audit history and are
  still available to bounded operator inspection/reconciliation.

- Top-up intents bind user, SIWE address, chain, asset, amount, recipient, and
  expiry. x402 v2.23 exact-EVM `authorization` supports only EIP-3009 and
  Permit2. Their replay HMACs use separate domains and exclude the signature;
  Permit2 material includes owner, token, amount, canonical proxy spender,
  nonce, deadline, and witness. A valid pending settlement stores its one
  transaction hash immutably, and ordinary operator settlement reconciliation must
  reuse that hash. Automatic evidence publication records a separate payment hash
  without replacing the original submission identity.

## Multi-payment funding policy

`billing.payment_chains` owns up to 32 payment networks, each with a required public display `name`, a server-side
facilitator and up to 32 token options. Option IDs are globally unique; addresses
are unique within a chain. Required precision is 0–255. Positive integer rate
numerator/denominator converts token atomic units into six-decimal credit atomic
units with exact integer arithmetic. Fractional, zero or overflowing results fail.
Intents store the full public policy and resulting credit. Payments retain the
on-chain amount; the atomic settlement transaction posts only the snapshotted
credit to the user/explorer-chain account. The frontend selects chain then token,
clears drafts on selection changes and binds wallet operations to that option.
Explicit network selection invokes the injected wallet switch directly. Failed
switches retain the new selection, display unavailable balance and stop further
work until explicit balance-refresh retry succeeds. Payment submission is disabled
and guarded while switching or after failure; dismissing the message, editing the
amount or selecting another token on the same network does not clear the failure.
The notification names the network briefly, while the network selector retains
a separate wallet-readiness explanation. The payment-view scope retains site-bound SIWE identity
and stays on the payment network until history, prices or route departure;
restoration failure disconnects local wallet/authentication state.
Balance read failures display only unavailable, with an accessible icon retry.
Facilitator credentials are network-keyed, API/all-only secrets and never public.

## Standalone multi-chain facilitator

The x402 facilitator runs as a separate authenticated process. Explicit network
and asset routing selects an RPC and keystore/KMS signer. PostgreSQL journals
payment identity and immutable signed transactions before broadcast; a singleton
connection lock and per-chain queues prevent concurrent nonce allocation. Restart
reconciles original transactions and independently validated external payments. Account credits remain owned by the
existing API-side fenced ledger.
Configuration decoding, bounded credential resolution and runtime construction are
separate phases. Ordinary RPC URLs live in YAML; sensitive URLs use explicit
file references. Server TLS and per-chain RPC plaintext permissions are independent.
Database and bearer credentials additionally accept the fixed `X402_DATABASE_URL`
and `X402_BEARER_TOKEN` environment pairs with mutually exclusive `_FILE` variants;
nonblank environment sources override YAML file references.
HTTP handlers call transport-independent settlement operations backed by the
sqlc journal interface. Runtime construction owns reverse-order cleanup and
idempotent shutdown; `--check-config` validates local inputs without external calls.

## Top-up progress

The account top-up card presents wallet signature, facilitator submission and
transaction confirmation as distinct steps, with optional Permit2 approval
steps and bilingual unknown-outcome guidance. The API observes the facilitator's
authenticated read-only journal progress while the original settlement runs and
publishes fenced observations on the intent. Browser intent polling begins at
signed submission, preserves terminal results and known hashes, and restores
durable observations on reload. Neither progress nor a transaction hash credits
an account.

## Management presentation

A separate administrator navigation surface hosts searchable users, Billing,
and session-protected detailed sync status. User settings and payment details
use native modal drawers. Billing Overview and Payments fetch only their visible
view, with separate filter and pagination state; amounts are grouped by network
and asset.

Detailed sync status requires an active administrator session.
API keys cannot grant access. Deployments with authentication disabled omit this API.

## Automatic result reconciliation

The API/all component `21-topup-reconciliation` claims up to 32 pending payments
with two-minute PostgreSQL leases and queries authenticated facilitator results.
Network calls run outside database snapshots. Synchronous success and background
recovery use the same evidence-fenced, exactly-once credit statement. Result lookup
references contain no signature and cannot initiate another settlement. A pending
original transaction remains recoverable even when an external transfer paid the
authorization. Verification retries rotate a separate pre-settlement attempt owner;
original payment identity and terminal outcomes remain immutable.

The API rotates unresolved claims behind unexamined work. Neither intent
expiry nor explorer indexing changes a settlement obligation. The original
attempt can recover an acknowledged credit only with matching origin,
authorization, request digest, submitted transaction and transfer evidence.
Both supported direct payment methods settle one authorization per transaction.
The payment network scopes uniqueness of both the credited transaction and
authorization. Manual settlement shares the transaction constraint. Credit,
intent, payment and journal transitions commit together.

The payment POST has a separate finite request deadline selected before
user authentication, outside the ordinary API budget. HTTP observations enclose
budget enforcement, so timeout status agrees with the wire response. Configuration
validates sequential facilitator calls and ledger/response margins against the
payment and socket write budgets; see [payment deadlines](../operations/billing.md#payment-request-deadlines).
