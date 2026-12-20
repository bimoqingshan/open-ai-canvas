import { spawn } from "node:child_process";
import { timingSafeEqual } from "node:crypto";
import { createServer } from "node:http";
import { BlockList, isIP } from "node:net";
import { dirname } from "node:path";
import { fileURLToPath } from "node:url";
import { RunDirectories } from "./run-directories.mjs";
import { AdmissionError, SessionAdmission } from "./session-admission.mjs";

function positiveInt(raw, fallback, max) {
  const parsed = Number(raw);
  if (!Number.isInteger(parsed) || parsed < 1) return fallback;
  return Math.min(parsed, max);
}

function normalizeHostToken(raw) {
  let host = String(raw ?? "").trim().toLowerCase();
  if (host.startsWith("[") && host.endsWith("]")) host = host.slice(1, -1);
  return host.replace(/\.+$/, "");
}

export function parseAllowedBridgeHosts(raw) {
  if (raw == null) return undefined;
  const invalid = () => { throw new Error("Invalid YINGCE_AGENT_ALLOWED_BRIDGE_HOSTS entry"); };
  const list = Array.isArray(raw) ? raw : String(raw ?? "").split(",");
  if (!list.length) invalid();
  const exactHosts = new Set();
  const wildcardSuffixes = [];
  const blockList = new BlockList();
  let hasCIDR = false;
  for (const entry of list) {
    const normalized = normalizeHostToken(entry);
    if (!normalized) invalid();
    if (normalized.includes("/")) {
      const slashIdx = normalized.indexOf("/");
      const addr = normalized.slice(0, slashIdx).trim();
      const bits = normalized.slice(slashIdx + 1).trim();
      if (!/^\d+$/.test(bits)) invalid();
      const prefix = Number(bits);
      const ipVersion = isIP(addr);
      if (ipVersion === 4 && Number.isInteger(prefix) && prefix >= 0 && prefix <= 32) {
        blockList.addSubnet(addr, prefix, "ipv4");
        hasCIDR = true;
      } else if (ipVersion === 6 && Number.isInteger(prefix) && prefix >= 0 && prefix <= 128) {
        blockList.addSubnet(addr, prefix, "ipv6");
        hasCIDR = true;
      } else invalid();
      continue;
    }
    const hostname = normalized.replace(/^\*\./, "");
    if (!isIP(normalized) && (hostname.length > 253 || !hostname.split(".").every(label => /^[a-z0-9_](?:[a-z0-9_-]{0,61}[a-z0-9_])?$/.test(label)))) invalid();
    if (normalized.startsWith("*.")) {
      const suffix = normalized.slice(1); // includes leading dot, e.g. ".internal"
      if (suffix.length > 1) wildcardSuffixes.push(suffix);
      continue;
    }
    exactHosts.add(normalized);
  }
  return {
    size: exactHosts.size + wildcardSuffixes.length + (hasCIDR ? 1 : 0),
    exactHosts,
    wildcardSuffixes,
    blockList,
    hasCIDR,
  };
}

function isIMDSv4Octets(parts) {
  if (parts.length !== 4) return false;
  const [a, b, c, d] = parts;
  // 169.254.0.0/16 (AWS/GCP/Azure link-local & IMDS) + 100.100.100.200 (Alibaba Cloud IMDS)
  return (a === 169 && b === 254) || (a === 100 && b === 100 && c === 100 && d === 200);
}

function isIMDSOrLinkLocalIP(host) {
  const ipVersion = isIP(host);
  if (ipVersion === 4) {
    const parts = host.split(".").map(Number);
    return isIMDSv4Octets(parts);
  }
  if (ipVersion === 6) {
    const mapped = extractIPv4FromMappedIPv6(host);
    if (mapped && isIMDSv4Octets(mapped)) return true;
    const lower = host.toLowerCase();
    if (lower === "fd00:ec2::254") {
      return true;
    }
    // RFC 4291 IPv6 link-local unicast is fe80::/10 (fe80:: through febf::).
    const first = lower.split(":")[0];
    if (/^[0-9a-f]{1,4}$/.test(first)) {
      const value = parseInt(first, 16);
      if ((value & 0xffc0) === 0xfe80) {
        return true;
      }
    }
  }
  return false;
}

function isCloudMetadataHost(host) {
  return (
    host === "metadata" ||
    host === "instance-data" ||
    host === "metadata.google.internal" ||
    host === "metadata.goog" ||
    host.endsWith(".metadata.google.internal") ||
    host.endsWith(".google.internal") ||
    host.startsWith("metadata.") ||
    host.includes(".metadata.")
  );
}

function isHostInAllowedList(host, allowed) {
  if (isIMDSOrLinkLocalIP(host) || isCloudMetadataHost(host)) return false;
  if (allowed instanceof Set) return allowed.has(host);
  if (allowed.exactHosts.has(host)) return true;
  for (const suffix of allowed.wildcardSuffixes) {
    if (host.endsWith(suffix)) return true;
  }
  if (allowed.hasCIDR) {
    const ipVersion = isIP(host);
    if (ipVersion === 4 && allowed.blockList.check(host, "ipv4")) return true;
    if (ipVersion === 6) {
      const mapped = extractIPv4FromMappedIPv6(host);
      if (mapped && allowed.blockList.check(mapped.join("."), "ipv4")) return true;
      if (allowed.blockList.check(host, "ipv6")) return true;
    }
  }
  return false;
}

