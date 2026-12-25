import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";

import { compile, digest } from "./artifacts.mjs";
import { catalog, lifecycle, actionProblem } from "./catalog.mjs";
import { argumentsFor, safeError, main } from "./cli.mjs";
import {
  Engine,
  endpoint,
  matches,
  assertNetwork,
  retryDelay,
  request,
  checkScenario,
} from "./engine.mjs";
import { assertEventPages, checkEventPages, eventTopics, registerEventRanges } from "./events.mjs";
import { action } from "./scenarios.mjs";
import { createRun, openRun, acquireLock, publicReport, writeReport } from "./state.mjs";
const endpoints = {
  rpc: "http://127.0.0.1:8545",
  bundler: "http://127.0.0.1:4337",
  app: "http://127.0.0.1:8080",
};
test("rate limit backoff honors bounded Retry-After without replaying a request", async (t) => {
  assert.equal(retryDelay("2"), 2000);
  assert.equal(retryDelay("999999"), 30000);
  assert.equal(retryDelay("invalid"), 1000);
  assert.equal(retryDelay(null), 1000);
  assert.equal(retryDelay("Thu, 01 Jan 1970 00:00:05 GMT", 1000), 4000);
  const original = globalThis.fetch;
  t.after(() => {
    globalThis.fetch = original;
  });
  let requests = 0;
  globalThis.fetch = async () => {
    requests++;
    return new Response("{}", { status: 429, headers: { "Retry-After": "1" } });
  };
  const start = Date.now();
  assert.equal((await request(endpoints.app, "/verification", { input: "fixture" })).status, 429);
  assert.equal(requests, 1);
  assert.ok(Date.now() - start >= 900);
});
function fixture(t, names = ["transactions"]) {
  const base = fs.mkdtempSync(path.join(os.tmpdir(), "preview-tools-test-"));
  t.after(() => fs.rmSync(base, { recursive: true, force: true }));
  const run = createRun(base, names, endpoints);
  run.state.chainId = "48815";
  run.state.genesis = "0x1234";
  run.save();
  return { base, run };
}
test("proxy verification resumes the saved native job and checks the current binding", async (t) => {
  const { base, run } = fixture(t);
  const proxy = "0x" + "ab".repeat(20);
  const implementation = "0x" + "cd".repeat(20);
  const route = "/api/v1/contracts/" + proxy + "/proxy";
  const id = "a30934c4-7c23-4476-9d72-54e749727ecc";
  let attempts = 0;
  let polls = 0;
  const original = globalThis.fetch;
  t.after(() => {
    globalThis.fetch = original;
  });
  globalThis.fetch = async (url, options) => {
    const path = new URL(url).pathname;
    if (path === route)
      return Response.json({
        data: {
          implementation: { address: implementation },
          binding_id: polls >= 2 ? "published" : undefined,
        },
      });
    assert.equal(options.headers["X-API-Key"], "fixture-token");
    if (options.method === "POST") {
      attempts++;
      assert.equal(path, route + "/verification");
      assert.equal(options.headers["Content-Type"], "application/json");
      assert.deepEqual(JSON.parse(options.body), { expected_implementation: implementation });
      return Response.json({ data: { id, kind: "proxy", status: "queued" } }, { status: 202 });
    }
    assert.equal(path, "/api/v1/verifier/jobs/" + id);
    if (++polls === 1) throw Error("connection interrupted");
    return Response.json({ data: { id, kind: "proxy", status: "succeeded" } });
  };
  const verify = (run) => {
    const engine = new Engine(run, { timeout: 5 }, {});
    engine.apiKeyAdmin = () => ({ prefix: "fixture-prefix", token: "fixture-token" });
    return engine.verify(run.state.scenarios.transactions, [], [[proxy, implementation]]);
  };
  await assert.rejects(verify(run), /connection interrupted/);
  await verify(openRun(base, run.state.id));
  assert.equal(attempts, 1);
  assert.equal(polls, 2);
});
test("blob recheck retains verified downloads when a later blob is rate limited", async (t) => {
  const { run } = fixture(t);
  const s = run.state.scenarios.transactions;
  s.setupComplete = true;
  const bodies = [Buffer.alloc(131072, 1), Buffer.alloc(131072, 2)];
  const blobs = bodies.map((body, i) => ({
    versionedHash: "0x0" + (i + 1),
    commitment: "0xc" + i,
    sha256: digest(body),
  }));
  s.steps.blob = {
    kind: "transaction",
    hash: "0xabc",
    expected: "success",
    blobs,
    receipt: { blockHash: "0xdef" },
  };
  const e = new Engine(run, { timeout: 5 }, {});
  e.reconcile = async (step) => step;
  const keyActions = [];
  e.apiKeyAdmin = (args) => {
    keyActions.push(args);
    return { prefix: "fixture-prefix", token: "fixture-token" };
  };
  const original = globalThis.fetch;
  t.after(() => {
    globalThis.fetch = original;
  });
  const downloads = [0, 0];
  globalThis.fetch = async (url, options) => {
    const parsed = new URL(url);
    const native = parsed.pathname.match(
      /^\/api\/v1\/developer\/blocks\/0xdef\/blobs\/([01])\/content$/,
    );
    if (native) {
      assert.equal(options.headers["X-API-Key"], "fixture-token");
      const i = Number(native[1]);
      downloads[i]++;
      if (i === 1 && downloads[i] === 1) return new Response("{}", { status: 429 });
      return new Response(bodies[i]);
    }
    const data = url.endsWith("/blobs")
      ? {
          state: "complete",
          items: blobs.map((b, index) => ({
            index,
            versioned_hash: b.versionedHash,
            commitment: b.commitment,
            sha256: b.sha256,
            transaction_hash: "0xabc",
          })),
        }
      : url.includes("/transactions/")
        ? {
            kind: "included",
            transaction: { hash: "0xabc", status: "success" },
          }
        : { state: "complete" };
    return Response.json({ data });
  };
  await checkScenario(e, s);
  assert.deepEqual(downloads, [1, 2]);
  assert.equal(keyActions[0][0], "create");
  assert.deepEqual(keyActions[1], ["revoke", "fixture-prefix"]);
  assert.equal(s.status, "api_published");
});
test("CLI rejects unsafe inputs before network operations", () => {
  for (const args of [
    ["run", "blob", "--to", "invalid"],
    ["doctor", "--timeout", "NaN"],
    ["doctor", "--timeout", "0"],
    ["doctor", "--unknown"],
  ])
    assert.throws(() => argumentsFor(args));
  for (const url of [
    "https://mainnet.example",
    "http://user:secret@localhost",
    "http://localhost/path",
    "http://localhost/#key",
  ])
    assert.throws(() => endpoint(url));
  assert.equal(
    endpoint("https://execution.etherview.localhost:8443"),
    "https://execution.etherview.localhost:8443",
  );
});
test("run IDs, permissions and writer locks isolate durable state", (t) => {
  const { base, run } = fixture(t);
  assert.equal(fs.statSync(run.dir).mode & 0o777, 0o700);
  assert.equal(fs.statSync(path.join(run.dir, "state.json")).mode & 0o777, 0o600);
  assert.throws(() => openRun(base, "../escape"));
  const unlock = acquireLock(base, "signer");
  assert.throws(() => acquireLock(base, "signer"));
  unlock();
  acquireLock(base, "signer")();
  assert.equal(openRun(base, run.state.id).state.id, run.state.id);
  fs.chmodSync(path.join(run.dir, "state.json"), 0o644);
  assert.throws(() => openRun(base, run.state.id));
});
test("shareable reports omit raw payloads, keys, registration secrets and credentials", (t) => {
  const { run } = fixture(t);
  const s = run.state.scenarios.transactions;
  s.registration = { secret: "ENS-SECRET" };
  s.token = "API-SECRET";
  run.state.funding.steps.owner = { hash: "0xfund", raw: "FUND-SIGNED-SECRET" };
  s.steps.send = {
    kind: "transaction",
    hash: "0xabc",
    raw: "SIGNED-SECRET",
    operation: { signature: "SIGNATURE-SECRET" },
    status: "submitted",
    expected: "success",
  };
  const json = JSON.stringify(publicReport(run.state));
  for (const secret of [
    "ENS-SECRET",
    "API-SECRET",
    "SIGNED-SECRET",
    "SIGNATURE-SECRET",
    "FUND-SIGNED-SECRET",
  ])
    assert.ok(!json.includes(secret));
  const a = writeReport(run);
  assert.equal(a.manualStatus, "not_run");
  assert.ok(a.scenarios[0].links.some((l) => l.url.endsWith("/tx/0xabc")));
});
test("ambiguous broadcast is journaled before RPC and never automatically resubmitted", async (t) => {
  const { run } = fixture(t);
  const e = new Engine(run, { timeout: 1 }, {});
  const s = run.state.scenarios.transactions;
  let sends = 0;
  e.rpc = {
    sendRawTransaction: async () => {
      sends++;
      assert.equal(
        openRun(path.dirname(path.dirname(run.dir)), run.state.id).state.scenarios.transactions
          .steps.test.hash,
        "0x123",
      );
      throw Error("lost response");
    },
  };
  await assert.rejects(
    e.tx(s, "test", {}, { prepared: async () => ({ raw: "0xdead", hash: "0x123" }) }),
    /lost response/,
  );
  assert.equal(s.steps.test.status, "submitted");
  e.reconcile = async () => null;
  await assert.rejects(
    e.tx(
      s,
      "another-scenario",
      {},
      {
        prepared: () => {
          throw Error("must not sign another payment");
        },
      },
    ),
    /Prior operation outcome is unknown/,
  );
  await assert.rejects(
    e.userop(s, "another-operation", () => {
      throw Error("must not sign another operation");
    }),
    /Prior operation outcome is unknown/,
  );
  assert.equal(s.steps["another-scenario"], undefined);
  assert.equal(s.steps["another-operation"], undefined);
  e.reconcile = async (step) => {
    step.status = "mined";
    step.receipt = { transactionHash: step.hash };
    return step;
  };
  await e.tx(
    s,
    "test",
    {},
    {
      prepared: () => {
        throw Error("must not prepare twice");
      },
    },
  );
  assert.equal(sends, 1);
});
test("prepared but unsent state also fails closed instead of creating a new transaction", async (t) => {
  const { run } = fixture(t);
  const e = new Engine(run, { timeout: 1 }, {});
  const s = run.state.scenarios.transactions;
  s.steps.old = {
    kind: "transaction",
    hash: "0xabc",
    raw: "0xdef",
    status: "prepared",
    expected: "success",
  };
  e.wait = async (read) => {
    assert.equal(await read(), null);
    throw Error("pending");
  };
  e.reconcile = async () => null;
  await assert.rejects(
    e.tx(
      s,
      "old",
      {},
      {
        prepared: () => {
          throw Error("should not sign");
        },
      },
    ),
    /pending/,
  );
});
test("AA rejection requires the exact expected RPC code; transport failures remain uncertain", async (t) => {
  const { run } = fixture(t);
  const e = new Engine(run, { timeout: 1 }, {});
  const s = run.state.scenarios.transactions;
  let sends = 0;
  e.bundler = {
    request: async () => {
      sends++;
      throw Object.assign(Error("bad signature"), { code: -32507 });
    },
  };
  await e.userop(
    s,
    "bad",
    async () => ({ hash: "0x123", operation: { signature: "private" } }),
    "success",
    [-32507],
  );
  assert.equal(s.steps.bad.status, "rejected");
  await e.userop(
    s,
    "bad",
    () => {
      throw Error("must not sign twice");
    },
    "success",
    [-32507],
  );
  assert.equal(sends, 1);
  e.bundler.request = async () => {
    throw Error("socket closed");
  };
  await assert.rejects(
    e.userop(s, "uncertain", async () => ({ hash: "0x234", operation: {} }), "success", [-32507]),
  );
  assert.equal(s.steps.uncertain.status, "submitted");
});
test("receipts must preserve hash, canonical block and expected execution status", async (t) => {
  const { run } = fixture(t);
  const e = new Engine(run, {}, {});
  const step = { kind: "transaction", hash: "0xabc", expected: "reverted" };
  e.rpc = {
    getTransactionReceipt: async () => ({
      transactionHash: "0xabc",
      blockNumber: 1n,
      blockHash: "0x111",
      status: "reverted",
    }),
    getBlock: async () => ({ hash: "0x222" }),
  };
  await assert.rejects(e.reconcile(step), /canonical/);
  e.rpc.getBlock = async () => ({ hash: "0x111" });
  assert.equal((await e.reconcile(step)).status, "mined");
  step.expected = "success";
  await assert.rejects(e.reconcile(step), /outcome/);
});
test("typed API checks retain integers as strings and compare hashes case insensitively", () => {
  assert.equal(
    matches(
      {
        data: {
          id: "1606938044258990275541962092341162602522202993782792835301418",
          address: "0xaBc",
        },
      },
      {
        "data.id": "1606938044258990275541962092341162602522202993782792835301418",
        "data.address": "0xabc",
      },
    ),
    true,
  );
  assert.equal(matches({ data: { id: 1 } }, { "data.id": "1" }), false);
  assert.equal(matches({}, { "data.state": "complete" }), false);
  assert.ok(!safeError({ shortMessage: "secret", message: "private" }).includes("private"));
  assert.ok(
    !safeError(new SyntaxError("Unexpected secret-state-content")).includes("secret-state-content"),
  );
});
test("catalog lifecycle actions exist and every proxy family is independently selectable", () => {
  for (const [name, actions] of Object.entries(lifecycle))
    for (const a of actions) assert.ok(catalog[name].actions.includes(a), name + " " + a);
  for (const kind of [
    "erc1967",
    "transparent",
    "uups",
    "beacon",
    "erc1167",
    "immutable",
    "cwia",
    "safe",
    "diamond",
  ])
    assert.ok(catalog["proxy." + kind]);
});
test("locked fixtures compile, preserving official Safe bytes and exact verification inputs", () => {
  const a = compile();
  assert.ok(a.Safe.bytecode.startsWith("0x"));
  assert.equal(a.Safe.upstream, "@safe-global/safe-contracts@1.4.1");
  for (const name of [
    "ToolCalls",
    "ToolEvents",
    "ToolEventsV2",
    "ToolRawEvents",
    "ToolERC20",
    "ToolERC721",
    "ToolERC1155",
    "ToolDiamond",
    "MyAccount",
    "ImplementationV2",
    "TransparentUpgradeableProxy",
    "BeaconProxy",
  ]) {
    assert.ok(a[name].bytecode.length > 2, name);
    assert.equal(a[name].input.settings.evmVersion, "cancun");
    assert.equal(a[name].compiler, "0.8.30+commit.73712a01");
    assert.ok(a[name].input.sources[a[name].file]);
  }
});

