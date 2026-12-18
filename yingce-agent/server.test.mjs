import assert from "node:assert/strict";
import test from "node:test";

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