function isAllowedPrivateIPv4(octets) {
  const [a, b] = octets;
  if (a === 127) return true; // 127.0.0.0/8 loopback
  if (a === 10) return true; // 10.0.0.0/8 RFC1918
  if (a === 172 && b >= 16 && b <= 31) return true; // 172.16.0.0/12 RFC1918
  if (a === 192 && b === 168) return true; // 192.168.0.0/16 RFC1918
  return false; // Rejects 169.254.0.0/16 (IMDS), 100.64.0.0/10, 0.0.0.0/8, and public IPs.
}

function extractIPv4FromMappedIPv6(host) {
  const lower = host.toLowerCase();
  const hexMatch = /^(?:0*:){0,5}:?ffff:([0-9a-f]{1,4}):([0-9a-f]{1,4})$/.exec(lower);
  if (hexMatch) {
    const hi = parseInt(hexMatch[1], 16);
    const lo = parseInt(hexMatch[2], 16);
    return [(hi >> 8) & 0xff, hi & 0xff, (lo >> 8) & 0xff, lo & 0xff];
  }
  const dottedMatch = /^(?:0*:){0,5}:?ffff:(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(lower);
  if (dottedMatch) {
    return dottedMatch.slice(1).map(Number);
  }
  return null;
}

function isAllowedDefaultBridgeHost(host) {
  if (!host) return false;
  const ipVersion = isIP(host);
  if (ipVersion === 4) {
    const parts = host.split(".").map(Number);
    return parts.length === 4 && isAllowedPrivateIPv4(parts);
  }
  if (ipVersion === 6) {
    const mapped = extractIPv4FromMappedIPv6(host);
    if (mapped) return isAllowedPrivateIPv4(mapped);
    if (host === "::1" || host === "0:0:0:0:0:0:0:1") return true;
    // Block AWS IPv6 IMDS explicitly even though fc00::/7 ULA is otherwise private.
    if (host === "fd00:ec2::254") return false;
    const first = host.split(":")[0];
    if (/^[0-9a-f]{1,4}$/.test(first)) {
      const value = parseInt(first, 16);
      if (value >= 0xfc00 && value <= 0xfdff) return true;
    }
    return false;
  }
  if (isCloudMetadataHost(host)) {
    return false;
  }
  if (host === "localhost" || host.endsWith(".localhost")) return true;
  if (
    host === "host.docker.internal" ||
    host === "gateway.docker.internal" ||
    host.endsWith(".docker.internal") ||
    host.endsWith(".svc.cluster.local") ||
    host.endsWith(".cluster.local") ||
    host.endsWith(".svc") ||
    host.endsWith(".local")
  ) {
    return true;
  }
  // Single-label Docker Compose / internal container network service hostnames (e.g. "backend").
  return !host.includes(".") && /^[a-z0-9](?:[a-z0-9_-]{0,61}[a-z0-9])?$/.test(host);
}

export function validateBridgeURL(rawURL, allowedBridgeHosts) {
  if (typeof rawURL !== "string" || !rawURL.trim()) {
    throw new AdmissionError(400, "bridgeURL must be a non-empty URL");
  }
  let parsed;
  try {
    parsed = new URL(rawURL);
  } catch {
    throw new AdmissionError(400, "bridgeURL is invalid");
  }
  if (parsed.protocol !== "http:" && parsed.protocol !== "https:") {
    throw new AdmissionError(400, "bridgeURL must use http or https");
  }
  if (parsed.username !== "" || parsed.password !== "") {
    throw new AdmissionError(400, "bridgeURL must not include credentials");
  }
  const host = normalizeHostToken(parsed.hostname);
  if (!host) {
    throw new AdmissionError(400, "bridgeURL host is empty");
  }
  if (allowedBridgeHosts) {
    if (!isHostInAllowedList(host, allowedBridgeHosts)) {
      throw new AdmissionError(400, `bridgeURL host is not in allowed list: ${host}`);
    }
    return;
  }
  if (!isAllowedDefaultBridgeHost(host)) {
    throw new AdmissionError(400, `bridgeURL host is not allowed: ${host}`);
  }
}

// Validate JSON syntax and bridgeURL in a short-lived lexical scope so the parsed
// JS object graph can be GC'd immediately before spawning the child runtime.
function validateRunRequestBody(body, allowedBridgeHosts) {
  let hasBridgeURL = false;
  let bridgeURL;
  {
    const parsed = JSON.parse(body.toString("utf8"));
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
      throw new AdmissionError(400, "Agent request must be a JSON object");
    }
    if (Object.prototype.hasOwnProperty.call(parsed, "bridgeURL")) {
      hasBridgeURL = true;
      bridgeURL = parsed.bridgeURL;
    }
  }
  if (hasBridgeURL) {
    validateBridgeURL(bridgeURL, allowedBridgeHosts);
  }
}