test("event pages reject overlap, wrong emitters and ascending boundaries", () => {
  const address = "0x" + "ab".repeat(20);
  const row = (n) => ({
    block_hash: "0x1234",
    block_number: "9007199254740993",
    transaction_index: "1",
    log: { address, log_index: String(n) },
  });
  const first = {
    data: Array.from({ length: 25 }, (_, i) => row(32 - i)),
    meta: { next_cursor: "cursor" },
  };
  const second = { data: [row(7), row(6)], meta: {} };
  assertEventPages(first, second, address);
  assert.throws(() => assertEventPages(first, { data: [row(8)] }, address), /duplicate/);
  assert.throws(() => assertEventPages(first, { data: [row(33)] }, address), /descending/);
  assert.throws(() => assertEventPages(first, second, "0x" + "cd".repeat(20)));
});

test("event report links preserve complete signatures and positioned topics", (t) => {
  const { run } = fixture(t);
  const s = run.state.scenarios.transactions;
  s.name = "events";
  s.entities = {
    verified: "0x" + "ab".repeat(20),
    unverified: "0x" + "cd".repeat(20),
    proxy: "0x" + "ef".repeat(20),
  };
  s.steps = {
    verified: { receipt: { blockNumber: "9007199254740992" } },
    "verified-events": { receipt: { blockNumber: "9007199254740993" } },
    "action-1-upgrade-events": { receipt: { blockNumber: "9007199254740995" } },
  };
  s.checks = [{ label: "overloaded names" }];
  const engine = new Engine(run, {}, {});
  registerEventRanges(engine, s);
  registerEventRanges(engine, s);
  assert.equal(s.checks.length, 11, "range checks must not duplicate on repeated checks");
  const query = new URL(
    s.checks.find((c) => c.label === "single-block topic3").route,
    endpoints.app,
  );
  assert.equal(query.searchParams.get("from_block"), "9007199254740993");
  assert.equal(query.searchParams.get("to_block"), "9007199254740993");
  assert.equal(query.searchParams.has("topic3"), true);
  const report = publicReport(run.state).scenarios[0];
  const ranged = new URL(report.links.find((l) => l.label === "post-upgrade events").url);
  assert.equal(ranged.searchParams.get("from_block"), "9007199254740995");
  assert.equal(ranged.searchParams.get("to_block"), "9007199254740995");
  for (let i = 0; i < 4; i++) {
    const url = new URL(report.links.find((l) => l.label === "topic" + i).url);
    assert.equal(url.searchParams.has(`topic${i}`), true);
    assert.equal(url.searchParams.get(`topic${i}`), eventTopics[i]);
    assert.equal(url.searchParams.get("log_mode"), "topic");
    assert.equal(url.searchParams.has("event_signature"), false);
  }
  const anonymous = new URL(report.links.find((l) => l.label === "Hidden(bytes)").url);
  assert.equal(anonymous.searchParams.get("event_signature"), "Hidden(bytes)");
  assert.equal(anonymous.searchParams.get("tab"), "logs");
  assert.equal(report.manualStatus, undefined);
  assert.deepEqual(lifecycle.events, ["emit", "upgrade"]);
});

