import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { createServer } from "node:https";
import { createRequire } from "node:module";
import { createInterface } from "node:readline";
import { setTimeout as delay } from "node:timers/promises";

import { charts } from "./charts.mjs";
import { media } from "./media.mjs";
import { interact } from "./wallet.mjs";

const require = createRequire(new URL("../../../preview/contracts/package.json", import.meta.url));
const solc = require("solc");
const { encodeFunctionData, getContractAddress, getAddress, keccak256 } = require("viem");
const version = "0.8.30";
const build = "0.8.30+commit.73712a01";
assert.ok(solc.version().startsWith(build));
const js = readFileSync(require.resolve("solc/soljson.js"));
const artifact = "soljson-v" + build + ".js";
const source = readFileSync(new URL("Activity.sol", import.meta.url), "utf8");
const input = {
  language: "Solidity",
  sources: { "Activity.sol": { content: source } },
  settings: {
    outputSelection: { "*": { "*": ["abi", "metadata", "evm.bytecode", "evm.deployedBytecode"] } },
  },
};
const output = JSON.parse(solc.compile(JSON.stringify(input)));
const contracts = output.contracts["Activity.sol"];
const creation = (name) => "0x" + contracts[name].evm.bytecode.object;
const runtime = (name) => "0x" + contracts[name].evm.deployedBytecode.object;
const remote = new Map();
let uploads = 0,
  keyless = 0,
  lookups = 0,
  polls = 0;