function readBody(request, limit, timeout, signal) {
  return new Promise((resolve, reject) => {
    const chunks = [];
    let size = 0;
    const finish = (error, body) => {
      clearTimeout(timer);
      request.off("data", data);
      request.off("end", end);
      request.off("error", failed);
      signal.removeEventListener("abort", abort);
      request.pause();
      if (error) reject(error);
      else resolve(body);
    };
    const data = chunk => {
      size += chunk.length;
      if (size > limit) finish(new AdmissionError(413, "Agent request body too large"));
      else chunks.push(chunk);
    };
    const end = () => finish(null, Buffer.concat(chunks));
    const failed = error => finish(error);
    const abort = () => finish(new AdmissionError(499, "Agent request cancelled"));
    const timer = setTimeout(() => finish(new AdmissionError(408, "Agent request body timed out")), timeout);
    if (signal.aborted) return abort();
    signal.addEventListener("abort", abort, { once: true });
    request.on("data", data);
    request.once("end", end);
    request.once("error", failed);
    request.resume();
  });
}

function streamBodyToChild(request, stdin, limit, timeout, signal) {
  return new Promise((resolve, reject) => {
    let size = 0;
    let settled = false;
    let requestEnded = false;
    let pausedForBackpressure = false;
    const finish = error => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      request.off("data", onData);
      request.off("end", onEnd);
      request.off("error", onRequestError);
      request.off("aborted", onAbort);
      stdin.off("drain", onStdinDrain);
      stdin.off("error", onStdinError);
      stdin.off("close", onStdinClose);
      signal.removeEventListener("abort", onAbort);
      request.pause();
      if (error) reject(error);
      else resolve({ requestEnded });
    };
    const onStdinDrain = () => {
      if (settled || !pausedForBackpressure) return;
      pausedForBackpressure = false;
      request.resume();
    };
    const onStdinError = error => {
      // Child closing stdin early after writing runtime_error should surface child stdout/exit, not fail the upload.
      if (error?.code === "EPIPE" || error?.code === "ERR_STREAM_DESTROYED") {
        finish(null);
        return;
      }
      finish(error);
    };
    const onStdinClose = () => {
      finish(null);
    };
    const onData = chunk => {
      size += chunk.length;
      if (size > limit) {
        finish(new AdmissionError(413, "Agent request body too large"));
        return;
      }
      if (!stdin.destroyed && stdin.writable) {
        if (!stdin.write(chunk)) {
          pausedForBackpressure = true;
          request.pause();
        }
      }
    };
    const onEnd = () => {
      requestEnded = true;
      if (!stdin.destroyed && stdin.writable) stdin.end();
      finish(null);
    };
    const onRequestError = error => finish(error);
    const onAbort = () => finish(new AdmissionError(499, "Agent request cancelled"));
    const timer = setTimeout(() => finish(new AdmissionError(408, "Agent request body timed out")), timeout);
    if (signal.aborted) {
      onAbort();
      return;
    }
    if (stdin.destroyed || !stdin.writable) {
      finish(null);
      return;
    }
    signal.addEventListener("abort", onAbort, { once: true });
    stdin.on("drain", onStdinDrain);
    stdin.on("error", onStdinError);
    stdin.once("close", onStdinClose);
    request.on("data", onData);
    request.once("end", onEnd);
    request.once("error", onRequestError);
    request.once("aborted", onAbort);
    request.resume();
  });
}

function sendError(response, error) {
  if (response.destroyed || response.writableEnded) return;
  if (response.headersSent) {
    response.end(`${JSON.stringify({ event: "runtime_error", message: error.message })}\n`);
    return;
  }
  response.writeHead(error.status || 500, {
    "content-type": "application/json",
    connection: "close",
    ...(error.status === 429 || error.status === 503 ? { "retry-after": "5" } : {}),
  });
  response.end(JSON.stringify({ error: error.message }));
}

export function shouldSignalProcessGroup({ child, childExited, exitSettled }) {
  if (!child || !child.pid || exitSettled) return false;
  if (!childExited) return true;
  // Once libuv has reaped child.pid (childExited === true), the OS can reuse the PID.
  // Only signal -child.pid post-exit if a grandchild is demonstrably holding stdout or stderr open.
  const stdoutOpen = Boolean(child.stdout && !child.stdout.readableEnded && !child.stdout.destroyed && !child.stdout.closed);
  const stderrOpen = Boolean(child.stderr && !child.stderr.readableEnded && !child.stderr.destroyed && !child.stderr.closed);
  return stdoutOpen || stderrOpen;
}