test("public transaction checks use the included envelope and failed API status", async (t) => {
  const { run } = fixture(t);
  const s = run.state.scenarios.transactions;
  s.setupComplete = true;
  s.steps.revert = {
    kind: "transaction",
    hash: "0xabc",
    expected: "reverted",
    status: "mined",
    receipt: { transactionHash: "0xabc", blockHash: "0x111", status: "reverted" },
  };
  const { checkScenario } = await import("./engine.mjs");
  const e = new Engine(run, {}, {});
  e.reconcile = async (step) => step;
  e.wait = async (read, predicate) => {
    const result = await read();
    assert.equal(predicate(result), true);
    return result;
  };
  t.mock.method(
    globalThis,
    "fetch",
    async () =>
      new Response(
        JSON.stringify({
          data: { kind: "included", transaction: { hash: "0xabc", status: "failed" } },
        }),
        { status: 200 },
      ),
  );
  await checkScenario(e, s);
  assert.equal(s.status, "api_published");
  assert.equal(s.checks[0].status, "passed");
});
test("read-only checks cannot complete an unstarted scenario or an unfinished action", async (t) => {
  const { run } = fixture(t);
  const s = run.state.scenarios.transactions;
  const e = new Engine(run, {}, {});
  await assert.rejects(checkScenario(e, s), /unfinished steps/);
  assert.notEqual(s.status, "api_published");
  s.setupComplete = true;
  s.actions.push({ name: "activity", status: "started" });
  await assert.rejects(checkScenario(e, s), /unfinished steps/);
  assert.equal(s.actions[0].status, "started");
  assert.notEqual(s.status, "api_published");
});
test("interrupted token scenarios reconcile submitted transactions before asking to resume", async (t) => {
  const { run } = fixture(t, ["wallet", "tokens"]);
  const e = new Engine(run, {}, {});
  const reconciled = [];
  e.reconcile = async (step) => {
    reconciled.push(step.hash);
    return step;
  };
  t.mock.method(globalThis, "fetch", () => assert.fail("polled an unfinished scenario"));
  for (const s of Object.values(run.state.scenarios)) {
    s.steps.transfer = { hash: "0x" + (s.name === "wallet" ? "11" : "22").repeat(32) };
    if (s.name === "wallet") {
      e.check(s, "holders", "/api/v1/tokens/old/holders");
      e.check(s, "NFT", "/api/v1/nfts/pending/1", { "data.owner": "0xabc" });
    } else {
      s.setupComplete = true;
      s.actions.push({ name: "transfer", status: "started" });
      e.check(s, "ERC20 owner balance", "/api/v1/addresses/owner/erc20-balances");
    }
    await assert.rejects(checkScenario(e, s), /unfinished steps; use resume/);
    assert.ok(!s.checks.some((c) => c.label === "holders"));
    assert.notEqual(s.status, "api_published");
  }
  assert.deepEqual(
    reconciled,
    Object.values(run.state.scenarios).map((s) => s.steps.transfer.hash),
  );
});
test("publication timeout is bounded and preserves the saved operation", async (t) => {
  const { run } = fixture(t);
  const e = new Engine(run, { timeout: 0.01 }, {});
  run.state.scenarios.transactions.steps.pending = { hash: "0xabc", status: "submitted" };
  run.save();
  await assert.rejects(
    e.wait(async () => null, Boolean, "publication"),
    /Timed out: publication/,
  );
  assert.equal(
    openRun(path.dirname(path.dirname(run.dir)), run.state.id).state.scenarios.transactions.steps
      .pending.hash,
    "0xabc",
  );
});
test("AA receipt must agree with the execution chain and canonical block", async (t) => {
  const { run } = fixture(t);
  const e = new Engine(run, {}, {});
  const step = { kind: "userop", hash: "0xabc", expected: "success" };
  e.bundler = {
    request: async () => ({
      userOpHash: "0xabc",
      success: true,
      receipt: { transactionHash: "0xdef", blockHash: "0x111" },
    }),
  };
  e.rpc = {
    getTransactionReceipt: async () => ({
      transactionHash: "0xdef",
      blockHash: "0x222",
      blockNumber: 1n,
      status: "success",
    }),
  };
  await assert.rejects(e.reconcile(step), /block mismatch/);
  e.rpc.getTransactionReceipt = async () => ({
    transactionHash: "0xdef",
    blockHash: "0x111",
    blockNumber: 1n,
    status: "success",
  });
  e.rpc.getBlock = async () => ({ hash: "0x222" });
  await assert.rejects(e.reconcile(step), /canonical/);
});
test("resuming deployment retains verification job identity and exports constructor input", async (t) => {
  const { run } = fixture(t);
  const e = new Engine(
    run,
    {},
    {
      Test: {
        identity: "build-1",
        name: "Test",
        abi: [],
        bytecode: "0x6000",
        input: { language: "Solidity", sources: {}, settings: {} },
        compiler: "0.8.30+commit.73712a01",
      },
    },
  );
  const s = run.state.scenarios.transactions;
  e.tx = async () => ({ contractAddress: "0x1111111111111111111111111111111111111111" });
  await e.deploy(s, "test", "Test");
  s.deployments.test.job = "existing-verification";
  await e.deploy(s, "test", "Test");
  assert.equal(s.deployments.test.job, "existing-verification");
  assert.equal(s.deployments.test.constructorArguments, "0x");
  assert.ok(fs.existsSync(path.join(run.dir, "verification", "transactions-test-input.json")));
});
test("CWIA submits its own compilation even when derived exact source already exists", async (t) => {
  const { run } = fixture(t);
  const s = run.state.scenarios.transactions;
  s.name = "proxy.cwia";
  const address = "0x1111111111111111111111111111111111111111";
  s.deployments = { implementation: { address, artifact: "MyAccount" } };
  const e = new Engine(
    run,
    {},
    {
      MyAccount: {
        name: "MyAccount",
        identity: "fixture",
        compiler: "0.8.30+commit.73712a01",
        input: {},
      },
    },
  );
  let submissions = 0,
    revocations = 0;
  e.apiKeyAdmin = (args) => {
    if (args.includes("revoke")) {
      revocations++;
      return {};
    }
    return { prefix: "test-prefix", token: "private-test-token" };
  };
  t.mock.method(globalThis, "fetch", async (_url, options) => {
    if (options.method === "POST") {
      submissions++;
      return Response.json({ data: { id: "native-job" } }, { status: 202 });
    }
    if (_url.includes("/verifier/jobs/")) return Response.json({ data: { status: "succeeded" } });
    return Response.json({
      data: { kind: "verification_success", resolution: "exact_address", target: { address } },
    });
  });
  await e.verify(s, ["implementation"]);
  assert.equal(submissions, 1);
  assert.equal(s.deployments.implementation.job, "native-job");
  assert.equal(revocations, 1);
  await e.verify(s, ["implementation"]);
  assert.equal(submissions, 1);
  assert.equal(revocations, 2);
});