const tls = createServer(
  { cert: readFileSync(process.argv[2]), key: readFileSync(process.argv[3]) },
  async (req, res) => {
    const url = new URL(req.url, "https://fixture");
    const path = url.pathname;
    const json = (body, status = 200) => {
      res.writeHead(status, { "Content-Type": "application/json" });
      res.end(JSON.stringify(body));
    };
    if (path === "/list.json")
      return json({
        builds: [
          {
            path: artifact,
            version,
            longVersion: build,
            sha256: createHash("sha256").update(js).digest("hex"),
          },
        ],
        releases: {},
      });
    if (decodeURIComponent(path) === "/" + artifact) return res.end(js);
    const id = path.split("/").at(-1);
    if (path.startsWith("/v2/contract/1/") && remote.has(id)) {
      lookups++;
      const name = remote.get(id);
      return json({
        match: "exact_match",
        creationMatch: "exact_match",
        runtimeMatch: "exact_match",
        chainId: "1",
        address: id,
        creationBytecode: { onchainBytecode: creation(name) },
        runtimeBytecode: { onchainBytecode: runtime(name) },
        compilation: {
          language: "Solidity",
          compiler: "solc",
          compilerVersion: build,
          fullyQualifiedName: "Activity.sol:" + name,
        },
        stdJsonInput: input,
        stdJsonOutput: { contracts: {} },
        sources: {},
        abi: [],
        metadata: {},
      });
    }
    if (req.method === "POST" && path.startsWith("/v2/verify/")) {
      let body = "";
      for await (const chunk of req) {
        body += chunk;
        assert.ok(body.length < 1 << 20);
      }
      const data = JSON.parse(body);
      if (path.startsWith("/v2/verify/metadata/1/")) {
        assert.equal(data.sources["Activity.sol"], source);
        uploads++;
      } else {
        assert.ok(path.startsWith("/v2/verify/etherscan/1/"));
        assert.deepEqual(data, {});
        keyless++;
      }
      const ticket = "00000000-0000-4000-8000-00000000000" + (keyless ? 2 : 1);
      remote.set(ticket, id);
      if (!keyless) return res.destroy();
      return json({ verificationId: ticket }, 202);
    }
    if (path.startsWith("/v2/verify/") && remote.has(id)) {
      polls++;
      return json({
        verificationId: id,
        isJobCompleted: true,
        contract: {
          chainId: "1",
          address: remote.get(id),
          match: "exact_match",
          creationMatch: "exact_match",
          runtimeMatch: "exact_match",
        },
      });
    }
    json({}, 404);
  },
);
await new Promise((resolve) => tls.listen(0, "0.0.0.0", resolve));
console.log(tls.address().port);
const inputLines = createInterface({ input: process.stdin })[Symbol.asyncIterator]();
const { value: config } = await inputLines.next();
const { api, node, key, origin } = JSON.parse(config);
async function rpc(method, ...params) {
  const response = await fetch(node, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ jsonrpc: "2.0", method, id: 1, params }),
  });
  const data = await response.json();
  assert.equal(data.error, undefined);
  return data.result;
}
async function request(path, body, status = body ? 202 : 200) {
  const response = await fetch(api + "/api/v1/" + path, {
    method: body ? "POST" : "GET",
    headers: { "Content-Type": "application/json", "X-API-Key": key },
    body: JSON.stringify(body),
    signal: AbortSignal.timeout(10000),
  });
  const value = await response.json();
  assert.equal(response.status, status, path + " " + JSON.stringify(value.error));
  return value;
}
async function until(label, check) {
  const end = Date.now() + 90000;
  do {
    const result = await check();
    if (result) return result;
    await delay(300);
  } while (Date.now() < end);
  throw Error("timed out: " + label);
}
const operations = new Map();
const evidence = { suite: process.argv[4], transactions: [], jobs: [], tokens: [], origins: [] };
async function job(path, body, expectedError) {
  const {
    data: { id },
  } = await request(path, body);
  return until(path, async () => {
    const { data } = await request("verifier/jobs/" + id);
    if (["queued", "running"].includes(data.status)) return;
    assert.equal(data.id, id);
    if (!operations.has(id)) operations.set(id, operations.size + 1);
    evidence.jobs.push({
      operation: operations.get(id),
      path,
      target: body.address,
      creation: body.creation_transaction_hash,
      kind: data.kind,
      status: data.status,
      error: data.error_code,
      result: data.outcome?.kind,
      contract: data.outcome?.contract_name,
      match: data.outcome?.runtime_match?.match_type,
      batch: data.outcome?.results?.map((item) => item.kind),
    });
    if (expectedError) {
      assert.equal(data.status, "failed");
      assert.equal(data.error_code, expectedError);
      return id;
    }
    assert.equal(data.status, "succeeded", path + " " + data.error_code);
    return data.outcome;
  });
}
const [from] = await rpc("eth_accounts");
async function mine(txs) {
  const hashes = [];
  for (const tx of txs)
    hashes.push(await rpc("eth_sendTransaction", { from, gas: "0x600000", ...tx }));
  await rpc("evm_mine");
  const receipts = await Promise.all(hashes.map((hash) => rpc("eth_getTransactionReceipt", hash)));
  for (const receipt of receipts) {
    assert.equal(receipt.status, "0x1");
    evidence.transactions.push([
      receipt.transactionHash,
      receipt.transactionIndex,
      receipt.from,
      receipt.to,
      receipt.contractAddress,
      receipt.status,
    ]);
  }
  await until("canonical " + receipts[0].blockHash, async () => {
    const { data } = await request("blocks?limit=1");
    return data[0]?.hash === receipts[0].blockHash;
  });
  return receipts;
}
const address = (r) => getAddress(r.contractAddress);
const tokenPath = (r) => "transactions/" + r.transactionHash + "/token-transfers";
const contract = (a) => "contracts/" + a + "/verification";
const developer = (a) => "developer/contracts/" + a;
const account = "addresses/" + getAddress(from);
const bound = (name, hash) => ({
  input_kind: "standard_json",
  language: "solidity",
  compiler_version: build,
  contract_name_hint: name,
  input,
  creation_transaction_hash: hash,
});
async function published(a, name) {
  return until("publication " + name, async () => {
    const res = await fetch(api + "/api/v1/" + contract(a));
    if (res.status === 404 || res.status === 503) return;
    assert.equal(res.status, 200);
    const { data } = await res.json();
    assert.equal(data.contract_name, name);
    assert.equal(data.target.code_hash, keccak256(runtime(name)));
    return data;
  });
}
async function activity(coin, batch) {
  for (const [receipt, kinds] of [
    [coin, ["mint", "approval", "burn"]],
    [batch, ["mint", "mint", "mint", "approval_for_all"]],
  ]) {
    const items = await until("token publication", async () => {
      const { data } = await request(tokenPath(receipt));
      if (data.state === "complete") return data.items;
    });
    assert.deepEqual(
      items.map((e) => e.kind),
      kinds,
    );
    const { data } = await request("tokens/" + address(receipt) + "/transfers");
    const position = (e) => [
      e.transaction_hash,
      e.log_index,
      e.sub_index,
      e.kind,
      e.amount,
      e.token_id,
      e.operator,
    ];
    assert.deepEqual(data.map(position).sort(), items.map(position).sort());
    evidence.tokens.push(items.map(position));
    const { data: rows } = await request(
      account + (receipt === coin ? "/erc20-transfers" : "/nft-transfers"),
    );
    const moves = items.filter((e) => ["mint", "burn"].includes(e.kind));
    assert.deepEqual(
      rows
        .map(position)
        .map((a) => a.slice(0, 6))
        .sort(),
      moves
        .map(position)
        .map((a) => a.slice(0, 6))
        .sort(),
    );
    if (receipt === batch) {
      assert.deepEqual(
        rows.map((r) => r.sub_index),
        ["2", "1", "0"],
      );
      assert.deepEqual(
        moves.map((e) => [e.token_id, e.amount, e.operator]),
        [
          ["11", "17", getAddress(from)],
          ["12", "15", getAddress(from)],
          ["13", "8", getAddress(from)],
        ],
      );
    }
  }
  const inventory = await request(account + "/nfts");
  assert.deepEqual(inventory.data.map((e) => [e.token_id, e.balance]).sort(), [
    ["11", "17"],
    ["12", "15"],
  ]);
  assert.deepEqual(inventory.unverified, [{ token_address: address(batch), token_id: "13" }]);
  console.log("coin and batch projections agree, exact inventory excludes unavailable id 13");
}
async function verify(factory, coin, batch) {
  const root = "verifier/solidity/";
  const common = { compiler_version: build, contract_name_hint: "Factory" };
  const bytecodes = { runtime_bytecode: runtime("Factory") };
  const standalone = await job(root + "standard-json", { ...common, input, bytecodes });
  assert.equal(standalone.kind, "verification_success");
  assert.equal(standalone.contract_name, "Factory");
  const parent = address(factory);
  await request(contract(parent), undefined, 404);
  await request(contract(parent), bound("Factory", coin.transactionHash), 503);
  for (const [format, fields] of [
    ["standard-json", { input }],
    ["multipart", { sources: { "Activity.sol": source } }],
  ]) {
    const outcome = await job(root + "batch/" + format, {
      ...common,
      ...fields,
      contracts: [bytecodes, { runtime_bytecode: "0x60016000" }],
    });
    assert.deepEqual(
      outcome.results.map((item) => item.kind),
      ["verification_success", "verification_failure"],
    );
  }
  console.log("standalone, refused binding and two ordered mixed batches");
  const child = (n) => getContractAddress({ from: parent, nonce: BigInt(n) });
  const first = child(1);
  await request(contract(first), bound("Child", coin.transactionHash), 503);
  const result = await job(contract(parent), bound("Factory", factory.transactionHash));
  assert.equal(result.kind, "verification_success");
  const artifact = await published(parent, "Factory");
  const original = await published(first, "Child");
  assert.equal(original.derived_from.transaction_hash, factory.transactionHash);
  const [next] = await mine([
    {
      to: parent,
      data: encodeFunctionData({ abi: contracts.Factory.abi, functionName: "create" }),
    },
  ]);
  const second = child(2);
  await until("forward factory provenance", async () => {
    const childArtifact = await published(second, "Child");
    return (
      childArtifact.derived_from?.transaction_hash === next.transactionHash &&
      childArtifact.derived_from.creator_address === parent
    );
  });
  const [target] = await mine([
    {
      to: parent,
      data: encodeFunctionData({ abi: contracts.Factory.abi, functionName: "create" }),
    },
  ]);
  const third = child(3);
  await until("published child creation", async () => {
    const response = await fetch(api + "/api/v1/addresses/" + third);
    if (response.status === 503 || response.status === 404) return;
    assert.equal(response.status, 200);
    const { data } = await response.json();
    return data.origin?.transaction_hash === target.transactionHash;
  });
  await until(
    "identified target",
    async () =>
      (await published(third, "Child")).derived_from?.transaction_hash === target.transactionHash,
  );
  await request(contract(third), bound("Child", next.transactionHash), 503);
  assert.equal(
    (await job(contract(third), bound("Child", target.transactionHash))).kind,
    "verification_success",
  );
  for (const [a, r] of [
    [first, factory],
    [second, next],
    [third, target],
  ]) {
    const { data } = await request("addresses/" + a);
    assert.equal(data.origin.transaction_hash, r.transactionHash);
    assert.equal(data.origin.source_address, parent);
    evidence.origins.push([
      a,
      data.origin.transaction_hash,
      data.origin.source_address,
      data.origin.trace_path,
    ]);
  }
  const calls = [];
  let path = "addresses/" + parent + "/internal-transactions?limit=1";
  while (path) {
    const page = await request(path);
    assert.equal(page.data.length, 1);
    calls.push(page.data[0]);
    assert.ok(calls.length <= 9);
    path = page.meta.next_cursor
      ? "addresses/" +
        parent +
        "/internal-transactions?limit=1&cursor=" +
        encodeURIComponent(page.meta.next_cursor)
      : null;
  }
  assert.deepEqual(
    calls.filter((c) => c.created_address).map((c) => c.created_address),
    [third, second, first],
  );
  console.log("factory backfill, forward publication, creation hints and paged internal calls");
  const methods = await request(
    "verifier/lookup-methods",
    {
      bytecode: runtime("Factory"),
      abi: [...artifact.abi, { type: "function", name: "unknown", inputs: [], outputs: [] }],
      source_map: artifact.runtime_code_artifacts.sourceMap,
      file_ids: { 0: "Activity.sol" },
    },
    200,
  );
  assert.deepEqual(
    methods.data.methods.map((m) => [m.signature, m.file_name]),
    [["create()", "Activity.sol"]],
  );
  async function artifacts() {
    const { data: abi } = await request(developer(parent) + "/abi");
    const { data: src } = await request(developer(parent) + "/source");
    assert.deepEqual(JSON.parse(abi.abi), artifact.abi);
    assert.deepEqual(JSON.parse(src.abi), artifact.abi);
    assert.deepEqual(src.deployment, abi.deployment);
    assert.equal(src.deployment.creation_block_hash, factory.blockHash);
    assert.ok(src.sources.includes("contract Factory"));
    return { abi, src };
  }
  const before = await artifacts();
  console.log("repair " + Number(factory.blockNumber));
  assert.equal((await inputLines.next()).value, "published");
  assert.deepEqual(await artifacts(), before);
  await interact({ api, from, rpc, address: first, abi: contracts.Child.abi });
  console.log("native source, ABI and method map agree with published artifact");
  const direct = address(coin);
  remote.set(direct.toLowerCase(), "Coin");
  const importContract = (a) => job(contract(a) + "/sourcify", { chain_id: "1" });
  assert.equal((await importContract(direct)).kind, "verification_success");
  await published(direct, "Coin");
  assert.equal(uploads, 0);
  const dest = address(batch);
  remote.set(dest.toLowerCase(), "Batch");
  const remoteBody = { address: dest, chain_id: "1" };
  const upload = {
    ...remoteBody,
    files: { "Activity.sol": source, "metadata.json": contracts.Batch.metadata },
  };
  const sent = await job("verifier/sourcify", upload, "sourcify_outcome_unknown");
  assert.equal(await job("verifier/sourcify", upload, "sourcify_outcome_unknown"), sent);
  assert.equal(
    await job(
      "verifier/sourcify",
      { ...upload, address: dest.toLowerCase() },
      "sourcify_outcome_unknown",
    ),
    sent,
  );
  assert.equal(uploads, 1);
  assert.equal((await importContract(dest)).kind, "verification_success");
  await published(dest, "Batch");
  const handoff = "verifier/sourcify/from-etherscan";
  await request(handoff, { ...remoteBody, api_key: "not-accepted" }, 400);
  assert.equal(keyless, 0);
  assert.equal((await job(handoff, remoteBody)).kind, "sourcify_success");
  assert.equal(keyless, 1);
  assert.ok(lookups >= 2 && polls >= 1);
  evidence.remote = { uploads, keyless, tickets: [...remote.keys()] };
  evidence.creations = calls.map((c) => [c.trace_path, c.created_address, c.transaction_hash]);
  evidence.methods = methods.data.methods.map((m) => [m.signature, m.file_name]);
  console.log("local import, lost acknowledgement, reimport and keyless handoff");
}
try {
  if (process.argv[4] === "charts") {
    evidence.charts = await charts({ rpc, api, mine, creation, request, until });
  } else if (process.argv[4] === "routes") {
    const { routes } = await import("./routes.mjs");
    evidence.routes = await routes({
      inputLines,
      api,
      rpc,
      from,
      mine,
      job,
      until,
      request,
      contract,
      bound,
    });
  } else {
    const [factory, coin, batch] = await mine(
      ["Factory", "Coin", "Batch"].map((name) => ({ data: creation(name) })),
    );
    await activity(coin, batch);
    await media({ api, key, origin, rpc, mine, contracts, creation, until });
    await verify(factory, coin, batch);
  }
  console.log("evidence " + JSON.stringify(evidence));
} finally {
  tls.closeAllConnections();
  tls.close();
}
