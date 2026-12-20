import assert from "node:assert/strict";
import { request as httpRequest } from "node:http";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";

import { RunDirectories } from "./run-directories.mjs";
import { createAgentServer, parseAllowedBridgeHosts, validateBridgeURL } from "./server.mjs";

test("explicit invalid bridge lists fail closed", () => {
  for (const invalid of ["", "backend,10.0.0.0/33", "10.0.0.0/", "*.", "https://backend", []]) {
    assert.throws(() => parseAllowedBridgeHosts(invalid), /YINGCE_AGENT_ALLOWED_BRIDGE_HOSTS/);
  }
  assert.throws(() => validateBridgeURL("http://backend:8080", parseAllowedBridgeHosts("worker")));
});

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

test("X-Yingce-Bridge-URL streams stdin, enforces allowlist, preserves fallback, and rejects oversized streams with 413", async () => {
  const root = await mkdtemp(join(tmpdir(), "yingce-server-stream-"));
  const runtimePath = join(root, "mock-runtime.mjs");
  await writeFile(
    runtimePath,
    `
const chunks = [];
for await (const chunk of process.stdin) chunks.push(chunk);
const raw = Buffer.concat(chunks).toString("utf8");
process.stdout.write(JSON.stringify({ event: "done", envBridge: process.env.YINGCE_AGENT_BRIDGE_URL || "", bodyLen: raw.length }) + "\\n");
`,
  );
  const token = "t".repeat(32);
  const agent = await createAgentServer({
    token,
    runtimePath,
    tempRoot: join(root, "runs"),
    allowedBridgeHosts: "backend,127.0.0.1",
    bodyTimeout: 5000,
  });
  await new Promise(resolve => agent.server.listen(0, "127.0.0.1", resolve));
  const { port } = agent.server.address();
  try {
    // 1. Streaming path with X-Yingce-Bridge-URL header
    const streamedRes = await fetch(`http://127.0.0.1:${port}/v1/runs`, {
      method: "POST",
      headers: {
        authorization: `Bearer ${token}`,
        "content-type": "application/json",
        "x-yingce-bridge-url": "http://backend:8080/bridge",
      },
      body: JSON.stringify({ bridgeURL: "http://backend:8080/bridge", hello: "world" }),
    });
    assert.equal(streamedRes.status, 200);
    const streamedEvent = JSON.parse((await streamedRes.text()).trim());
    assert.equal(streamedEvent.event, "done");
    assert.equal(streamedEvent.envBridge, "http://backend:8080/bridge");
    assert.ok(streamedEvent.bodyLen > 0);

    // 2. Disallowed X-Yingce-Bridge-URL rejected before spawning
    const blockedRes = await fetch(`http://127.0.0.1:${port}/v1/runs`, {
      method: "POST",
      headers: {
        authorization: `Bearer ${token}`,
        "content-type": "application/json",
        "x-yingce-bridge-url": "http://169.254.169.254/latest/meta-data",
      },
      body: JSON.stringify({ bridgeURL: "http://169.254.169.254/latest/meta-data" }),
    });
    assert.equal(blockedRes.status, 400);

    // 3. Headerless fallback validates JSON body and runs cleanly
    const fallbackRes = await fetch(`http://127.0.0.1:${port}/v1/runs`, {
      method: "POST",
      headers: {
        authorization: `Bearer ${token}`,
        "content-type": "application/json",
      },
      body: JSON.stringify({ bridgeURL: "http://backend:8080/bridge", fallback: true }),
    });
    assert.equal(fallbackRes.status, 200);
    const fallbackEvent = JSON.parse((await fallbackRes.text()).trim());
    assert.equal(fallbackEvent.event, "done");
    assert.equal(fallbackEvent.envBridge, "");

    // 4. Chunked streaming body exceeding 32 MiB fails cleanly with 413
    const oversizedStatus = await new Promise((resolve, reject) => {
      const req = httpRequest(
        {
          host: "127.0.0.1",
          port,
          method: "POST",
          path: "/v1/runs",
          headers: {
            authorization: `Bearer ${token}`,
            "content-type": "application/json",
            "x-yingce-bridge-url": "http://backend:8080/bridge",
          },
        },
        res => {
          res.resume();
          res.once("end", () => resolve(res.statusCode));
        },
      );
      req.on("error", () => {});
      const chunk = Buffer.alloc(1024 * 1024, "a");
      for (let i = 0; i < 33; i++) req.write(chunk);
      req.end();
      setTimeout(() => reject(new Error("timed out waiting for 413")), 5000).unref();
    });
    assert.equal(oversizedStatus, 413);

    // 5. /healthz accepts GET/HEAD with query strings without auth
    const healthGet = await fetch(`http://127.0.0.1:${port}/healthz?ts=123`);
    assert.equal(healthGet.status, 200);
    const healthHead = await fetch(`http://127.0.0.1:${port}/healthz?ts=123`, { method: "HEAD" });
    assert.equal(healthHead.status, 200);
    assert.equal(await healthHead.text(), "");
  } finally {
    await agent.close();
    await rm(root, { recursive: true, force: true });
  }
});

