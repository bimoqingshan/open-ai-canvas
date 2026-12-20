import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { createServer, request as httpRequest } from "node:http";
import { mkdtemp, mkdir, readFile, readdir, rm, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import test from "node:test";
import { createAgentServer, validateBridgeURL } from "../../../yingce-agent/server.mjs";
import { RunDirectories } from "../../../yingce-agent/run-directories.mjs";
import { SessionAdmission } from "../../../yingce-agent/session-admission.mjs";
import { createBridgeDispatcher, createSafeBridgeLookup, isBlockedBridgeIP, validateBridgeURL as validateRuntimeBridgeURL } from "./agent-runtime.mjs";

const token = "test-".repeat(8);
const runtime = fileURLToPath(new URL("./agent-runtime.mjs", import.meta.url));

async function listRunDirs(root) {
  return (await readdir(root)).filter(name => name.startsWith("run-"));
}

async function until(check) {
  const deadline = Date.now() + 10000;
  while (Date.now() < deadline) {
    if (await check()) return;
    await new Promise(resolve => setTimeout(resolve, 10));
  }
  assert.fail("condition did not become true");
}

async function startService(t, options = {}) {
  const directory = await mkdtemp(join(tmpdir(), "agent-lifecycle-test-"));
  const service = await createAgentServer({ token, runtimePath: runtime, tempRoot: join(directory, "runs"), maxSessions: 1, maxQueue: 1, waitTimeout: 100, bodyTimeout: 100, killGrace: 50, ...options });
  await new Promise(resolve => service.server.listen(0, "127.0.0.1", resolve));
  const url = `http://127.0.0.1:${service.server.address().port}`;
  t.after(async () => {
    await service.close();
    await rm(directory, { recursive: true, force: true });
  });
  return { ...service, url, directory };
}

test("real runtime directories are reclaimed after normal exit, HTTP cancellation, and SIGKILL", async t => {
  for (const mode of ["normal", "cancel", "kill"]) {
    await t.test(mode, async t => {
      const service = await startService(t);
      let entered = false;
      const bridge = createServer(async (request, response) => {
        for await (const chunk of request) {}
        response.setHeader("content-type", "application/json");
        if (request.url === "/model") {
          entered = true;
          if (mode !== "normal") return;
          response.end(JSON.stringify({ text: "completed" }));
        } else {
          response.end("{}");
        }
      });
      await new Promise(resolve => bridge.listen(0, "127.0.0.1", resolve));
      t.after(async () => { bridge.closeAllConnections(); await new Promise(resolve => bridge.close(resolve)); });
      const controller = new AbortController();
      const response = await fetch(`${service.url}/v1/runs`, {
        method: "POST", headers: { authorization: `Bearer ${token}`, "content-type": "application/json" }, signal: controller.signal,
        body: JSON.stringify({ bridgeURL: `http://127.0.0.1:${bridge.address().port}`, bridgeToken: "local-test", prompt: "test", systemPrompt: "test", tools: [], model: { id: "test-model", contextWindow: 8192, maxTokens: 1024 } }),
      });
      const result = response.text().catch(error => error);
      await until(() => entered);
      if (mode === "cancel") controller.abort();
      if (mode === "kill") {
        const [name] = await listRunDirs(service.directories.root);
        const owner = JSON.parse(await readFile(join(service.directories.root, ".meta", `${name}.json`), "utf8"));
        process.kill(owner.childPID, "SIGKILL");
      }
      const output = await result;
      if (mode === "normal") {
        assert.match(output, /"settled"/);
        assert.doesNotMatch(output, /runtime_error/);
      }
      if (mode === "kill") assert.match(output, /runtime_error/);
      await until(async () => service.gate.active === 0 && (await listRunDirs(service.directories.root)).length === 0);
    });
  }
});

test("cancelled runtime ignoring SIGTERM is killed and its directory is reclaimed", async t => {
  const directory = await mkdtemp(join(tmpdir(), "agent-stubborn-test-"));
  t.after(() => rm(directory, { recursive: true, force: true }));
  const fake = join(directory, "runtime.mjs");
  await writeFile(fake, `
import { writeFileSync } from "node:fs";
import { join } from "node:path";
process.on("SIGTERM", () => {});
process.stdin.resume();
writeFileSync(join(process.env.YINGCE_AGENT_RUN_DIR, "ready"), "ready");
process.stdout.write('{"event":"ready"}\\n');
process.stdout.write("x".repeat(8 * 1024 * 1024));
setInterval(() => {}, 1000);
`);
  const service = await startService(t, { runtimePath: fake });
  const controller = new AbortController();
  const response = await fetch(`${service.url}/v1/runs`, { method: "POST", headers: { authorization: `Bearer ${token}` }, body: "{}", signal: controller.signal });
  // Keep the client unread so cancellation must also unwind stdout backpressure.
  const reader = response.body.getReader();
  await until(async () => {
    const [name] = await listRunDirs(service.directories.root);
    return name && readFile(join(service.directories.root, name, "ready")).then(() => true, () => false);
  });
  controller.abort();
  await reader.cancel().catch(() => {});
  await until(async () => service.gate.active === 0 && (await listRunDirs(service.directories.root)).length === 0);
});

function incompleteRequest(url) {
  let resolveResponse;
  const response = new Promise(resolve => { resolveResponse = resolve; });
  const request = httpRequest(`${url}/v1/runs`, { method: "POST", headers: { authorization: `Bearer ${token}`, "content-length": "100" } }, res => {
    res.resume();
    res.once("end", () => resolveResponse(res.statusCode));
  });
  request.on("error", () => resolveResponse(499));
  request.flushHeaders();
  return { request, response };
}

test("HTTP admission bounds the queue before reading bodies and expires slow reads", async t => {
  const service = await startService(t, { bodyTimeout: 1000, waitTimeout: 80 });
  const release = await service.gate.acquire(new AbortController().signal);
  const queued = incompleteRequest(service.url);
  t.after(() => queued.request.destroy());
  await until(() => service.gate.waiters.length === 1);
  const denied = incompleteRequest(service.url);
  t.after(() => denied.request.destroy());
  assert.equal(await denied.response, 429, "queue-full response must not wait for a body");
  assert.equal(await queued.response, 503, "queue deadline must not wait for a body");
  release();
  assert.equal(service.gate.waiters.length, 0);
  const slow = incompleteRequest(service.url);
  t.after(() => slow.request.destroy());
  assert.equal(await slow.response, 408);
  await until(() => service.gate.active === 0);
});

test("queue cancellation and limit reductions do not leak permits", async () => {
  const gate = new SessionAdmission({ limit: 2, maxQueue: 2, waitTimeout: 1000 });
  const first = await gate.acquire(new AbortController().signal);
  const second = await gate.acquire(new AbortController().signal);
  gate.setLimit(1);
  const controller = new AbortController();
  const cancelled = gate.acquire(controller.signal);
  controller.abort();
  await assert.rejects(cancelled, error => error.status === 499);
  const waiting = gate.acquire(new AbortController().signal);
  first();
  assert.equal(gate.active, 1);
  assert.equal(gate.waiters.length, 1);
  second();
  const last = await waiting;
  assert.equal(gate.active, 1);
  last();
  last();
  assert.equal(gate.active, 0);
  gate.close();
});

test("deployment session cap bounds stored administrator limits", async t => {
  const service = await startService(t, { maxSessions: 30, sessionCap: 2 });
  assert.equal(service.gate.limit, 2);
  const response = await fetch(`${service.url}/v1/limit`, {
    method: "PUT", headers: { authorization: `Bearer ${token}` }, body: JSON.stringify({ maxSessions: 30 }),
  });
  assert.equal(response.status, 200);
  const applied = await response.json();
  assert.equal(applied.requestedLimit, 30);
  assert.equal(applied.limit, 2);
  assert.equal(applied.sessionCap, 2);
  const health = await (await fetch(`${service.url}/healthz`)).json();
  assert.equal(health.limit, 2);
  assert.equal(health.sessionCap, 2);
});

test("orphan sweeper removes only expired owned directories and preserves active runs and symlinks", async t => {
  const directory = await mkdtemp(join(tmpdir(), "agent-sweep-test-"));
  const manager = await new RunDirectories({ root: join(directory, "runs"), orphanTTL: 100 }).initialize();
  t.after(async () => { manager.close(); await rm(directory, { recursive: true, force: true }); });
  const active = await manager.create();
  const owner = { version: 1, parentPID: process.pid, childPID: 0, createdAt: Date.now() - 1000 };
  const mark = (path, value = owner) => writeFile(join(path, ".yingce-run.json"), JSON.stringify(value), { mode: 0o600 });
  await mark(active.path);
  for (const name of ["run-orphan", "run-live", "run-unknown", "run-linkedmarker"]) await mkdir(join(manager.root, name), { mode: 0o700 });
  await mark(join(manager.root, "run-orphan"));
  await mark(join(manager.root, "run-live"), { ...owner, childPID: process.pid });
  const outside = join(directory, "outside");
  await mkdir(outside, { mode: 0o700 });
  await mark(outside);
  await symlink(outside, join(manager.root, "run-symlink"));
  await symlink(join(outside, ".yingce-run.json"), join(manager.root, "run-linkedmarker", ".yingce-run.json"));
  await manager.sweep();
  const remaining = await readdir(manager.root);
  assert.ok(!remaining.includes("run-orphan"));
  for (const name of ["run-live", "run-unknown", "run-symlink", "run-linkedmarker"]) assert.ok(remaining.includes(name), name);
  await readFile(join(outside, ".yingce-run.json"));
  await readFile(join(active.path, ".yingce-run.json"));
  await active.cleanup();
});

test("runtime refuses missing or symlinked parent-owned directories", async t => {
  const directory = await mkdtemp(join(tmpdir(), "agent-directory-contract-"));
  t.after(() => rm(directory, { recursive: true, force: true }));
  const linked = join(directory, "linked");
  await symlink(directory, linked);
  for (const runDir of [undefined, linked]) {
    const child = spawn(process.execPath, [runtime], {
      env: { PATH: process.env.PATH, NODE_ENV: "production", PI_OFFLINE: "1", HOME: directory, ...(runDir ? { YINGCE_AGENT_RUN_DIR: runDir } : {}) },
      stdio: ["pipe", "pipe", "pipe"],
    });
    let output = "";
    child.stdout.on("data", chunk => { output += chunk; });
    child.stderr.resume();
    const exited = new Promise(resolve => child.once("close", resolve));
    const timeout = setTimeout(() => child.kill("SIGKILL"), 10000);
    child.stdin.end(JSON.stringify({ bridgeURL: "http://127.0.0.1:1", bridgeToken: "test", model: { id: "test" }, prompt: "test", runDir: directory }));
    const code = await exited;
    clearTimeout(timeout);
    assert.equal(code, 1);
    assert.match(output, /temporary directory/);
  }
});

test("grandchild holding inherited stdio FDs is killed after child exits or aborts", async t => {
  const directory = await mkdtemp(join(tmpdir(), "agent-grandchild-test-"));
  t.after(() => rm(directory, { recursive: true, force: true }));
  const fake = join(directory, "runtime.mjs");
  await writeFile(fake, `
import { spawn } from "node:child_process";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
process.stdin.resume();
const grand = spawn(process.execPath, ["-e", "setInterval(() => {}, 1000)"], { stdio: "inherit" });
writeFileSync(join(process.env.YINGCE_AGENT_RUN_DIR, "grandchild.pid"), String(grand.pid));
process.stdout.write(JSON.stringify({ event: "settled" }) + "\\n");
process.exit(0);
`);

  for (const mode of ["normal-exit", "abort"]) {
    await t.test(mode, async t => {
      const service = await startService(t, { runtimePath: fake, killGrace: 50 });
      const controller = new AbortController();
      const response = await fetch(`${service.url}/v1/runs`, {
        method: "POST",
        headers: { authorization: `Bearer ${token}`, "content-type": "application/json" },
        body: "{}",
        signal: controller.signal,
      });
      let grandPID = 0;
      await until(async () => {
        const [name] = await listRunDirs(service.directories.root);
        if (!name) return false;
        const pidText = await readFile(join(service.directories.root, name, "grandchild.pid"), "utf8").catch(() => "");
        if (!pidText) return false;
        grandPID = Number(pidText);
        return grandPID > 0;
      });
      if (mode === "abort") {
        // Give child a moment to exit while grandchild stays alive holding stdio.
        await new Promise(resolve => setTimeout(resolve, 40));
        controller.abort();
      }
      await response.text().catch(() => {});
      await until(async () => service.gate.active === 0 && (await listRunDirs(service.directories.root)).length === 0);
      await until(() => {
        try {
          process.kill(grandPID, 0);
          return false;
        } catch (error) {
          return error.code === "ESRCH";
        }
      });
    });
  }
});

test("healthz returns 503 when shutting down and default maxRunMs is 4200s", async t => {
  const prevMaxRun = process.env.YINGCE_AGENT_MAX_RUN_SECONDS;
  delete process.env.YINGCE_AGENT_MAX_RUN_SECONDS;
  t.after(() => {
    if (prevMaxRun !== undefined) process.env.YINGCE_AGENT_MAX_RUN_SECONDS = prevMaxRun;
  });
  const service = await startService(t);
  assert.equal(service.maxRunMs, 4200 * 1000);

  const okRes = await fetch(`${service.url}/healthz`);
  assert.equal(okRes.status, 200);
  const okBody = await okRes.json();
  assert.equal(okBody.ok, true);

  service.gate.close();
  const drainingRes = await fetch(`${service.url}/healthz`);
  assert.equal(drainingRes.status, 503);
  const drainingBody = await drainingRes.json();
  assert.equal(drainingBody.ok, false);
});

test("concurrent stderr output above 10 sessions does not trigger MaxListenersExceededWarning", async t => {
  const directory = await mkdtemp(join(tmpdir(), "agent-stderr-test-"));
  t.after(() => rm(directory, { recursive: true, force: true }));
  const fake = join(directory, "runtime.mjs");
  await writeFile(fake, `
process.stdin.resume();
process.stderr.write("stderr-line\\n");
setTimeout(() => {
  process.stdout.write(JSON.stringify({ event: "settled" }) + "\\n");
}, 80);
`);
  const service = await startService(t, { runtimePath: fake, maxSessions: 12, sessionCap: 16 });
  const warnings = [];
  const onWarning = warning => warnings.push(warning);
  process.on("warning", onWarning);
  t.after(() => process.off("warning", onWarning));

  const runs = Array.from({ length: 12 }, () =>
    fetch(`${service.url}/v1/runs`, {
      method: "POST",
      headers: { authorization: `Bearer ${token}`, "content-type": "application/json" },
      body: "{}",
    }).then(res => {
      assert.equal(res.status, 200);
      return res.text();
    }),
  );
  const outputs = await Promise.all(runs);
  for (const out of outputs) assert.match(out, /"settled"/);
  assert.equal(warnings.filter(w => w.name === "MaxListenersExceededWarning").length, 0);
});

test("bridgeURL validation rejects disallowed hosts, schemes, credentials and honors allowlist", async t => {
  for (const good of [
    "http://127.0.0.1:8080",
    "http://[::1]:8080",
    "http://localhost:8080",
    "http://backend:43210",
    "http://172.18.0.5:43210",
    "http://10.0.0.5:43210",
    "http://192.168.1.5:43210",
    "https://host.docker.internal:8443",
  ]) {
    assert.doesNotThrow(() => validateBridgeURL(good), `expected allowed: ${good}`);
  }

  const badURLs = [
    "http://169.254.169.254/latest/meta-data",
    "http://metadata.google.internal/computeMetadata/v1/",
    "http://[::ffff:169.254.169.254]/",
    "http://[fd00:ec2::254]/",
    "http://2852039166/",
    "http://100.100.100.200/latest/meta-data",
    "http://user:pass@127.0.0.1:8080",
    "file:///etc/passwd",
    "ftp://127.0.0.1:21",
    "http://example.com:8080",
    "http://0.0.0.0:8080",
    "http://[fe80::1]:8080",
  ];
  const service = await startService(t);
  for (const bad of badURLs) {
    const res = await fetch(`${service.url}/v1/runs`, {
      method: "POST",
      headers: { authorization: `Bearer ${token}`, "content-type": "application/json" },
      body: JSON.stringify({ bridgeURL: bad }),
    });
    assert.equal(res.status, 400, `expected HTTP 400 for ${bad}, got ${res.status}`);
  }

  const allowlistService = await startService(t, { allowedBridgeHosts: "bridge.corp.example" });
  const deniedDefault = await fetch(`${allowlistService.url}/v1/runs`, {
    method: "POST",
    headers: { authorization: `Bearer ${token}`, "content-type": "application/json" },
    body: JSON.stringify({ bridgeURL: "http://127.0.0.1:8080" }),
  });
  assert.equal(deniedDefault.status, 400);
  assert.doesNotThrow(() => validateBridgeURL("https://bridge.corp.example:8443", new Set(["bridge.corp.example"])));
});

test("agent-runtime aborts stalled /event bridge calls via bounded timeout and rejects non-http bridgeURL", async t => {
  const directory = await mkdtemp(join(tmpdir(), "agent-event-timeout-"));
  t.after(() => rm(directory, { recursive: true, force: true }));

  // 1. Non-http bridgeURL must be rejected before making any network request.
  {
    const child = spawn(process.execPath, [runtime], {
      env: { PATH: process.env.PATH, NODE_ENV: "production", PI_OFFLINE: "1", YINGCE_AGENT_RUN_DIR: directory, HOME: directory, TMPDIR: directory },
      stdio: ["pipe", "pipe", "pipe"],
    });
    let output = "";
    child.stdout.on("data", chunk => { output += chunk; });
    child.stderr.resume();
    const exited = new Promise(resolve => child.once("close", resolve));
    child.stdin.end(JSON.stringify({ bridgeURL: "file:///etc/passwd", bridgeToken: "test", model: { id: "test" }, prompt: "hi" }));
    const code = await exited;
    assert.equal(code, 1);
    assert.match(output, /bridgeURL scheme is not allowed/);
  }

  // 2. Stalled /event POST must abort via AbortSignal.timeout instead of hanging eventChain forever.
  {
    const runDir = await mkdtemp(join(tmpdir(), "agent-event-stall-"));
    t.after(() => rm(runDir, { recursive: true, force: true }));
    const bridge = createServer(async (req, res) => {
      for await (const chunk of req) {}
      if (req.url === "/model") {
        res.setHeader("content-type", "application/json");
        res.end(JSON.stringify({ text: "hello" }));
        return;
      }
      // Intentionally stall /event without sending headers or body.
    });
    await new Promise(resolve => bridge.listen(0, "127.0.0.1", resolve));
    t.after(async () => { bridge.closeAllConnections(); await new Promise(resolve => bridge.close(resolve)); });

    const child = spawn(process.execPath, [runtime], {
      env: {
        PATH: process.env.PATH, NODE_ENV: "production", PI_OFFLINE: "1",
        YINGCE_AGENT_RUN_DIR: runDir, HOME: runDir, TMPDIR: runDir,
        YINGCE_AGENT_EVENT_TIMEOUT_MS: "200",
      },
      stdio: ["pipe", "pipe", "pipe"],
    });
    let output = "";
    child.stdout.on("data", chunk => { output += chunk; });
    child.stderr.resume();
    const exited = new Promise(resolve => child.once("close", resolve));
    const watchdog = setTimeout(() => child.kill("SIGKILL"), 10000);
    child.stdin.end(JSON.stringify({
      bridgeURL: `http://127.0.0.1:${bridge.address().port}`,
      bridgeToken: "local-test",
      prompt: "test",
      systemPrompt: "test",
      tools: [],
      model: { id: "test-model", contextWindow: 8192, maxTokens: 1024 },
    }));
    const code = await exited;
    clearTimeout(watchdog);
    assert.equal(code, 1, output);
    assert.match(output, /"runtime_error"/);
    assert.match(output, /aborted|timed out|timeout/i);
  }
});

test("runtime rejects wildcard and modifier platform tool names before enabling SDK builtins", async t => {
  for (const badName of ["*", "+foo", "-bar", "bad name", "a?b"]) {
    const runDir = await mkdtemp(join(tmpdir(), "agent-bad-tool-"));
    t.after(() => rm(runDir, { recursive: true, force: true }));
    const child = spawn(process.execPath, [runtime], {
      env: {
        PATH: process.env.PATH, NODE_ENV: "production", PI_OFFLINE: "1",
        YINGCE_AGENT_RUN_DIR: runDir, HOME: runDir, TMPDIR: runDir,
      },
      stdio: ["pipe", "pipe", "pipe"],
    });
    let output = "";
    child.stdout.on("data", chunk => { output += chunk; });
    child.stderr.resume();
    const exited = new Promise(resolve => child.once("close", resolve));
    const watchdog = setTimeout(() => child.kill("SIGKILL"), 10000);
    child.stdin.end(JSON.stringify({
      bridgeURL: "http://127.0.0.1:9",
      bridgeToken: "local-test",
      prompt: "test",
      systemPrompt: "test",
      tools: [{ name: badName, description: "invalid tool", parameters: { type: "object", properties: {} } }],
      model: { id: "test-model", contextWindow: 8192, maxTokens: 1024 },
    }));
    const code = await exited;
    clearTimeout(watchdog);
    assert.equal(code, 1, `expected failure for tool name ${badName}: ${output}`);
    assert.match(output, /Invalid platform tool name/);
  }
});

test("agent-runtime dial-time IP validation rejects IMDS and link-local IPs while allowing local/private bridge hosts", async t => {
  const blockedIPs = [
    "169.254.169.254",
    "169.254.0.1",
    "169.254.255.254",
    "100.100.100.200",
    "fe80::1",
    "fe90::1234",
    "febf::ffff",
    "fe80::1%eth0",
    "::ffff:169.254.169.254",
    "::ffff:a9fe:a9fe",
    "::ffff:100.100.100.200",
    "::ffff:6464:64c8",
    "0:0:0:0:0:ffff:a9fe:a9fe",
    "fd00:ec2::254",
  ];
  for (const ip of blockedIPs) {
    assert.equal(isBlockedBridgeIP(ip), true, `expected blocked IP: ${ip}`);
  }

  const allowedIPs = [
    "127.0.0.1",
    "::1",
    "10.0.0.5",
    "172.18.0.5",
    "192.168.1.5",
    "::ffff:127.0.0.1",
    "::ffff:172.18.0.5",
    "fd00::1",
  ];
  for (const ip of allowedIPs) {
    assert.equal(isBlockedBridgeIP(ip), false, `expected allowed IP: ${ip}`);
  }

  // Literal blocked IPs rejected by validateBridgeURL before dialing.
  for (const badURL of [
    "http://169.254.169.254/latest/meta-data",
    "http://100.100.100.200/latest/meta-data",
    "http://[fe80::1]:8080/",
    "http://[::ffff:169.254.169.254]/",
    "http://[::ffff:100.100.100.200]/",
  ]) {
    assert.throws(() => validateRuntimeBridgeURL(badURL), /bridge IP is not allowed/i, badURL);
  }
  assert.doesNotThrow(() => validateRuntimeBridgeURL("http://127.0.0.1:8080/bridge"));
  assert.doesNotThrow(() => validateRuntimeBridgeURL("http://[::1]:8080/bridge"));
  assert.doesNotThrow(() => validateRuntimeBridgeURL("http://172.18.0.5:8080/bridge"));

  // Dial-time lookup rejects DNS rebinding to blocked IPs (single and all:true modes).
  for (const ip of ["169.254.169.254", "100.100.100.200", "fe80::1", "::ffff:169.254.169.254", "::ffff:100.100.100.200"]) {
    const family = ip.includes(":") ? 6 : 4;
    const singleLookup = createSafeBridgeLookup((_host, _opts, cb) => cb(null, ip, family));
    await assert.rejects(
      new Promise((resolve, reject) => singleLookup("rebind.internal", {}, (err, addr) => (err ? reject(err) : resolve(addr)))),
      /bridge IP is not allowed/i,
    );
    const multiLookup = createSafeBridgeLookup((_host, _opts, cb) => cb(null, [{ address: "127.0.0.1", family: 4 }, { address: ip, family }]));
    await assert.rejects(
      new Promise((resolve, reject) => multiLookup("rebind.internal", { all: true }, (err, list) => (err ? reject(err) : resolve(list)))),
      /bridge IP is not allowed/i,
    );
  }

  // Dial-time lookup via undici Agent rejects rebinding to IMDS and allows 127.0.0.1.
  const bridge = createServer((_req, res) => {
    res.setHeader("content-type", "application/json");
    res.end(JSON.stringify({ ok: true }));
  });
  await new Promise(resolve => bridge.listen(0, "127.0.0.1", resolve));
  t.after(async () => { bridge.closeAllConnections(); await new Promise(resolve => bridge.close(resolve)); });

  const allowedDispatcher = createBridgeDispatcher((_host, opts, cb) => {
    if (opts?.all) cb(null, [{ address: "127.0.0.1", family: 4 }]);
    else cb(null, "127.0.0.1", 4);
  });
  const blockedDispatcher = createBridgeDispatcher((_host, opts, cb) => {
    if (opts?.all) cb(null, [{ address: "169.254.169.254", family: 4 }]);
    else cb(null, "169.254.169.254", 4);
  });
  t.after(async () => {
    await allowedDispatcher.close();
    await blockedDispatcher.close();
  });

  const okRes = await fetch(`http://backend.internal:${bridge.address().port}/ping`, { dispatcher: allowedDispatcher });
  assert.equal(okRes.status, 200);
  await assert.rejects(
    fetch(`http://imds.internal:${bridge.address().port}/latest/meta-data`, { dispatcher: blockedDispatcher }),
    error => /bridge IP is not allowed/i.test(error?.cause?.message || error?.message || ""),
  );

  // Spawned agent-runtime rejects literal IMDS bridgeURL cleanly via runtime_error.
  const runDir = await mkdtemp(join(tmpdir(), "agent-imds-block-"));
  t.after(() => rm(runDir, { recursive: true, force: true }));
  const child = spawn(process.execPath, [runtime], {
    env: { PATH: process.env.PATH, NODE_ENV: "production", PI_OFFLINE: "1", YINGCE_AGENT_RUN_DIR: runDir, HOME: runDir, TMPDIR: runDir },
    stdio: ["pipe", "pipe", "pipe"],
  });
  let output = "";
  child.stdout.on("data", chunk => { output += chunk; });
  child.stderr.resume();
  const exited = new Promise(resolve => child.once("close", resolve));
  child.stdin.end(JSON.stringify({ bridgeURL: "http://169.254.169.254/latest/meta-data", bridgeToken: "test", model: { id: "test" }, prompt: "hi" }));
  assert.equal(await exited, 1);
  assert.match(output, /bridge IP is not allowed/i);
});

test("mid-run session_snapshot persists before assistant message_end and fatal /tool bridge errors abort without re-calling /model", async t => {
  // 1. Verify session_snapshot is sent strictly before assistant message_end on normal turns.
  const events1 = [];
  let modelCalls1 = 0;
  const server1 = createServer(async (req, res) => {
    let raw = "";
    for await (const chunk of req) raw += chunk;
    const payload = JSON.parse(raw);
    res.setHeader("content-type", "application/json");
    if (req.url === "/model") {
      modelCalls1 += 1;
      res.end(JSON.stringify({ text: "Final answer." }));
      return;
    }
    events1.push(payload);
    res.end(JSON.stringify({ ok: true }));
  });
  await new Promise(resolve => server1.listen(0, "127.0.0.1", resolve));
  t.after(async () => { server1.closeAllConnections(); await new Promise(resolve => server1.close(resolve)); });

  const runDir1 = await mkdtemp(join(tmpdir(), "agent-snap-order-"));
  t.after(() => rm(runDir1, { recursive: true, force: true }));
  const child1 = spawn(process.execPath, [runtime], {
    env: { PATH: process.env.PATH, NODE_ENV: "production", PI_OFFLINE: "1", YINGCE_AGENT_RUN_DIR: runDir1, HOME: runDir1, TMPDIR: runDir1 },
    stdio: ["pipe", "pipe", "pipe"],
  });
  let out1 = "";
  let err1 = "";
  child1.stdout.on("data", chunk => { out1 += chunk; });
  child1.stderr.on("data", chunk => { err1 += chunk; });
  const exit1 = new Promise(resolve => child1.once("close", resolve));
  child1.stdin.end(JSON.stringify({
    bridgeURL: `http://127.0.0.1:${server1.address().port}`,
    bridgeToken: "test",
    prompt: "Say hello",
    systemPrompt: "Test",
    model: { id: "test-model", contextWindow: 8192, maxTokens: 1024 },
    tools: [],
  }));
  assert.equal(await exit1, 0, err1 || out1);
  assert.equal(modelCalls1, 1);
  const msgEndIdx = events1.findIndex(e => e.type === "message_end");
  assert.ok(msgEndIdx > 0, `expected message_end after session_snapshot, got events: ${events1.map(e => e.type).join(",")}`);
  const snapshotsBeforeEnd = events1.slice(0, msgEndIdx).filter(e => e.type === "session_snapshot");
  assert.ok(snapshotsBeforeEnd.length >= 1, "session_snapshot must be persisted before assistant message_end");
  const combinedBeforeEnd = snapshotsBeforeEnd.map(e => e.sessionJSONL || e.sessionJSONLDelta || "").join("");
  assert.match(combinedBeforeEnd, /Final answer\./, "snapshot before message_end must already contain the assistant reply");

  // 2. Verify a fatal non-2xx /tool bridge error aborts the run without invoking /model again.
  let modelCalls2 = 0;
  let toolCalls2 = 0;
  const server2 = createServer(async (req, res) => {
    let raw = "";
    for await (const chunk of req) raw += chunk;
    res.setHeader("content-type", "application/json");
    if (req.url === "/model") {
      modelCalls2 += 1;
      res.end(JSON.stringify({
        toolCalls: [
          { id: "call-1", name: "read_feedback", arguments: {} },
          { id: "call-2", name: "read_feedback", arguments: {} },
        ],
      }));
      return;
    }
    if (req.url === "/tool") {
      toolCalls2 += 1;
      res.statusCode = 500;
      res.end(JSON.stringify({ error: "database connection lost" }));
      return;
    }
    res.end(JSON.stringify({ ok: true }));
  });
  await new Promise(resolve => server2.listen(0, "127.0.0.1", resolve));
  t.after(async () => { server2.closeAllConnections(); await new Promise(resolve => server2.close(resolve)); });

  const runDir2 = await mkdtemp(join(tmpdir(), "agent-tool-fatal-"));
  t.after(() => rm(runDir2, { recursive: true, force: true }));
  const child2 = spawn(process.execPath, [runtime], {
    env: { PATH: process.env.PATH, NODE_ENV: "production", PI_OFFLINE: "1", YINGCE_AGENT_RUN_DIR: runDir2, HOME: runDir2, TMPDIR: runDir2 },
    stdio: ["pipe", "pipe", "pipe"],
  });
  let out2 = "";
  child2.stdout.on("data", chunk => { out2 += chunk; });
  child2.stderr.resume();
  const exit2 = new Promise(resolve => child2.once("close", resolve));
  child2.stdin.end(JSON.stringify({
    bridgeURL: `http://127.0.0.1:${server2.address().port}`,
    bridgeToken: "test",
    prompt: "Run tools",
    systemPrompt: "Test",
    model: { id: "test-model", contextWindow: 8192, maxTokens: 1024 },
    tools: [{ name: "read_feedback", executionMode: "sequential", description: "Read feedback", parameters: { type: "object", properties: {} } }],
  }));
  assert.equal(await exit2, 1, `expected non-zero exit on fatal /tool bridge error, stdout=${out2}`);
  assert.equal(modelCalls2, 1, "runtime must NOT bill a second /model call after fatal /tool bridge error");
  assert.equal(toolCalls2, 1, "runtime must NOT dispatch subsequent tool calls in batch after fatal /tool bridge error");
  assert.match(out2, /"event":"runtime_error"/);
  assert.match(out2, /database connection lost/);
});
