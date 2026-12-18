import assert from "node:assert/strict";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";

import { RunDirectories } from "./run-directories.mjs";
import { parseAllowedBridgeHosts, validateBridgeURL } from "./server.mjs";

test("validateBridgeURL blocks full RFC4291 fe80::/10 link-local and Alibaba IMDS under CIDR allowlist", () => {
  const allowAllV4V6 = parseAllowedBridgeHosts(["100.64.0.0/10", "fe80::/10", "169.254.0.0/16"]);
  for (const blocked of [
    "http://[fe80::1]:8080",
    "http://[fe90::1]:8080",
    "http://[febf::1]:8080",
    "http://100.100.100.200/latest/meta-data",
    "http://[::ffff:100.100.100.200]/latest/meta-data",
    "http://169.254.169.254/latest/meta-data",
  ]) {
    assert.throws(() => validateBridgeURL(blocked, allowAllV4V6), /not in allowed list/i, `expected block for ${blocked}`);
  }
  assert.doesNotThrow(() => validateBridgeURL("http://backend:8080"));
});

test("RunDirectories.cleanup removes directory from active set even when removeDir fails", async () => {
  const root = await mkdtemp(join(tmpdir(), "yingce-rundir-test-"));
  const logged = [];
  try {
    const dirs = new RunDirectories({
      root,
      onError: (msg) => logged.push(msg),
      removeDir: async () => {
        throw Object.assign(new Error("EBUSY"), { code: "EBUSY" });
      },
    });
    const entry = await dirs.create();
    assert.equal(dirs.active.has(entry.path), true);
    await entry.cleanup();
    assert.equal(dirs.active.has(entry.path), false);
    assert.equal(logged.length, 1);
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});