test("pre-header stdout buffering preserves >64 NDJSON lines without dropping events", async () => {
  const root = await mkdtemp(join(tmpdir(), "yingce-server-preheader-"));
  const runtimePath = join(root, "burst-runtime.mjs");
  await writeFile(
    runtimePath,
    `
let out = "";
for (let i = 0; i < 120; i++) {
  out += JSON.stringify({ event: "log", seq: i }) + "\\n";
}
process.stdout.write(out);
for await (const _ of process.stdin) {}
process.stdout.write(JSON.stringify({ event: "done" }) + "\\n");
`,
  );
  const token = "u".repeat(32);
  const agent = await createAgentServer({
    token,
    runtimePath,
    tempRoot: join(root, "runs"),
    allowedBridgeHosts: "backend,127.0.0.1",
    bodyTimeout: 5000,
  });
  await new Promise(resolve => agent.server.listen(0, "127.0.0.1", resolve));
  const { port } = agent.server.address();
  try {
    const responseText = await new Promise((resolve, reject) => {
      const req = httpRequest(
        {
          host: "127.0.0.1",
          port,
          method: "POST",
          path: "/v1/runs",
          headers: {
            authorization: `Bearer ${token}`,
            "content-type": "application/json",
            "x-yingce-bridge-url": "http://backend:8080/bridge",
          },
        },
        res => {
          const chunks = [];
          res.on("data", c => chunks.push(c));
          res.once("end", () => resolve(Buffer.concat(chunks).toString("utf8")));
        },
      );
      req.on("error", reject);
      req.write('{"bridgeURL":"http://backend:8080/bridge",');
      setTimeout(() => {
        req.end('"done":true}');
      }, 80);
    });
    const events = responseText.trim().split("\n").map(line => JSON.parse(line));
    const seqs = events.filter(e => e.event === "log").map(e => e.seq);
    assert.equal(seqs.length, 120);
    for (let i = 0; i < 120; i++) assert.equal(seqs[i], i);
    assert.equal(events.at(-1).event, "done");
  } finally {
    await agent.close();
    await rm(root, { recursive: true, force: true });
  }
});

test("streaming /v1/runs emits runtime_error and releases slot when runtime exits immediately", async () => {
  const token = "test-token-123456789012345678901234";
  const root = await mkdtemp(join(tmpdir(), "yingce-agent-spawn-fail-"));
  const agent = await createAgentServer({
    token,
    runtimePath: join(root, "nonexistent-runtime.mjs"),
    tempRoot: join(root, "runs"),
    maxSessions: 1,
    maxQueue: 1,
    waitTimeout: 1000,
    bodyTimeout: 1000,
  });
  await new Promise(resolve => agent.server.listen(0, "127.0.0.1", resolve));
  const { port } = agent.server.address();
  try {
    const body = await new Promise((resolve, reject) => {
      const req = httpRequest(
        {
          hostname: "127.0.0.1",
          port,
          method: "POST",
          path: "/v1/runs",
          headers: {
            authorization: `Bearer ${token}`,
            "content-type": "application/json",
            expect: "100-continue",
            "x-yingce-bridge-url": "http://backend:8080/bridge",
          },
        },
        res => {
          const chunks = [];
          res.on("data", chunk => chunks.push(chunk));
          res.once("end", () => resolve(Buffer.concat(chunks).toString("utf8")));
        },
      );
      req.on("continue", () => {
        req.end("{}");
      });
      req.on("error", reject);
      req.flushHeaders();
    });
    assert.match(body, /"runtime_error"/);
    assert.equal(agent.gate.active, 0);
  } finally {
    await agent.close();
    await rm(root, { recursive: true, force: true });
  }
});

