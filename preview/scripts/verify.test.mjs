import assert from "node:assert/strict";
import test from "node:test";

test("temporary key is passed only through stdin and revoked on success or failure", async () => {
  const { verifyPreview } = await import("./verify.mjs");
  for (const [result, fails] of [
    [{ status: 0 }, false],
    [{ status: 1, stderr: "test-token" }, true],
    // A timed-out child can handle SIGTERM and exit successfully.
    [{ status: 0, error: new Error("ETIMEDOUT") }, true],
  ]) {
    const calls = [];
    const invoke = (_docker, args, options) => {
      calls.push(args);
      assert.ok(!args.includes("test-token"));
      if (args.includes("create"))
        return {
          status: 0,
          stdout: JSON.stringify({ token: "test-token", prefix: "test-prefix" }),
        };
      if (args.includes("run")) {
        assert.equal(options.input, "test-token");
        assert.equal(options.env, undefined);
        return result;
      }
      return { status: 0, stdout: "{}" };
    };
    if (fails)
      assert.throws(() => verifyPreview(invoke), { message: "Genesis verification failed" });
    else verifyPreview(invoke);
    assert.ok(calls.at(-1).includes("revoke"));
    assert.ok(calls.at(-1).includes("test-prefix"));
  }
});