test("invalid saved-run actions fail before funding or network access", async (t) => {
  const { run, base } = fixture(t);
  let calls = 0;
  t.mock.method(globalThis, "fetch", async () => {
    calls++;
    throw Error("unexpected network access");
  });
  t.mock.method(console, "log", () => {});
  await assert.rejects(
    main(["act", "invalid-action", "--run", run.state.id, "--dir", base]),
    /Unsupported action/,
  );
  assert.equal(calls, 0);
  assert.deepEqual(openRun(base, run.state.id).state.funding.steps, {});
});

test("read-only reconciliation cannot turn an accepted negative AA test into a pass", async (t) => {
  const { run } = fixture(t);
  const e = new Engine(run, {}, {});
  e.bundler = { request: async () => ({ userOpHash: "0xabc", success: true }) };
  await assert.rejects(
    e.reconcile({
      kind: "userop",
      hash: "0xabc",
      expected: "success",
      expectedRejection: [-32507],
      status: "submitted",
    }),
    /Expected admission rejection/,
  );
});

test("network identity and action dependencies reject unsafe continuation", () => {
  assert.throws(
    () => assertNetwork({ chainId: "1", genesis: "0xabc" }, "0xabc"),
    /another Preview network/,
  );
  assert.throws(
    () => assertNetwork({ chainId: "48815", genesis: "0xabc" }, "0xdef"),
    /another Preview network/,
  );
  assert.doesNotThrow(() => assertNetwork({ chainId: "48815", genesis: "0xabc" }, "0xabc"));
  const ens = { name: "ens", actions: [] };
  assert.match(actionProblem(ens, "reclaim"), /transfer/);
  ens.actions.push({ name: "transfer", status: "started" });
  assert.match(actionProblem(ens, "reclaim"), /transfer/);
  ens.actions[0].status = "complete";
  assert.equal(actionProblem(ens, "reclaim"), undefined);
  const diamond = { name: "proxy.diamond", actions: [] };
  assert.match(actionProblem(diamond, "remove"), /add/);
  diamond.actions.push({ name: "add", status: "complete" });
  assert.equal(actionProblem(diamond, "remove"), undefined);
});