test("streaming /v1/runs ends response cleanly when runtime exits 0 before stdin streaming", async () => {
  const root = await mkdtemp(join(tmpdir(), "yingce-agent-early-exit-"));
  const runtimePath = join(root, "early-exit-runtime.mjs");
  await writeFile(runtimePath, 'process.stdout.write(\'{"event":"settled"}\\n\', () => process.exit(0));\n');
  const token = "t".repeat(40);
  const agent = await createAgentServer({
    token,
    runtimePath,
    runsRoot: join(root, "runs"),
    allowedBridgeHosts: ["backend"],
    bodyTimeout: 1000,
  });
  const originalCreate = agent.directories.create.bind(agent.directories);
  agent.directories.create = async () => {
    const entry = await originalCreate();
    const originalChildStarted = entry.childStarted.bind(entry);
    entry.childStarted = async (...args) => {
      await originalChildStarted(...args);
      await new Promise(resolve => setTimeout(resolve, 150));
    };
    return entry;
  };
  await new Promise(resolve => agent.server.listen(0, "127.0.0.1", resolve));
  const { port } = agent.server.address();
  try {
    const result = await new Promise((resolve, reject) => {
      const req = httpRequest(
        {
          hostname: "127.0.0.1",
          port,
          method: "POST",
          path: "/v1/runs",
          headers: {
            authorization: `Bearer ${token}`,
            "content-type": "application/json",
            "x-yingce-bridge-url": "http://backend:8080/bridge",
          },
        },
        res => {
          const chunks = [];
          res.on("data", chunk => chunks.push(chunk));
          res.once("end", () => resolve({ status: res.statusCode, connection: res.headers.connection, body: Buffer.concat(chunks).toString("utf8") }));
        },
      );
      req.on("error", reject);
      req.setTimeout(5000, () => req.destroy(new Error("timed out waiting for response end")));
      req.end("{}");
    });
    assert.equal(result.status, 200);
    assert.equal(result.connection, "close");
    await new Promise(resolve => setTimeout(resolve, 20));
    assert.equal(agent.gate.active, 0);
  } finally {
    await agent.close();
    await rm(root, { recursive: true, force: true });
  }
});

test("NDJSON stdout handles multi-chunk UTF-8 lines and rejects lines exceeding 4 MiB", async () => {
  const token = "test-token-123456789012345678901234";
  const root = await mkdtemp(join(tmpdir(), "yingce-agent-ndjson-"));
  const runtimePath = join(root, "chunked-runtime.mjs");
  const { writeFile } = await import("node:fs/promises");
  await writeFile(
    runtimePath,
    `
    process.stdin.resume();
    process.stdin.on("end", async () => {
      const mode = process.env.MODE;
      const line1 = JSON.stringify({ event: "text", value: "你好世界🚀".repeat(20) }) + "\\n";
      const mid = Math.floor(line1.length / 2);
      const buf = Buffer.from(line1, "utf8");
      process.stdout.write(buf.subarray(0, mid));
      await new Promise(r => setTimeout(r, 10));
      process.stdout.write(buf.subarray(mid));
      process.stdout.write('{"event":"trailing"}');
    });
    `,
    "utf8",
  );
  const agent = await createAgentServer({
    token,
    runtimePath,
    tempRoot: join(root, "runs"),
    maxSessions: 1,
    maxQueue: 1,
    waitTimeout: 1000,
    bodyTimeout: 1000,
  });
  await new Promise(resolve => agent.server.listen(0, "127.0.0.1", resolve));
  const { port } = agent.server.address();
  try {
    const body = await new Promise((resolve, reject) => {
      const req = httpRequest(
        {
          hostname: "127.0.0.1",
          port,
          method: "POST",
          path: "/v1/runs",
          headers: { authorization: `Bearer ${token}`, "content-type": "application/json" },
        },
        res => {
          const chunks = [];
          res.on("data", c => chunks.push(c));
          res.once("end", () => resolve(Buffer.concat(chunks).toString("utf8")));
        },
      );
      req.on("error", reject);
      req.end("{}");
    });
    const events = body.trim().split("\n").map(line => JSON.parse(line));
    assert.equal(events.length, 2);
    assert.equal(events[0].event, "text");
    assert.equal(events[0].value, "你好世界🚀".repeat(20));
    assert.equal(events[1].event, "trailing");
  } finally {
    await agent.close();
  }

  const oversizePath = join(root, "oversize-runtime.mjs");
  await writeFile(
    oversizePath,
    `
    process.stdin.resume();
    process.stdin.on("end", () => {
      process.stdout.write("a".repeat(4 * 1024 * 1024 + 16));
    });
    `,
    "utf8",
  );
  const agent2 = await createAgentServer({
    token,
    runtimePath: oversizePath,
    tempRoot: join(root, "runs2"),
    maxSessions: 1,
    maxQueue: 1,
    waitTimeout: 1000,
    bodyTimeout: 1000,
  });
  await new Promise(resolve => agent2.server.listen(0, "127.0.0.1", resolve));
  const port2 = agent2.server.address().port;
  try {
    const body = await new Promise((resolve, reject) => {
      const req = httpRequest(
        {
          hostname: "127.0.0.1",
          port: port2,
          method: "POST",
          path: "/v1/runs",
          headers: { authorization: `Bearer ${token}`, "content-type": "application/json" },
        },
        res => {
          const chunks = [];
          res.on("data", c => chunks.push(c));
          res.once("end", () => resolve(Buffer.concat(chunks).toString("utf8")));
        },
      );
      req.on("error", reject);
      req.end("{}");
    });
    assert.match(body, /Agent runtime stdout line exceeded limit/);
  } finally {
    await agent2.close();
    await rm(root, { recursive: true, force: true });
  }
});

