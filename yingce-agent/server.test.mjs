import assert from "node:assert/strict";
import { channel } from "node:diagnostics_channel";
import { request as httpRequest } from "node:http";
import { mkdir, mkdtemp, readdir, rm, symlink, utimes, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";

import { RunDirectories } from "./run-directories.mjs";
import { createAgentServer, parseAllowedBridgeHosts, shouldSignalProcessGroup, validateBridgeURL } from "./server.mjs";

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

test("streaming /v1/runs ends response cleanly when runtime exits 0 before stdin streaming", async t => {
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
  const children = channel("child_process");
  let runtimeExitCode;
  const watchRuntime = ({ process: child }) => {
    child.once("exit", code => {
      if (child.spawnargs.includes(runtimePath)) runtimeExitCode = code;
    });
  };
  children.subscribe(watchRuntime);
  t.after(() => children.unsubscribe(watchRuntime));
  const originalCreate = agent.directories.create.bind(agent.directories);
  agent.directories.create = async () => {
    const entry = await originalCreate();
    const originalChildStarted = entry.childStarted.bind(entry);
    entry.childStarted = async (...args) => {
      await originalChildStarted(...args);
      await t.waitFor(() => assert.equal(runtimeExitCode, 0));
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
    await t.waitFor(() => assert.equal(agent.gate.active, 0));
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

test("streaming /v1/runs does not deadlock when child writes >=64 lines and exits early before headers", async t => {
  const token = "test-token-123456789012345678901234";
  const root = await mkdtemp(join(tmpdir(), "yingce-agent-early-burst-"));
  const scriptPath = join(root, "early-burst-runtime.mjs");
  await writeFile(
    scriptPath,
    `
    for (let i = 0; i < 120; i++) {
      process.stdout.write(JSON.stringify({ event: "log", seq: i, pad: "x".repeat(1024) }) + "\\n");
    }
    process.stdout.write(JSON.stringify({ event: "settled" }) + "\\n", () => process.exit(0));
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
          res.once("end", () => resolve({ status: res.statusCode, connection: res.headers.connection, body: Buffer.concat(chunks).toString("utf8") }));
        },
      );
      req.on("error", reject);
      req.setTimeout(5000, () => req.destroy(new Error("timed out waiting for early-burst response")));
      req.write('{"bridgeURL":"http://backend:8080/bridge",');
      setTimeout(() => {
        if (!req.destroyed && !req.writableEnded) req.end('"done":true}');
      }, 150);
    });
    assert.equal(result.status, 200);
    assert.equal(result.connection, "close");
    const events = result.body.trim().split("\n").map(line => JSON.parse(line));
    const seqs = events.filter(e => e.event === "log").map(e => e.seq);
    assert.equal(seqs.length, 120);
    for (let i = 0; i < 120; i++) assert.equal(seqs[i], i);
    assert.equal(events.at(-1).event, "settled");
    await t.waitFor(() => assert.equal(agent.gate.active, 0));
  } finally {
    await agent.close();
    await rm(root, { recursive: true, force: true });
  }
});

test("schedulePostExitClose terminates grandchild holding stderr open after child exits", async t => {
  const token = "test-token-123456789012345678901234";
  const root = await mkdtemp(join(tmpdir(), "yingce-agent-grandchild-stderr-"));
  const scriptPath = join(root, "grandchild-stderr-runtime.mjs");
  await writeFile(
    scriptPath,
    `
    import { spawn } from "node:child_process";
    for await (const _ of process.stdin) {}
    // Grandchild closes stdout (so child.stdout reaches EOF) but inherits stderr.
    const grandchild = spawn(process.execPath, ["-e", "setInterval(() => {}, 1000)"], {
      stdio: ["ignore", "ignore", "inherit"],
    });
    grandchild.unref();
    process.stdout.write(JSON.stringify({ event: "done" }) + "\\n", () => process.exit(0));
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
    killGrace: 150,
  });
  await new Promise(resolve => agent.server.listen(0, "127.0.0.1", resolve));
  const { port } = agent.server.address();
  try {
    const startedAt = Date.now();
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
      req.setTimeout(5000, () => req.destroy(new Error("timed out waiting for grandchild stderr cleanup")));
      req.end('{"bridgeURL":"http://backend:8080/bridge"}');
    });
    const elapsedMs = Date.now() - startedAt;
    assert.equal(result.status, 200);
    assert.match(result.body, /"event":"done"/);
    assert.ok(elapsedMs < 3000, `expected prompt termination via schedulePostExitClose, took ${elapsedMs}ms`);
    await t.waitFor(() => assert.equal(agent.gate.active, 0));
  } finally {
    await agent.close();
    await rm(root, { recursive: true, force: true });
  }
});

test("createAgentServer trims YINGCE_AGENT_TOKEN whitespace and rejects padded short tokens", async () => {
  const root = await mkdtemp(join(tmpdir(), "yingce-token-trim-"));
  const runtimePath = join(root, "noop-runtime.mjs");
  await writeFile(runtimePath, 'process.stdout.write(\'{"event":"done"}\\n\');\n');
  const prevEnvToken = process.env.YINGCE_AGENT_TOKEN;
  try {
    await assert.rejects(
      () => createAgentServer({ token: `   ${"a".repeat(31)}   `, runtimePath, tempRoot: join(root, "runs-short") }),
      /at least 32 characters/,
    );

    const bareToken = "k".repeat(32);
    process.env.YINGCE_AGENT_TOKEN = `  ${bareToken}\n`;
    const agent = await createAgentServer({
      runtimePath,
      tempRoot: join(root, "runs-env"),
      allowedBridgeHosts: "backend,127.0.0.1",
    });
    await new Promise(resolve => agent.server.listen(0, "127.0.0.1", resolve));
    const { port } = agent.server.address();
    try {
      const untrimmedRes = await fetch(`http://127.0.0.1:${port}/v1/limit`, {
        method: "PUT",
        headers: { authorization: `Bearer   ${bareToken} `, "content-type": "application/json" },
        body: JSON.stringify({ maxSessions: 1 }),
      });
      assert.equal(untrimmedRes.status, 401);

      const trimmedRes = await fetch(`http://127.0.0.1:${port}/v1/limit`, {
        method: "PUT",
        headers: { authorization: `Bearer ${bareToken}`, "content-type": "application/json" },
        body: JSON.stringify({ maxSessions: 1 }),
      });
      assert.equal(trimmedRes.status, 200);
    } finally {
      await agent.close();
    }
  } finally {
    if (prevEnvToken === undefined) delete process.env.YINGCE_AGENT_TOKEN;
    else process.env.YINGCE_AGENT_TOKEN = prevEnvToken;
    await rm(root, { recursive: true, force: true });
  }
});

test("shouldSignalProcessGroup guards against PID reuse after child exit when stdio pipes are closed", () => {
  const closedPipe = { readableEnded: true, destroyed: false, closed: false };
  const destroyedPipe = { readableEnded: false, destroyed: true, closed: false };
  const openPipe = { readableEnded: false, destroyed: false, closed: false };

  assert.equal(shouldSignalProcessGroup({ child: null, childExited: false, exitSettled: false }), false);
  assert.equal(shouldSignalProcessGroup({ child: { pid: 123, stdout: openPipe, stderr: openPipe }, childExited: false, exitSettled: true }), false);
  assert.equal(shouldSignalProcessGroup({ child: { pid: 123, stdout: closedPipe, stderr: closedPipe }, childExited: false, exitSettled: false }), true);
  // Post-exit with both stdio streams ended/closed must NOT signal -child.pid.
  assert.equal(shouldSignalProcessGroup({ child: { pid: 123, stdout: closedPipe, stderr: closedPipe }, childExited: true, exitSettled: false }), false);
  assert.equal(shouldSignalProcessGroup({ child: { pid: 123, stdout: destroyedPipe, stderr: closedPipe }, childExited: true, exitSettled: false }), false);
  // Post-exit with a grandchild demonstrably holding stdout or stderr open may still signal -child.pid.
  assert.equal(shouldSignalProcessGroup({ child: { pid: 123, stdout: openPipe, stderr: closedPipe }, childExited: true, exitSettled: false }), true);
  assert.equal(shouldSignalProcessGroup({ child: { pid: 123, stdout: closedPipe, stderr: openPipe }, childExited: true, exitSettled: false }), true);
});

test("RunDirectories cleans .meta/*.json and .meta/*.json.tmp orphans while preserving active markers", async () => {
  const root = await mkdtemp(join(tmpdir(), "yingce-meta-sweep-"));
  const dirs = await new RunDirectories({ root: join(root, "runs"), orphanTTL: 60_000 }).initialize();
  try {
    const metaDir = join(dirs.root, ".meta");
    const active = await dirs.create();
    const activeName = active.path.split(/[\\/]/).pop();
    const activeTmpPath = join(metaDir, `${activeName}.json.tmp`);
    await writeFile(activeTmpPath, '{"partial":true}', { mode: 0o600 });

    // Orphan marker and orphan .tmp without corresponding run-* directories
    await writeFile(join(metaDir, "run-orphanjson.json"), '{"version":1}', { mode: 0o600 });
    await writeFile(join(metaDir, "run-orphantmp.json.tmp"), '{"version":1}', { mode: 0o600 });

    // Existing live run directory with both fresh and stale .tmp markers
    const liveDir = join(dirs.root, "run-livefresh");
    await mkdir(liveDir, { mode: 0o700 });
    await writeFile(
      join(metaDir, "run-livefresh.json"),
      JSON.stringify({ version: 1, parentPID: process.pid, childPID: process.pid, createdAt: Date.now() }),
      { mode: 0o600 },
    );
    await writeFile(join(metaDir, "run-livefresh.json.tmp"), '{"writing":true}', { mode: 0o600 });

    const staleTmpDir = join(dirs.root, "run-livestale");
    await mkdir(staleTmpDir, { mode: 0o700 });
    await writeFile(
      join(metaDir, "run-livestale.json"),
      JSON.stringify({ version: 1, parentPID: process.pid, childPID: process.pid, createdAt: Date.now() }),
      { mode: 0o600 },
    );
    const staleTmpPath = join(metaDir, "run-livestale.json.tmp");
    await writeFile(staleTmpPath, '{"stale":true}', { mode: 0o600 });
    const oldTime = new Date(Date.now() - 120_000);
    await utimes(staleTmpPath, oldTime, oldTime);

    // Symlink inside .meta must never be removed
    const outsideFile = join(root, "outside.json");
    await writeFile(outsideFile, "keep", { mode: 0o600 });
    await symlink(outsideFile, join(metaDir, "run-symlinked.json"));

    await dirs.sweep();

    const remainingMeta = new Set(await readdir(metaDir));
    assert.equal(remainingMeta.has("run-orphanjson.json"), false);
    assert.equal(remainingMeta.has("run-orphantmp.json.tmp"), false);
    assert.equal(remainingMeta.has("run-livestale.json.tmp"), false);
    assert.equal(remainingMeta.has(`${activeName}.json`), true);
    assert.equal(remainingMeta.has(`${activeName}.json.tmp`), true);
    assert.equal(remainingMeta.has("run-livefresh.json"), true);
    assert.equal(remainingMeta.has("run-livefresh.json.tmp"), true);
    assert.equal(remainingMeta.has("run-livestale.json"), true);
    assert.equal(remainingMeta.has("run-symlinked.json"), true);

    // cleanup() removes both marker and leftover .tmp for the active run
    await active.cleanup();
    const afterCleanup = new Set(await readdir(metaDir));
    assert.equal(afterCleanup.has(`${activeName}.json`), false);
    assert.equal(afterCleanup.has(`${activeName}.json.tmp`), false);
  } finally {
    dirs.close();
    await rm(root, { recursive: true, force: true });
  }
});