export async function createAgentServer(options = {}) {
  const serviceToken = String(options.token ?? options.serviceToken ?? process.env.YINGCE_AGENT_TOKEN ?? "").trim();
  if (serviceToken.length < 32) throw new Error("YINGCE_AGENT_TOKEN must contain at least 32 characters");
  const runtimePath = options.runtimePath ?? process.env.YINGCE_AGENT_RUNTIME ?? "/app/agent-runtime/agent-runtime.mjs";
  const memoryMB = positiveInt(options.memoryMB ?? process.env.NODE_MAX_OLD_SPACE_SIZE, 512, 8192);
  const sessionCap = Number(options.sessionCap ?? process.env.YINGCE_AGENT_SESSION_CAP ?? 64);
  if (!Number.isInteger(sessionCap) || sessionCap < 1 || sessionCap > 64) throw new Error("YINGCE_AGENT_SESSION_CAP must be an integer from 1 to 64");
  const bodyTimeout = options.bodyTimeout ?? positiveInt(process.env.YINGCE_AGENT_BODY_TIMEOUT_SECONDS, 30, 300) * 1000;
  const killGrace = options.killGrace ?? positiveInt(process.env.YINGCE_AGENT_KILL_GRACE_SECONDS, 5, 60) * 1000;
  const maxRunMs = options.maxRunMs ?? positiveInt(process.env.YINGCE_AGENT_MAX_RUN_SECONDS, 4200, 7200) * 1000;
  const directories = await new RunDirectories({
    root: options.tempRoot,
    orphanTTL: options.orphanTTL ?? positiveInt(process.env.YINGCE_AGENT_ORPHAN_TTL_SECONDS, 86400, 604800) * 1000,
    maxRunMs,
  }).initialize();
  const gate = new SessionAdmission({
    limit: Math.min(positiveInt(options.maxSessions ?? process.env.MAX_CONCURRENT_SESSIONS, 5, 64), sessionCap),
    maxQueue: positiveInt(options.maxQueue ?? process.env.YINGCE_AGENT_MAX_QUEUE, 64, 1024),
    waitTimeout: options.waitTimeout ?? positiveInt(process.env.YINGCE_AGENT_QUEUE_TIMEOUT_SECONDS, 60, 600) * 1000,
  });
  const allowedBridgeHosts = parseAllowedBridgeHosts(options.allowedBridgeHosts ?? process.env.YINGCE_AGENT_ALLOWED_BRIDGE_HOSTS);
  const requests = new Set();
  const cleanups = new Set();
  const authorized = request => {
    const actual = Buffer.from(request.headers.authorization || "");
    const expected = Buffer.from(`Bearer ${serviceToken}`);
    return actual.length === expected.length && timingSafeEqual(actual, expected);
  };

  async function execute(input, response, signal) {
    if (signal.aborted) throw new AdmissionError(499, "Agent request cancelled");
    const directory = await directories.create();
    if (signal.aborted) {
      await directory.cleanup();
      throw new AdmissionError(499, "Agent request cancelled");
    }
    let child;
    let killTimer;
    let exitGraceTimer;
    let runTimer;
    let exited;
    let exitSettled = false;
    let childExited = false;
    let onStderrData;
    const canSignalProcessGroup = () => shouldSignalProcessGroup({ child, childExited, exitSettled });
    const killProcessGroup = sig => {
      if (!canSignalProcessGroup()) return;
      try {
        process.kill(-child.pid, sig);
      } catch {
        if (!childExited) {
          try {
            child.kill(sig);
          } catch {
            // Process already exited.
          }
        }
      }
    };
    const terminateProcessGroup = () => {
      if (!canSignalProcessGroup()) return;
      killProcessGroup("SIGTERM");
      killTimer ||= setTimeout(() => {
        if (canSignalProcessGroup()) killProcessGroup("SIGKILL");
      }, childExited ? Math.min(killGrace, 1000) : killGrace);
      killTimer.unref();
    };
    try {
      if (signal.aborted) throw new AdmissionError(499, "Agent request cancelled");
      const env = {
        PATH: process.env.PATH || "", NODE_ENV: "production", PI_OFFLINE: "1",
        UV_THREADPOOL_SIZE: "2",
        YINGCE_AGENT_RUN_DIR: directory.path,
        HOME: directory.path, TMPDIR: directory.path,
        ...(process.env.YINGCE_AGENT_EVENT_TIMEOUT_MS ? { YINGCE_AGENT_EVENT_TIMEOUT_MS: process.env.YINGCE_AGENT_EVENT_TIMEOUT_MS } : {}),
      };
      if (input.bridgeURL) env.YINGCE_AGENT_BRIDGE_URL = input.bridgeURL;
      child = spawn(process.execPath, [`--max-old-space-size=${memoryMB}`, "--v8-pool-size=2", runtimePath], {
        cwd: dirname(runtimePath),
        detached: true,
        env,
        stdio: ["pipe", "pipe", "pipe"],
      });
      let heartbeatTimer;
      const maxStdoutLineBytes = 4 * 1024 * 1024;
      const maxPendingStdoutLines = 64;
      const maxPendingStdoutBytes = 4 * 1024 * 1024;
      const stdoutLineChunks = [];
      let stdoutLineBytes = 0;
      let onStdoutData;
      let onStdoutEnd;
      let onResponseDrain;
      const pendingStdoutLines = [];
      let pendingStdoutBytes = 0;
      const stop = () => {
        // A disconnected slow client must not leave stdout paused and delay close/cleanup.
        if (onResponseDrain) response.off("drain", onResponseDrain);
        if (onStdoutData) child.stdout.off("data", onStdoutData);
        if (onStdoutEnd) child.stdout.off("end", onStdoutEnd);
        stdoutLineChunks.length = 0;
        stdoutLineBytes = 0;
        pendingStdoutLines.length = 0;
        pendingStdoutBytes = 0;
        child.stdout.resume();
        child.stderr.resume();
        // Always signal the process group until 'close' settles—even if child.exitCode is
        // already set—so grandchildren holding inherited stdio FDs cannot leak slots.
        terminateProcessGroup();
      };
      signal.addEventListener("abort", stop, { once: true });
      runTimer = setTimeout(() => {
        childError ||= new Error(`Agent runtime exceeded maximum duration (${Math.round(maxRunMs / 1000)}s)`);
        stop();
      }, maxRunMs);
      runTimer.unref();
      let childError;
      let sawRuntimeError = false;
      const recordRuntimeErrorFromLine = line => {
        if (!line) return;
        try {
          const parsed = JSON.parse(line);
          if (parsed?.event === "runtime_error" || parsed?.event === "bridge_error") {
            sawRuntimeError = true;
          }
        } catch {
          // Ignore malformed or non-JSON diagnostic lines.
        }
      };
      exited = new Promise(resolve => {
        const finish = value => {
          if (exitSettled) return;
          exitSettled = true;
          clearTimeout(exitGraceTimer);
          clearTimeout(killTimer);
          resolve(value);
        };
        child.once("close", (code, exitSignal) => finish({ code, exitSignal }));
        // spawn 失败（如 EAGAIN/ENOENT）时 close 可能永不触发，必须同时监听 error 防止槽位永久泄漏和退出死锁。
        child.once("error", error => {
          childError = error;
          finish({ code: null, exitSignal: null });
        });
      });
      let responseHeadersSent = false;
      let onPostExitDrain = null;
      let schedulePostExitClose = null;
      child.once("exit", () => {
        childExited = true;
        if (exitSettled || !child.pid) return;
        // If stdout is paused due to downstream backpressure, wait for 'drain' only when
        // response headers are already sent (otherwise ensureHeadersSent triggers it).
        if (schedulePostExitClose) {
          if (child.stdout.isPaused()) {
            if (responseHeadersSent && onPostExitDrain) {
              response.once("drain", onPostExitDrain);
            }
          } else {
            schedulePostExitClose();
          }
        }
      });
      // 子进程在写出 runtime_error 后提前关闭 stdin/退出时，向 stdin 写入大请求体会触发 EPIPE；
      // 忽略 EPIPE/ERR_STREAM_DESTROYED，交由 stdout 排空与 exit 状态决定最终错误，避免覆盖结构化 runtime_error。
      child.stdin.on("error", error => {
        if (error?.code === "EPIPE" || error?.code === "ERR_STREAM_DESTROYED") return;
        childError ||= error;
        stop();
      });
      try {
        if (child.pid) await directory.childStarted(child.pid);
        if (signal.aborted) {
          stop();
          await exited;
          throw new AdmissionError(499, "Agent request cancelled");
        }
        let closeAfterResponse = false;
        let drainingEarlyExit = false;
        schedulePostExitClose = () => {
          if (exitSettled || child.stdout.isPaused() || !canSignalProcessGroup()) return;
          clearTimeout(exitGraceTimer);
          exitGraceTimer = setTimeout(() => {
            if (!exitSettled && !child.stdout.isPaused() && canSignalProcessGroup()) {
              child.stderr.resume();
              terminateProcessGroup();
            }
          }, Math.min(killGrace, 1000));
          exitGraceTimer.unref();
        };
        onPostExitDrain = () => {
          if (!signal.aborted) child.stdout.resume();
          schedulePostExitClose();
        };
        if (childExited && !exitSettled) {
          if (child.stdout.isPaused()) {
            if (responseHeadersSent && onPostExitDrain) {
              response.once("drain", onPostExitDrain);
            }
          } else {
            schedulePostExitClose();
          }
        }
        const ensureHeadersSent = () => {
          if (responseHeadersSent || response.destroyed) return;
          responseHeadersSent = true;
          response.writeHead(200, {
            "content-type": "application/x-ndjson",
            ...(closeAfterResponse ? { connection: "close" } : {}),
          });
          response.flushHeaders();
          let canWriteMore = true;
          while (pendingStdoutLines.length > 0) {
            const pending = pendingStdoutLines.shift();
            pendingStdoutBytes = Math.max(0, pendingStdoutBytes - Buffer.byteLength(pending, "utf8"));
            if (!response.destroyed && !response.writableEnded) {
              try {
                if (!response.write(`${pending}\n`)) {
                  canWriteMore = false;
                }
              } catch {
                // Ignore socket write failure; close listener triggers cleanup.
              }
            }
          }
          if (canWriteMore && !signal.aborted) {
            child.stdout.resume();
            if (childExited) {
              schedulePostExitClose();
            }
          } else if (!canWriteMore) {
            child.stdout.pause();
            if (childExited && onPostExitDrain) {
              response.once("drain", onPostExitDrain);
            }
          }
        };
        if (!input.stream && child.pid && !childError) {
          ensureHeadersSent();
        }
        const writeNDJSONLine = line => {
          if (!responseHeadersSent) {
            const lineBytes = Buffer.byteLength(line, "utf8");
            if (pendingStdoutBytes + lineBytes > maxPendingStdoutBytes * 2) {
              if (drainingEarlyExit && !childError) {
                ensureHeadersSent();
                if (response.destroyed || response.writableEnded) return true;
                try {
                  return response.write(`${line}\n`);
                } catch {
                  return true;
                }
              }
              childError ||= new Error("Agent runtime pre-header stdout exceeded limit");
              stop();
              return false;
            }
            pendingStdoutLines.push(line);
            pendingStdoutBytes += lineBytes;
            return pendingStdoutLines.length < maxPendingStdoutLines && pendingStdoutBytes < maxPendingStdoutBytes;
          }
          if (response.destroyed || response.writableEnded) return true;
          try {
            return response.write(`${line}\n`);
          } catch {
            return true;
          }
        };
        // 按完整 NDJSON 行边界转发 child.stdout，再交错写入心跳帧，杜绝大 JSON 跨 chunk 时被心跳插断破坏解析。
        child.stdout.setEncoding("utf8");
        onResponseDrain = () => { child.stdout.resume(); };
        response.on("drain", onResponseDrain);
        const flushTrailingStdoutLine = () => {
          if (!stdoutLineChunks.length) return;
          const trailing = stdoutLineChunks.join("").trim();
          stdoutLineChunks.length = 0;
          stdoutLineBytes = 0;
          if (trailing) {
            recordRuntimeErrorFromLine(trailing);
            writeNDJSONLine(trailing);
          }
        };
        onStdoutData = text => {
          let start = 0;
          let canContinue = true;
          while (start < text.length) {
            const nl = text.indexOf("\n", start);
            if (nl === -1) {
              const tail = start === 0 ? text : text.slice(start);
              const tailBytes = Buffer.byteLength(tail, "utf8");
              if (stdoutLineBytes + tailBytes > maxStdoutLineBytes) {
                childError ||= new Error("Agent runtime stdout line exceeded limit");
                stop();
                return;
              }
              stdoutLineChunks.push(tail);
              stdoutLineBytes += tailBytes;
              break;
            }
            const segment = text.slice(start, nl);
            const segmentBytes = Buffer.byteLength(segment, "utf8");
            if (stdoutLineBytes + segmentBytes > maxStdoutLineBytes) {
              childError ||= new Error("Agent runtime stdout line exceeded limit");
              stop();
              return;
            }
            const line = stdoutLineChunks.length ? (stdoutLineChunks.push(segment), stdoutLineChunks.join("")) : segment;
            stdoutLineChunks.length = 0;
            stdoutLineBytes = 0;
            start = nl + 1;
            if (!line) continue;
            recordRuntimeErrorFromLine(line);
            if (!writeNDJSONLine(line)) {
              if (drainingEarlyExit && !responseHeadersSent && !childError) {
                ensureHeadersSent();
                canContinue = !child.stdout.isPaused();
              } else {
                canContinue = false;
              }
            }
            if (childError) return;
          }
          if (!canContinue) child.stdout.pause();
        };
        onStdoutEnd = flushTrailingStdoutLine;
        child.stdout.on("data", onStdoutData);
        child.stdout.once("end", onStdoutEnd);
        // 长时运行期间每 20s 输出一次完整 NDJSON 心跳行，保活代理/NAT 连接并供后端识别对端僵死。
        heartbeatTimer = setInterval(() => {
          if (!responseHeadersSent || response.writableNeedDrain || response.writableLength > 64 * 1024) return;
          writeNDJSONLine('{"event":"heartbeat"}');
        }, 20_000);
        heartbeatTimer.unref?.();
        // Forward stderr via a data listener rather than pipe() so >10 concurrent sessions
        // do not attach listeners to process.stderr and trigger MaxListenersExceededWarning.
        const maxStderrBytes = 2 * 1024 * 1024;
        let stderrBytes = 0;
        let stderrTruncated = false;
        onStderrData = chunk => {
          if (stderrTruncated) return;
          const remaining = maxStderrBytes - stderrBytes;
          if (remaining <= 0) {
            stderrTruncated = true;
            return;
          }
          if (chunk.length > remaining) {
            process.stderr.write(chunk.subarray(0, remaining));
            process.stderr.write("\n[yingce-agent] stderr truncated after 2 MiB\n");
            stderrBytes = maxStderrBytes;
            stderrTruncated = true;
            return;
          }
          stderrBytes += chunk.length;
          process.stderr.write(chunk);
        };
        child.stderr.on("data", onStderrData);
        if (input.stream) {
          const handleEarlyExitBeforeHeaders = async () => {
            closeAfterResponse = true;
            drainingEarlyExit = true;
            if (!childError && child.stdout?.isPaused()) {
              ensureHeadersSent();
            } else if (child.stdout && !child.stdout.readableEnded && !child.stdout.destroyed) {
              child.stdout.resume();
            }
            const earlyResult = await exited;
            if (childError) throw responseHeadersSent ? childError : new AdmissionError(502, childError.message);
            if (child.stdout && !child.stdout.readableEnded && !child.stdout.destroyed) {
              await new Promise(resolve => {
                const done = () => {
                  child.stdout.off("end", done);
                  child.stdout.off("close", done);
                  resolve();
                };
                child.stdout.once("end", done);
                child.stdout.once("close", done);
                child.stdout.resume();
              });
            }
            flushTrailingStdoutLine();
            if (childError) throw responseHeadersSent ? childError : new AdmissionError(502, childError.message);
            if (earlyResult.code !== 0 && !signal.aborted && !sawRuntimeError) {
              const message = `Agent runtime exited ${earlyResult.exitSignal || `with code ${earlyResult.code}`}`;
              throw responseHeadersSent ? new Error(message) : new AdmissionError(502, message);
            }
            ensureHeadersSent();
            if (!response.destroyed && !response.writableEnded) response.end();
          };
          if (!child.pid || childError || exitSettled || childExited || child.stdin.destroyed || !child.stdin.writable) {
            await handleEarlyExitBeforeHeaders();
            return;
          }
          if (input.sendContinue && !response.destroyed) response.writeContinue();
          let bodyResult;
          try {
            bodyResult = await streamBodyToChild(input.stream, child.stdin, 32 * 1024 * 1024, bodyTimeout, signal);
            if (!bodyResult?.requestEnded) {
              closeAfterResponse = true;
            }
          } catch (error) {
            stop();
            await exited;
            throw error;
          }
          if (childError) {
            await exited;
            throw new AdmissionError(502, childError.message);
          }
          if (exitSettled || childExited || !bodyResult?.requestEnded) {
            await handleEarlyExitBeforeHeaders();
            return;
          }
          ensureHeadersSent();
        } else {
          if (!child.pid || childError) {
            await exited;
            throw new AdmissionError(502, childError?.message || "Agent runtime failed to start");
          }
          const payload = input.body;
          input.body = null;
          child.stdin.end(payload);
          ensureHeadersSent();
        }
        const result = await exited;
        if (childError) throw responseHeadersSent ? childError : new AdmissionError(502, childError.message);
        ensureHeadersSent();
        flushTrailingStdoutLine();
        if (childError) throw childError;
        if (result.code !== 0 && !signal.aborted && !sawRuntimeError) throw new Error(`Agent runtime exited ${result.exitSignal || `with code ${result.code}`}`);
        if (!response.destroyed) response.end();
      } finally {
        clearInterval(heartbeatTimer);
        if (onResponseDrain) response.off("drain", onResponseDrain);
        if (onPostExitDrain) response.off("drain", onPostExitDrain);
        if (child && onStdoutData) child.stdout.off("data", onStdoutData);
        if (child && onStdoutEnd) child.stdout.off("end", onStdoutEnd);
        signal.removeEventListener("abort", stop);
        clearTimeout(runTimer);
      }
    } finally {
      clearTimeout(runTimer);
      clearTimeout(exitGraceTimer);
      if (child) {
        if (onStderrData) child.stderr.off("data", onStderrData);
      }
      if (child?.pid && !exitSettled) {
        killProcessGroup("SIGKILL");
        if (exited && !exitSettled) {
          child.stdout.resume();
          child.stderr.resume();
          await exited;
        }
      }
      clearTimeout(killTimer);
      child?.stdin.destroy();
      child?.stdout.destroy();
      child?.stderr.destroy();
      await directory.cleanup();
    }
  }

  const handleRequest = async (request, response, sendContinue = false) => {
    request.pause();
    const requestPath = (request.url || "/").split("?")[0];
    if ((request.method === "GET" || request.method === "HEAD") && requestPath === "/healthz") {
      const accepting = gate.isAccepting();
      response.writeHead(accepting ? 200 : 503, { "content-type": "application/json" });
      if (request.method === "HEAD") {
        response.end();
      } else {
        response.end(JSON.stringify({ ok: accepting, active: gate.active, limit: gate.limit, sessionCap, queued: gate.waiters.length, queueLimit: gate.maxQueue }));
      }
      return;
    }
    if (!authorized(request)) {
      sendError(response, new AdmissionError(401, "unauthorized"));
      return;
    }
    const controller = new AbortController();
    requests.add(controller);
    const abort = () => controller.abort();
    response.once("close", abort);
    response.once("error", abort);
    request.socket?.once("close", abort);
    let release;
    try {
      if (request.method === "PUT" && requestPath === "/v1/limit") {
        if (sendContinue && !response.destroyed) response.writeContinue();
        const body = JSON.parse((await readBody(request, 1024, bodyTimeout, controller.signal)).toString("utf8"));
        if (!body || typeof body !== "object" || Array.isArray(body)) {
          throw new AdmissionError(400, "request body must be a JSON object");
        }
        const next = positiveInt(body.maxSessions, 0, 64);
        if (!next) throw new AdmissionError(400, "maxSessions must be an integer from 1 to 64");
        gate.setLimit(Math.min(next, sessionCap));
        if (next > sessionCap) console.warn(`Agent requested concurrency ${next} is bounded by deployment cap ${sessionCap}`);
        response.writeHead(200, { "content-type": "application/json" });
        response.end(JSON.stringify({ ok: true, active: gate.active, requestedLimit: next, limit: gate.limit, sessionCap, queued: gate.waiters.length }));
        return;
      }
      if (request.method !== "POST" || requestPath !== "/v1/runs") throw new AdmissionError(404, "not found");
      const rawBridgeHeader = request.headers["x-yingce-bridge-url"];
      let headerBridgeURL;
      if (rawBridgeHeader !== undefined) {
        if (Array.isArray(rawBridgeHeader)) {
          throw new AdmissionError(400, "duplicate X-Yingce-Bridge-URL header");
        }
        validateBridgeURL(rawBridgeHeader, allowedBridgeHosts);
        headerBridgeURL = rawBridgeHeader;
      }
      const rawContentLength = request.headers["content-length"];
      if (rawContentLength !== undefined) {
        const parsedLength = Number(rawContentLength);
        if (!Number.isFinite(parsedLength) || parsedLength < 0 || parsedLength > 32 * 1024 * 1024) {
          throw new AdmissionError(413, "request body exceeded limit");
        }
      }
      // 仅在获取并发槽位后再响应 100 Continue 接收大请求体，避免排队期间接收缓冲打满触发 uv_read_stop 掩盖客户端断连。
      release = await gate.acquire(controller.signal);
      let resolveTracked;
      const tracked = new Promise((resolve) => { resolveTracked = resolve; });
      cleanups.add(tracked);
      try {
        let execution;
        if (headerBridgeURL) {
          execution = execute({ stream: request, bridgeURL: headerBridgeURL, sendContinue }, response, controller.signal);
        } else {
          if (sendContinue && !response.destroyed) response.writeContinue();
          let body = await readBody(request, 32 * 1024 * 1024, bodyTimeout, controller.signal);
          validateRunRequestBody(body, allowedBridgeHosts);
          execution = execute({ body }, response, controller.signal);
          body = null;
        }
        await execution;
      } finally {
        cleanups.delete(tracked);
        resolveTracked();
      }
    } catch (error) {
      sendError(response, error instanceof SyntaxError ? new AdmissionError(400, "invalid JSON request") : error);
      if (!(error instanceof AdmissionError) && !(error instanceof SyntaxError) && !controller.signal.aborted) console.error("Agent request failed", error);
    } finally {
      release?.();
      response.off("close", abort);
      response.off("error", abort);
      request.socket?.off("close", abort);
      requests.delete(controller);
    }
  };
  const server = createServer((request, response) => {
    void handleRequest(request, response, false);
  });
  server.on("checkContinue", (request, response) => {
    void handleRequest(request, response, true);
  });
  // Reading an admitted body has its own deadline; queued bodies remain paused.
  server.requestTimeout = 0;
  server.keepAliveTimeout = 65_000;
  server.headersTimeout = 70_000;
  server.maxConnections = 1200;
  server.timeout = 0;

  let closing;
  const close = () => closing ||= (async () => {
    gate.close();
    directories.close();
    const serverClosed = new Promise(resolve => server.close(resolve));
    if (cleanups.size > 0) {
      const rawDrainSeconds = process.env.YINGCE_AGENT_DRAIN_TIMEOUT_SECONDS;
      const drainWindowMs = options.drainTimeoutMs ?? (
        rawDrainSeconds !== undefined && rawDrainSeconds !== ""
          ? positiveInt(rawDrainSeconds, 15, 600) * 1000
          : Math.min(Math.max(killGrace * 2, 100), 5000)
      );
      await Promise.race([
        Promise.allSettled([...cleanups]),
        new Promise(resolve => {
          const timer = setTimeout(resolve, drainWindowMs);
          timer.unref?.();
        }),
      ]);
    }
    for (const controller of requests) controller.abort();
    server.closeAllConnections();
    await Promise.allSettled([...cleanups]);
    await serverClosed;
  })();
  return { server, close, gate, directories, maxRunMs };
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  try {
    const service = await createAgentServer();
    service.server.listen(Number(process.env.PORT || 8081), "0.0.0.0", () => {
      console.log(`YINGCE_AGENT_READY ${service.server.address().port}`);
    });
    for (const signal of ["SIGTERM", "SIGINT"]) process.once(signal, () => {
      service.close().then(() => { process.exit(0); }, error => {
        console.error("Agent shutdown failed", error);
        process.exit(1);
      });
    });
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
}
