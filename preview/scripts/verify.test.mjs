import assert from "node:assert/strict";
import test from "node:test";

test("temporary key is passed only through stdin and revoked on success or failure", async () => {
  const { verifyPreview } = await import("./verify.mjs");
  for (const fail of [false, true]) {
    const calls = [];
    const invoke = (args, options) => {
      calls.push(args);
      assert.ok(!args.includes("test-token"));
      if (args.includes("create"))
        return JSON.stringify({ token: "test-token", prefix: "test-prefix" });
      if (args.includes("run")) {
        assert.equal(options.input, "test-token");
        assert.equal(options.env, undefined);
        if (fail) throw Error("test failed");
      }
      return "{}";
    };
    if (fail) assert.throws(() => verifyPreview(invoke), /test failed/);
    else verifyPreview(invoke);
    assert.ok(calls.at(-1).includes("revoke"));
    assert.ok(calls.at(-1).includes("test-prefix"));
  }
});