test("streaming /v1/runs flushes buffered runtime_error on early non-zero exit", async () => {
  const token = "test-token-123456789012345678901234";
  const root = await mkdtemp(join(tmpdir(), "yingce-agent-early-err-"));
  const scriptPath = join(root, "early-err-runtime.mjs");
  await writeFile(
    scriptPath,
    `
    process.stdout.write(JSON.stringify({ event: "runtime_error", message: "boom early" }) + "\\n");
    process.exit(1);
    `,
    "utf8",
  );
  const agent = await createAgentServer({
    token,
    runtimePath: scriptPath,
    tempRoot: join(root, "runs"),
    maxSessions: 1,
    maxQueue: 1,
    waitTimeout: 1000,
    bodyTimeout: 1000,
  });
  await new Promise(resolve => agent.server.listen(0, "127.0.0.1", resolve));
  const { port } = agent.server.address();
  try {
    const result = await new Promise((resolve, reject) => {
      const req = httpRequest(
        {
          hostname: "127.0.0.1",
          port,
          method: "POST",
          path: "/v1/runs",
          headers: {
            authorization: `Bearer ${token}`,
            "content-type": "application/json",
            "x-yingce-bridge-url": "http://backend:8080/bridge",
          },
        },
        res => {
          const chunks = [];
          res.on("data", chunk => chunks.push(chunk));
          res.once("end", () => resolve({ status: res.statusCode, body: Buffer.concat(chunks).toString("utf8") }));
        },
      );
      req.on("error", reject);
      req.write('{"bridgeURL":"http://backend:8080/bridge"}');
      setTimeout(() => req.end(), 60);
    });
    assert.equal(result.status, 200);
    assert.match(result.body, /"event":"runtime_error"/);
    assert.match(result.body, /boom early/);
  } finally {
    await agent.close();
    await rm(root, { recursive: true, force: true });
  }
});

test("streaming /v1/runs formats signal exit without code null", async () => {
  const token = "test-token-123456789012345678901234";
  const root = await mkdtemp(join(tmpdir(), "yingce-agent-sig-exit-"));
  const scriptPath = join(root, "sig-exit-runtime.mjs");
  await writeFile(
    scriptPath,
    `
    process.kill(process.pid, "SIGKILL");
    `,
    "utf8",
  );
  const agent = await createAgentServer({
    token,
    runtimePath: scriptPath,
    tempRoot: join(root, "runs"),
    maxSessions: 1,
    maxQueue: 1,
    waitTimeout: 1000,
    bodyTimeout: 1000,
  });
  await new Promise(resolve => agent.server.listen(0, "127.0.0.1", resolve));
  const { port } = agent.server.address();
  try {
    const result = await new Promise((resolve, reject) => {
      const req = httpRequest(
        {
          hostname: "127.0.0.1",
          port,
          method: "POST",
          path: "/v1/runs",
          headers: {
            authorization: `Bearer ${token}`,
            "content-type": "application/json",
            "x-yingce-bridge-url": "http://backend:8080/bridge",
          },
        },
        res => {
          const chunks = [];
          res.on("data", chunk => chunks.push(chunk));
          res.once("end", () => resolve({ status: res.statusCode, body: Buffer.concat(chunks).toString("utf8") }));
        },
      );
      req.on("error", reject);
      req.write('{"bridgeURL":"http://backend:8080/bridge"}');
      setTimeout(() => req.end(), 60);
    });
    assert.doesNotMatch(result.body, /code null/);
    assert.match(result.body, /SIGKILL/);
  } finally {
    await agent.close();
    await rm(root, { recursive: true, force: true });
  }
});
