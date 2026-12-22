# Load, soak and benchmarks

[Testing index](../testing.md) · Commands run from the repository root.

- [Commands](#commands)
- [History and recovery](#history-and-recovery)
- [Load profile example](#load-profile-example)

## Commands

- `make test-load`: run the bounded public-API driver. Defaults are a 100 RPS,
  30-second smoke with p95, error-rate, throughput, and final core-lag
  thresholds. Set the typed `ETHERVIEW_LOAD_*` environment inputs, encode the
  route mix as a JSON string array in `ETHERVIEW_LOAD_PATHS`, and describe the
  revision, dataset, hardware, and RPC model.
- `make benchmark`: run the raw-first chainbundle decode, validation, and clone
  allocation baselines for empty, typical, and large deterministic blocks.
  Override `BENCHTIME` with a Go benchmark duration or iteration count. These
  microbenchmarks compare implementation revisions; they are not a substitute
  for PostgreSQL or reference-capacity evidence.
- `make benchmark-integration`: use the same owned PostgreSQL 19 lifecycle as
  `make test-integration`, then benchmark idempotent core segment persistence
  plus block and transaction public projections at deterministic typical and
  large block cardinalities. It honors `INTEGRATION_DATABASE_URL` only for an
  explicitly disposable external database and accepts the same `BENCHTIME`
  override. Record the PostgreSQL version with results.
- `make test-soak`: run the same driver at the P70 reference defaults of
  500 RPS for 30 minutes. The target fixes a 5-second request timeout, p95
  below 500 ms, error rate below 0.1%, final lag no greater than two blocks,
  and successful throughput of at least 99% of target (495 RPS). The 1%
  throughput allowance covers only the bounded final in-flight drain and
  scheduler jitter; dropped admissions and failed responses remain errors, and
  the former 475 RPS floor cannot pass. This is an executable harness, not
  release evidence by itself; P70-T04 still requires the named reference
  deployment, dataset, hardware, RPC behavior, and independently captured
  resource peaks.

For published acceptance, record the revision, dataset, reference profile,
RPC model, duration, throughput, latency, error rate, index lag and required
resource measurements. Keep host details and raw runner output out of the
deliverable as specified by the [evidence rules](../testing.md#evidence-rules).

## History and recovery

Run `make test-history-load` with Docker Compose. Use
`make test-history-load-prebuilt` with the same `IMAGE` after building and
checking it separately. Run on an idle host for comparable latency. The
test owns disposable volumes and deliberately kills the writer processes.

Both layouts replay a fixed Prague chain. Genesis starts at midnight UTC.
The first 32 blocks contain 20 native transfers each, or 200 every eighth
block. Block 33 starts the next UTC day. The history source withholds
block 31 while the recent window advances to 33 across a crash. Releasing
the gap starts the clock with 32 outstanding heights including Genesis.
Four new blocks arrive during recovery. Divide 32 by elapsed seconds to
continuous Core through 37 for the net rate. Record elapsed time to all
74 execution inputs and to drained execution jobs separately. Polling
adds up to one interval of observation delay. Database size and WAL deltas
include concurrent work through the end of the read load.

The driver alternates home, blocks, transactions and one hot address at
40 RPS for 30 seconds with 16 workers. Require at least 99% throughput,
zero errors, p95 below one second and no final Core lag.

Once the first UTC day is finalized and processed, compare chart values
between layouts. The day ends with block 32 and includes Genesis, 1,360
transactions and 28,560,000 gas. Require proven zero token transfers,
Blob gas and Blob fees burned. With no Blob price samples, the average
must have no point or current value. No previous day is available.

Compare two one-block switches with one and 200 detached transfers.
Row triggers on application tables record inserts, updates and deletes
in a separate schema.
Join those records by transaction ID to the replacement in `chain_changes`.
This excludes other work on the same pooled connection. A deferred trigger
times the transaction through the probe, including lock waits and trigger
overhead, excluding commit flush. Require zero writes to the 28 fact and
projection tables listed in `TestProductionHistoryLoad` and to the three
address event indexes and factory verification attempts. Remove the probe
before backup. Pair these counts with populated integration fixtures below.

While block 31 is missing, check that block, transaction, address
transaction and withdrawal pages report partial coverage of 32–33.
Wait for Trace and Token publication on that suffix. Check internal calls
and transfers for an untouched address. Empty token, NFT and balance
directories must report the requested 0–33 range as partial. After repair,
continue saved cursors and require the original bounds, hash and revision.
Fresh pages must report
complete coverage of 0–37. For developer transactions, withdrawals, calls,
logs and ERC-20/721/1155 transfers, require `503 incomplete_range` for
0–33 and a complete empty result for 32–33 on that address. Repeat 0–33
after repair and require a complete empty result pinned to block 33.

Use the fixture's developer key to query the transfer recipient before
and after gap repair. Require HTTP 503 for both first funding and contract
creation history while coverage is incomplete. After processing, require
the first transfer at block 1, transaction index zero, and a covered 404
for creation transactions. Require `history_complete=true` and
`genesis_complete=false` in the returned batch. The public address origin must withhold the source
and transaction while incomplete, then agree with the developer response.

Before releasing the gap, check an untouched account with a positive
balance at block 33 using an independent exact-hash RPC read. With no
authenticated allocation or address observation, historical lookup must
return `503 balance_baseline_missing`. Repeat offline after backfill and
verify the other two accounts against their independent histories. Copy a
custom-format dump into a separate Compose project with a fresh PostgreSQL
volume. Compare the selection, orphan identities, finality, input digests
and transaction page with the source and between layouts. The restore
timer starts after the target database is ready. It includes the dump,
transfer and validation.

Advance the source one block and read the new finalized hash from Anvil.
Export the next block bundle and stop the source services and database.
Run the production image's offline dataset rotation against the isolated
copy using the source UUID and the new finalized anchor. Require a new
UUID and immediate takeover with a higher writer term. Reject the orphan
and regression to the backup's marker, then append the exported block
against the saved attachment. Check both the tip and finalized hash.
Start only the API on the copy. Expect `503` from `/health/ready` until
sync observes a new live head. Check that it rejects the source block
page cursor, home floor and SSE replay ID. A fresh page must still return
the same second transaction and a fresh home snapshot must show the tip.
For operational cutover follow the
[recovery procedure](../operations/recovery.md#restore-a-backup).

For asset publication and retention, run the integration cases with
verbose output. The branch test holds fork depth and transaction count
constant and varies the number of contracts and recipients from one to 200.
It checks the original PostgreSQL row versions for an event, two deltas,
a balance, code, a proxy observation, an ABI decoding and an EIP-7702
authorization per asset. Verify that switching away and back changes
selected membership without rewriting those rows. Exercise publication
eligibility separately with real UserOperation, ABI and factory workers.
After detachment the old results must disappear from current reads even
when the underlying rows survive.
The Holder cases measure a corrected two-page release and inspect the
count and page plans with up to 20,000 members.

```sh
GOFLAGS=-v go run ./e2e/cmd/testintegration -root . -packages ./internal/integration \
  -run '^Test(AssetBranchSwitch|ERC4337Stage.*|AddressLogsPublished.*|ABIStageBindsPriority.*|FactoryVerificationBackfills.*|ReviewedHolderRecovery|ReviewedHolderReadPlans)$'
```

For a separate fixed Ethereum sample, export `ETHERVIEW_HISTORY_RPC` through
the environment with block receipts, call and prestate tracing enabled.
Run once with a disposable managed PostgreSQL instance.

```sh
go run ./e2e/cmd/testintegration -root . -packages ./internal/integration \
  -benchmark '^BenchmarkMainnetHistory$' -benchtime 1x
```

This reads four blocks by hash ending at 26,683,759 at a client limit of
two requests per second. It measures Core then serial input acquisition.
Neither experiment establishes sustained provider capacity, reference
soak results or an end-to-end mainnet build time.

## Load profile example

For example:

```sh
mkdir -p artifacts
ETHERVIEW_LOAD_BASE_URL=https://explorer.example.invalid \
ETHERVIEW_LOAD_REVISION=0123456789abcdef \
ETHERVIEW_LOAD_DATASET=mainnet-snapshot-2026-07-23 \
ETHERVIEW_LOAD_HARDWARE=kubernetes-reference-profile \
ETHERVIEW_LOAD_RPC_BEHAVIOR=isolated-head-history-state \
ETHERVIEW_LOAD_PATHS='["/api/v1/status","/api/v1/blocks?limit=20&sort=desc"]' \
make test-load >artifacts/load.json
```

Use `ETHERVIEW_LOAD_API_KEY_FILE` or the process environment
`ETHERVIEW_LOAD_API_KEY` for an authenticated profile. Never place a key in a
URL, route argument, report metadata, or command-line value.
