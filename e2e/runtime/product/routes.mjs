import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";

import { connect } from "./wallet.mjs";
const require = createRequire(new URL("../../../preview/contracts/package.json", import.meta.url));
const solc = require("solc");
const { encodeDeployData, encodeFunctionData, getAddress, zeroAddress, toHex } = require("viem");
const { chromium, expect } = createRequire(new URL("../../../web/package.json", import.meta.url))(
  "@playwright/test",
);
const input = {
  language: "Solidity",
  sources: {
    "Routes.sol": { content: readFileSync(new URL("Routes.sol", import.meta.url), "utf8") },
  },
  settings: { outputSelection: { "*": { "*": ["abi", "evm.bytecode"] } } },
};
const output = JSON.parse(
  solc.compile(JSON.stringify(input), {
    import(path) {
      assert.ok(path.startsWith("@openzeppelin/contracts/"));
      const content = readFileSync(require.resolve(path), "utf8");
      input.sources[path] = { content };
      return { contents: content };
    },
  }),
);
assert.ok(output.contracts, JSON.stringify(output.errors));
const artifacts = Object.assign({}, ...Object.values(output.contracts));
function deploy(name, ...args) {
  const { abi, evm } = artifacts[name];
  return { data: encodeDeployData({ abi, bytecode: "0x" + evm.bytecode.object, args }) };
}
function call(to, name, functionName, ...args) {
  return { to, data: encodeFunctionData({ abi: artifacts[name].abi, functionName, args }) };
}
export async function routes({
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
}) {
  const [first, second, router] = await mine(
    ["First", "Second", "Router"].map((name) => deploy(name)),
  );
  const addr = (r) => getAddress(r.contractAddress);
  const a = addr(first),
    b = addr(second);
  const [beacon, split, diamond] = await mine([
    deploy("UpgradeableBeacon", a, from),
    deploy("Split", a, b),
    deploy("OneSelector", a),
  ]);
  const [proxy] = await mine([deploy("BeaconProxy", addr(beacon), "0x")]);
  const p = addr(proxy),
    d = addr(diamond);
  const inspect = async (path, check) =>
    until(path, async () => {
      const res = await fetch(api + "/api/v1/" + path);
      if ([404, 503, 409].includes(res.status)) return;
      assert.equal(res.status, 200);
      const { data } = await res.json();
      if (check(data)) return data;
    });
  const trace = (tx, target) =>
    inspect("transactions/" + tx.transactionHash + "/trace", (data) =>
      data.frames.some((f) => f.decoding?.abi_source?.address === target),
    );
  const path = "contracts/" + p + "/proxy";
  await inspect(
    path,
    (data) => data.snapshot.block_hash === proxy.blockHash && data.implementation?.address === a,
  );
  for (const [r, name] of [
    [first, "First"],
    [second, "Second"],
    [beacon, "UpgradeableBeacon"],
    [proxy, "BeaconProxy"],
  ]) {
    await inspect(
      "addresses/" + addr(r),
      (data) => data.origin?.transaction_hash === r.transactionHash,
    );
    console.log("verifying " + name);
    await job(contract(addr(r)), { ...bound(name, r.transactionHash), input });
    await inspect(contract(addr(r)), (v) => v.contract_name === name);
  }
  console.log("published beacon, proxy and both implementations");
  const record = (address) => ({ ...call(address, "First", "record"), value: "0x3" });
  const selector = record(d).data;
  const [old] = await mine([record(d)]);
  const change = (address) => call(d, "OneSelector", "change", address);
  await mine([change(b)]);
  const [replaced] = await mine([record(d)]);
  await mine([change(zeroAddress)]);
  const cuts = await inspect(
    "contracts/" + d + "/proxy/diamond-cuts",
    (data) => data.items.length === 3,
  );
  assert.deepEqual(
    cuts.items.map((item) => item.cuts.map((c) => [c.action, c.facet_address, c.selectors])),
    [[["remove", zeroAddress, [selector]]], [["replace", b, [selector]]], [["add", a, [selector]]]],
  );
  for (const [tx, target, value] of [
    [old, a, 1],
    [replaced, b, 2],
  ]) {
    const history = await trace(tx, target);
    assert.equal(history.block_hash, tx.blockHash);
    assert.ok(
      history.frames.some(
        (f) =>
          f.execution.address === target &&
          f.input === selector &&
          f.output === toHex(value, { size: 32 }) &&
          f.decoding?.output_status === "decoded",
      ),
    );
  }
  console.log("diamond historical execution after replacement and removal");
  const [initial] = await mine([record(p)]);
  await inspect(
    path,
    (data) => data.snapshot.block_hash === initial.blockHash && data.implementation?.address === a,
  );
  await job(path + "/verification", { expected_implementation: a });
  const before = await inspect(path, (data) => data.binding_id && data.management);
  assert.equal(before.management.target.address, addr(beacon));
  assert.equal(before.management.kind, "upgradeable_beacon");
  const directory = async (expected) => {
    const entries = await inspect(
      "addresses/" + p + "/log-events",
      (items) => items.filter((e) => e.name === "Recorded").length === expected.length,
    );
    const counts = [];
    for (const e of entries.filter((e) => e.name === "Recorded")) {
      const page = await request("addresses/" + p + "/logs?event_id=" + e.event_id);
      assert.equal(page.meta.next_cursor, undefined);
      assert.ok(page.data.every((row) => row.log.decoding.signature === e.signature));
      counts.push([e.signature, page.data.length]);
    }
    assert.deepEqual(counts.sort(), expected);
  };
  await directory([["Recorded(uint256)", 1]]);
  const snapshot = await rpc("evm_snapshot");
  const browser = await chromium.launch({
    channel: process.env.PLAYWRIGHT_USE_BUNDLED === "1" ? undefined : "chrome",
  });
  try {
    const page = await browser.newPage({ baseURL: api });
    page.setDefaultTimeout(12000);
    const sends = [];
    await page.exposeFunction("localRequest", async ({ method }) => {
      if (method === "eth_chainId") return "0x1";
      if (method === "eth_accounts" || method === "eth_requestAccounts") return [from];
      sends.push(method);
      throw Error("unexpected wallet request");
    });
    await connect(page, p);
    const management = page.getByRole("tab", { name: "Proxy management" });
    await management.click();
    const upgrade = page.locator(".abi-function-card").filter({ hasText: "upgradeTo(address)" });
    if (!(await upgrade.locator("form").isVisible())) await upgrade.locator("summary").click();
    await expect(upgrade.getByText(/High-risk upgrade operation/)).toBeVisible();
    await upgrade.locator("input").first().fill(b);
    await expect(upgrade.getByRole("button", { name: "Send transaction" })).toBeEnabled();
    await page.getByRole("tab", { name: "Write implementation (as proxy)" }).click();
    const send = page.getByRole("button", { name: "Send transaction" });
    await page.locator(".abi-function-card input").first().fill("3");
    await expect(send).toBeEnabled();
    console.log("hold storage");
    assert.equal((await inputLines.next()).value, "ready");
    const [prior, , ambiguous, after] = await mine([
      record(p),
      call(addr(beacon), "UpgradeableBeacon", "upgradeTo", b),
      { ...call(addr(router), "Router", "invoke", addr(split)), value: "0x3" },
      record(p),
    ]);
    const gap = await inspect(path, (data) => !data.interaction_id);
    assert.equal(gap.implementation?.address, a);
    const refresh = page.waitForResponse((res) => res.url().includes(path));
    await send.click();
    assert.equal((await (await refresh).json()).data.interaction_id, undefined);
    await expect(page.getByText(/binding or target changed/).first()).toBeVisible();
    assert.deepEqual(sends, []);
    console.log("release storage");
    assert.equal((await inputLines.next()).value, "ready");
    const next = await inspect(
      path,
      (data) => data.implementation?.address === b && data.interaction_id,
    );
    assert.notEqual(next.binding_id, before.binding_id);
    assert.equal(next.management, undefined);
    await page.reload();
    await expect(management).toHaveCount(0);
    assert.deepEqual(sends, []);
    console.log("stale proxy write stopped before wallet, management withdrawn");
    await trace(prior, a);
    await trace(after, b);
    await inspect(
      "contracts/" + addr(split) + "/proxy",
      (data) => data.implementation?.address === b,
    );
    const result = await trace(ambiguous, b);
    const parent = result.frames.find((f) => f.to === addr(split));
    assert.equal(parent.input, selector);
    assert.equal(parent.output, toHex(2, { size: 32 }));
    assert.equal(parent.decoding.status, "ambiguous");
    assert.equal(parent.decoding.abi_source, undefined);
    assert.equal(parent.decoding.output_status, "unknown");
    assert.deepEqual(parent.decoding.outputs, []);
    await directory([
      ["Recorded(bytes32)", 1],
      ["Recorded(uint256)", 2],
    ]);
  } finally {
    await browser.close();
  }
  assert.equal(await rpc("evm_revert", snapshot), true);
  await mine([record(b)]);
  await directory([["Recorded(uint256)", 1]]);
  console.log("ambiguous output preserves bytes and event counts follow the canonical branch");
  return {
    proxy: p,
    diamond: d,
    cuts: cuts.items.map((item) => item.cuts.map((c) => [c.action, c.facet_address, c.selectors])),
    previous: old.transactionHash,
    replacement: replaced.transactionHash,
  };
}