test("tokens and wallet check exact owner balances and supply without a holder release", async (t) => {
  const { run } = fixture(t, ["tokens", "wallet"]);
  const owner = "0x" + "ab".repeat(20);
  run.state.owner = owner;
  const e = new Engine(run, { timeout: 1 }, {});
  const supply = "1000000000000000000000000000000";
  const balances = [];
  t.mock.method(globalThis, "fetch", async (url, options) => {
    assert.equal(options.method, "GET");
    if (url === `${endpoints.app}/api/v1/addresses/${owner}/erc20-balances?limit=100`)
      return Response.json({ data: balances });
    const address = new URL(url).pathname.split("/").at(-1);
    assert.equal(url, `${endpoints.app}/api/v1/tokens/${address}`);
    assert.ok(balances.some((b) => b.token_address === address));
    return Response.json({
      data: { address, standard: "erc20", decimals: 18, total_supply: supply },
    });
  });
  for (const s of Object.values(run.state.scenarios)) {
    const erc20 = "0x" + (s.name === "tokens" ? "cd" : "ef").repeat(20);
    const balance = s.name === "tokens" ? supply : "999999999000000000000000000000";
    s.entities = { erc20, erc20OwnerBalance: balance, erc20TotalSupply: supply };
    const row = { owner, token_address: erc20, balance, confidence: "rpc_exact" };
    balances.push(row);
    e.check(s, "holders", `/api/v1/tokens/${erc20}/holders`);
    if (s.name === "wallet")
      e.check(s, "ERC20", `/api/v1/tokens/${erc20}`, { "data.standard": "erc20" });
    s.setupComplete = true;
    await checkScenario(e, s);
    assert.equal(s.status, "api_published");
    assert.equal(s.checks.length, 2);
    const token = s.checks.find((c) => c.label === "ERC20");
    assert.equal(token.expected["data.total_supply"], supply);
    assert.equal(
      matches(
        { data: { address: owner, standard: "erc20", decimals: 18, total_supply: supply } },
        token.expected,
      ),
      false,
    );
    const { expected } = s.checks.find((c) => c.label === "ERC20 owner balance");
    for (const change of [
      { balance: String(BigInt(balance) - 1n) },
      { token_address: owner },
      { owner: erc20 },
      { confidence: "unverified" },
    ])
      assert.equal(matches({ data: [{ ...row, ...change }] }, expected), false);
    assert.ok(matches({ data: [{ ...row, owner: owner.toUpperCase() }] }, expected));
    const report = publicReport(run.state).scenarios.find((item) => item.name === s.name);
    assert.ok(
      report.links.some((link) => link.url === `${endpoints.app}/address/${owner}?tab=assets`),
    );
  }
});
test("ERC-20 balance checks follow empty pages, restart stale cursors and reject cycles", async (t) => {
  const { run } = fixture(t, ["tokens"]);
  const s = run.state.scenarios.tokens;
  const owner = "0x" + "ab".repeat(20);
  const erc20 = "0x" + "cd".repeat(20);
  run.state.owner = owner;
  s.entities = { erc20, erc20OwnerBalance: "7", erc20TotalSupply: "10" };
  s.setupComplete = true;
  const e = new Engine(run, {}, {});
  e.wait = async (read, predicate) => {
    for (let n = 0; n < 5; n++) if (predicate(await read())) return;
    assert.fail("balance pagination did not recover");
  };
  const cursors = [];
  let cycle = false;
  t.mock.method(globalThis, "fetch", async (url) => {
    if (url === `${endpoints.app}/api/v1/tokens/${erc20}`)
      return Response.json({
        data: { address: erc20, standard: "erc20", decimals: 18, total_supply: "10" },
      });
    const { pathname, searchParams } = new URL(url);
    assert.equal(pathname, `/api/v1/addresses/${owner}/erc20-balances`);
    assert.equal(searchParams.get("limit"), "100");
    const cursor = searchParams.get("cursor");
    cursors.push(cursor);
    if (cursor === "old")
      return Response.json({ error: { code: "invalid_cursor" } }, { status: 400 });
    if (cycle || !cursor)
      return Response.json({
        data: [],
        meta: { next_cursor: cursors.length === 1 ? "old" : "a+b" },
      });
    return Response.json({
      data: [{ owner, token_address: erc20, balance: "7", confidence: "rpc_exact" }],
    });
  });
  await checkScenario(e, s);
  assert.deepEqual(cursors, [null, "old", null, "a+b"]);
  cycle = true;
  await assert.rejects(checkScenario(e, s), /Repeated ERC-20 balance cursor/);
});
test("a failed NFT transfer leaves the confirmed ERC-20 amounts on disk", async (t) => {
  const { base, run } = fixture(t, ["tokens"]);
  const s = run.state.scenarios.tokens;
  s.entities = { erc20: "0x" + "ab".repeat(20), erc20OwnerBalance: "1000000000000000008" };
  run.save();
  const e = new Engine(run, {}, { ToolERC20: { abi: [] } });
  e.account = { address: "0x" + "cd".repeat(20) };
  const blockHash = "0x" + "12".repeat(32);
  e.call = async (_, step) => {
    if (step === "transfer-20") return { blockHash };
    assert.equal(step, "transfer-721");
    throw Error("NFT transfer rejected");
  };
  e.rpc = {
    readContract(token) {
      assert.equal(token.blockHash, blockHash);
      assert.equal(token.requireCanonical, true);
      return token.functionName === "balanceOf" ? 7n : 10n ** 30n;
    },
  };
  await assert.rejects(action(e, s, "transfer", "transfer"), /NFT transfer rejected/);
  const saved = openRun(base, run.state.id).state.scenarios.tokens.entities;
  assert.equal(saved.erc20OwnerBalance, "7");
  assert.equal(saved.erc20TotalSupply, "1000000000000000000000000000000");
});
test("a burn pins balance and supply to the ERC-20 receipt despite later NFT blocks", async (t) => {
  const { run } = fixture(t, ["tokens"]);
  const s = run.state.scenarios.tokens;
  s.entities.erc20 = "0x" + "ab".repeat(20);
  const e = new Engine(run, {}, { ToolERC20: { abi: [] } });
  e.account = { address: "0x" + "cd".repeat(20) };
  const hash = "0x" + "12".repeat(32);
  e.call = async (_, step) => ({ blockHash: step === "burn-20" ? hash : "0x" + "34".repeat(32) });
  e.rpc = {
    readContract({ address, blockHash, requireCanonical, functionName, args }) {
      assert.equal(address, s.entities.erc20);
      assert.equal(blockHash, hash);
      assert.equal(requireCanonical, true);
      if (functionName === "totalSupply") return 10n ** 30n - 10n;
      assert.equal(functionName, "balanceOf");
      assert.deepEqual(args, [e.account.address]);
      return 9007199254740993n;
    },
  };
  await action(e, s, "burn", "burn");
  assert.equal(s.entities.erc20TotalSupply, "999999999999999999999999999990");
  assert.equal(s.entities.erc20OwnerBalance, "9007199254740993");
});
test("custom state directories share the developer-account writer lock", (t) => {
  const first = fixture(t),
    second = fixture(t);
  first.run.state.genesis = second.run.state.genesis = "lock-test-" + first.run.state.id;
  const a = new Engine(first.run, { dir: first.base }, {});
  const b = new Engine(second.run, { dir: second.base }, {});
  const unlock = a.lockSender("0xabc");
  try {
    assert.throws(() => b.lockSender("0xabc"), /Another writer/);
  } finally {
    unlock();
  }
  b.lockSender("0xabc")();
});
test("ambiguous shared funding retains its writer lock across independent runs", async (t) => {
  const first = fixture(t),
    second = fixture(t);
  first.run.state.genesis = second.run.state.genesis = "uncertain-funding-" + first.run.state.id;
  const a = new Engine(first.run, {}, {}),
    b = new Engine(second.run, {}, {});
  a.account = { address: "0x0000000000000000000000000000000000000001" };
  a.wallet = () => ({
    prepareTransactionRequest: async (input) => input,
    signTransaction: async () => "0xdead",
  });
  a.rpc = {
    sendRawTransaction: async () => {
      throw Error("lost funding response");
    },
  };
  const lock = a.lockSender.bind(a);
  let release,
    address,
    released = false;
  a.lockSender = (sender) => {
    address = sender;
    release = lock(sender);
    return () => {
      released = true;
      release();
    };
  };
  t.after(() => {
    if (release && !released) release();
  });
  await assert.rejects(a.fund(), /lost funding response/);
  assert.equal(first.run.state.funding.steps.owner.status, "submitted");
  assert.equal(released, false);
  assert.throws(() => b.lockSender(address), /Another writer/);
});

test("temporary API key creation and revocation use the selected isolated Compose project", (t) => {
  const { run } = fixture(t);
  const docker = path.join(run.dir, "docker arguments");
  fs.writeFileSync(
    docker,
    "#!/usr/bin/env node\nconsole.log(JSON.stringify({args:process.argv.slice(2)}));\n",
    { mode: 0o700 },
  );
  const previous = process.env.DOCKER;
  process.env.DOCKER = docker;
  t.after(() => {
    if (previous === undefined) delete process.env.DOCKER;
    else process.env.DOCKER = previous;
  });
  const engine = new Engine(
    run,
    { project: "isolated-preview", "compose-files": "compose.yaml,/tmp/isolated override.yaml" },
    {},
  );
  for (const operation of [
    ["create", "--name", "fixture"],
    ["revoke", "fixture-prefix"],
  ]) {
    const result = engine.apiKeyAdmin(operation);
    assert.deepEqual(result.args, [
      "compose",
      "-f",
      "compose.yaml",
      "-f",
      "/tmp/isolated override.yaml",
      "-p",
      "isolated-preview",
      "exec",
      "-T",
      "api",
      "/etherview",
      "admin",
      "api-key",
      ...operation,
      "--config=/etc/etherview/config.yaml",
    ]);
  }
});

test("new Preview transactions reserve integer fee headroom without replacing saved or explicit fees", async (t) => {
  const { keccak256 } = await import("viem");
  for (const field of ["maxFeePerGas", "gasPrice"]) {
    for (const explicit of [false, true]) {
      const { run } = fixture(t);
      const engine = new Engine(run, {}, {});
      const scenario = run.state.scenarios.transactions;
      const input = explicit ? { [field]: 1n } : {};
      let signed = 0,
        sent = 0;
      engine.account = { address: "0x1111111111111111111111111111111111111111" };
      engine.wallet = () => ({
        prepareTransactionRequest: async () => ({ [field]: 1n }),
        signTransaction: async (prepared) => {
          signed++;
          assert.equal(prepared[field], explicit ? 1n : 3n);
          return "0xdead";
        },
      });
      engine.rpc = {
        async sendRawTransaction({ serializedTransaction }) {
          sent++;
          return keccak256(serializedTransaction);
        },
      };
      engine.reconcile = async (step) => {
        step.status = "mined";
        step.receipt = { blockNumber: "1" };
        return true;
      };
      await engine.tx(scenario, "fee", input);
      const hash = scenario.steps.fee.hash;
      await engine.tx(scenario, "fee", input);
      assert.equal(scenario.steps.fee.hash, hash);
      assert.equal(signed, 1);
      assert.equal(sent, 1);
    }
  }
});

test("event pagination restarts a stale cursor without accepting other bad requests", async (t) => {
  const { run } = fixture(t);
  const s = run.state.scenarios.transactions;
  s.name = "events";
  const address = "0x" + "ab".repeat(20);
  s.entities = { verified: address };
  const e = new Engine(run, {}, {});
  e.wait = async (read, predicate) => {
    for (let n = 0; n < 3; n++) if (predicate(await read())) return;
    throw Error("pagination did not recover");
  };
  const row = (n) => ({
    block_hash: "0x1234",
    block_number: "10",
    transaction_index: "1",
    log: { address, log_index: String(n) },
  });
  const routes = [];
  await checkEventPages(e, s, async (_, route) => {
    routes.push(route);
    if (routes.length === 2) return { status: 400, body: { error: { code: "invalid_cursor" } } };
    if (!route.includes("cursor="))
      return {
        status: 200,
        body: {
          data: Array.from({ length: 25 }, (_, i) => row(32 - i)),
          meta: { next_cursor: routes.length === 1 ? "old" : "fresh" },
        },
      };
    return { status: 200, body: { data: [row(7)], meta: {} } };
  });
  assert.equal(routes.length, 4);
  assert.equal(routes[0], routes[2]);
  assert.match(routes[3], /cursor=fresh/);
  assert.equal(s.checks.find((c) => c.label === "raw keyset pagination").status, "passed");
  let calls = 0;
  await assert.rejects(
    checkEventPages(e, s, async () => {
      calls++;
      if (calls === 1) return { status: 200, body: { data: [], meta: { next_cursor: "cursor" } } };
      return { status: 400, body: { error: { code: "invalid_query" } } };
    }),
  );
  assert.equal(calls, 2);
});
