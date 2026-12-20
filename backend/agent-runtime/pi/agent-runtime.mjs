import { lstat, mkdir, open, readFile, realpath, stat, writeFile } from "node:fs/promises";
import { isAbsolute, join } from "node:path";
import { Agent, setGlobalDispatcher } from "undici";
import { createAgentSession, DefaultResourceLoader, ModelRuntime, SessionManager, SettingsManager } from "@earendil-works/pi-coding-agent";
import { createAssistantMessageEventStream } from "@earendil-works/pi-ai";
import { Type } from "typebox";

// Node 自带 undici 的 header/body 超时默认 300 秒，短于文本任务 8 分钟和视频任务 60 分钟。
// 设为 0 后只由 Go 侧任务期限取消 bridge；这里不再提前切断仍在排队或生成中的步骤。
setGlobalDispatcher(new Agent({
  connectTimeout: 30_000,
  headersTimeout: 0,
  bodyTimeout: 0,
}));

const providerID = "yingce";
const api = "openai-completions";
const DEFAULT_EVENT_BRIDGE_TIMEOUT_MS = 30_000;

function resolveEventBridgeTimeoutMs() {
  const parsed = Number(process.env.YINGCE_AGENT_EVENT_TIMEOUT_MS);
  if (!Number.isFinite(parsed) || parsed < 50) return DEFAULT_EVENT_BRIDGE_TIMEOUT_MS;
  return Math.min(Math.floor(parsed), DEFAULT_EVENT_BRIDGE_TIMEOUT_MS);
}

const eventBridgeTimeoutMs = resolveEventBridgeTimeoutMs();

function validateBridgeURL(rawURL) {
  let parsed;
  try {
    parsed = new URL(rawURL);
  } catch {
    throw new Error("Agent runtime bridgeURL is invalid");
  }
  if (parsed.protocol !== "http:" && parsed.protocol !== "https:") {
    throw new Error(`Agent runtime bridgeURL scheme is not allowed: ${parsed.protocol}`);
  }
  if (parsed.username !== "" || parsed.password !== "") {
    throw new Error("Agent runtime bridgeURL must not contain credentials");
  }
  return parsed;
}

function eventBridgeSignal(runSignal, timeoutMs = eventBridgeTimeoutMs) {
  const timeoutSignal = AbortSignal.timeout(timeoutMs);
  if (!runSignal) return timeoutSignal;
  return AbortSignal.any([runSignal, timeoutSignal]);
}


const MAX_REQUEST_BYTES = 32 * 1024 * 1024;

async function readRequest() {
  const chunks = [];
  let totalBytes = 0;
  for await (const chunk of process.stdin) {
    const buf = Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk);
    totalBytes += buf.length;
    if (totalBytes > MAX_REQUEST_BYTES) {
      process.stdin.destroy();
      throw new Error(`Agent runtime input exceeds ${MAX_REQUEST_BYTES} bytes`);
    }
    chunks.push(buf);
  }
  const raw = Buffer.concat(chunks, totalBytes).toString("utf8");
  if (!raw.trim()) throw new Error("Agent runtime input is empty");
  return JSON.parse(raw);
}

function emit(event, payload = {}) {
  process.stdout.write(`${JSON.stringify({ event, ...payload })}\n`);
}

function createMessage(model, result) {
  const content = [];
  // 思考回传内容（签名、reasoning_content）由 Go 端打包，只经 thinkingSignature 往返，运行时不解读。
  if (result.reasoningPassback) {
    content.push({ type: "thinking", thinking: result.reasoning || "", thinkingSignature: result.reasoningPassback });
  }
  if (result.text) content.push({ type: "text", text: result.text });
  for (const call of result.toolCalls ?? []) {
    content.push({
      type: "toolCall",
      id: call.id,
      ...(call.item_id ? { itemId: call.item_id } : {}),
      ...(call.thoughtSignature ? { thoughtSignature: call.thoughtSignature } : {}),
      name: call.name,
      arguments: call.arguments ?? {},
    });
  }
  return {
    role: "assistant",
    content,
    api: model.api,
    provider: model.provider,
    model: model.id,
    usage: {
      input: Number(result.usage?.input ?? 0),
      output: Number(result.usage?.output ?? 0),
      cacheRead: Number(result.usage?.cacheRead ?? 0),
      cacheWrite: Number(result.usage?.cacheWrite ?? 0),
      totalTokens: Number(result.usage?.totalTokens ?? 0),
      cost: result.usage?.cost ?? { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 },
    },
    stopReason: content.some((item) => item.type === "toolCall") ? "toolUse" : "stop",
    timestamp: Date.now(),
  };
}

async function bridge(request, path, body, signal) {
  const baseURL = validateBridgeURL(request.bridgeURL);
  const response = await fetch(new URL(path, baseURL), {
    method: "POST",
    redirect: "error",
    headers: {
      "content-type": "application/json",
      authorization: `Bearer ${request.bridgeToken}`,
    },
    body: JSON.stringify(body),
    signal,
  });
  const data = await response.json().catch(() => ({}));
  if (!response.ok) {
    const err = new Error(data.error || `Agent bridge returned HTTP ${response.status}`);
    err.status = response.status;
    throw err;
  }
  return data;
}

async function run() {
  const request = await readRequest();
  if (!request.bridgeURL || !request.bridgeToken || !request.model?.id) {
    throw new Error("Agent runtime is missing its bridge, session, or model configuration");
  }
  const parsedBridgeURL = validateBridgeURL(request.bridgeURL);
  const expectedBridgeURL = process.env.YINGCE_AGENT_BRIDGE_URL;
  if (expectedBridgeURL) {
    const parsedExpectedBridgeURL = validateBridgeURL(expectedBridgeURL);
    if (parsedBridgeURL.href !== parsedExpectedBridgeURL.href) {
      throw new Error("Agent runtime bridgeURL does not match X-Yingce-Bridge-URL header");
    }
  }
  const runAbortController = new AbortController();
  const combineAbortSignals = (...signals) => {
    const active = signals.filter(Boolean);
    if (active.length === 0) return undefined;
    if (active.length === 1) return active[0];
    return AbortSignal.any(active);
  };
  let activeSession = null;
  const onTerminationSignal = (signalName) => {
    runAbortController.abort(new Error(`Agent runtime terminated by ${signalName}`));
    try {
      Promise.resolve(activeSession?.abort?.()).catch(() => {});
    } catch {
      // Ignore abort errors during shutdown.
    }
  };
  const onSigTerm = () => onTerminationSignal("SIGTERM");
  const onSigInt = () => onTerminationSignal("SIGINT");
  process.once("SIGTERM", onSigTerm);
  process.once("SIGINT", onSigInt);

  // 父进程拥有目录生命周期，SIGKILL/OOM 后也能回收。路径只来自受控环境，
  // 不接受请求里的路径；SDK 不读取宿主 HOME 或项目配置。
  const runDir = process.env.YINGCE_AGENT_RUN_DIR;
  if (!runDir || !isAbsolute(runDir)) throw new Error("Agent runtime requires a parent-owned temporary directory");
  const directoryInfo = await lstat(runDir);
  if (!directoryInfo.isDirectory() || directoryInfo.isSymbolicLink() || (directoryInfo.mode & 0o077) || (process.getuid && directoryInfo.uid !== process.getuid())) {
    throw new Error("Agent runtime temporary directory is not private or is a symbolic link");
  }
  const isolatedDir = await realpath(runDir);
  process.env.HOME = isolatedDir;
  process.env.PI_CODING_AGENT_DIR = isolatedDir;
  const agentDir = isolatedDir;
  const workDir = join(isolatedDir, "work");
  const sessionDir = join(isolatedDir, "sessions");
  await mkdir(workDir, { mode: 0o700 });
  await mkdir(sessionDir, { mode: 0o700 });
  // Lifecycle state, not prompt wording, identifies SDK summarization calls.
  // Keep the id through the closing event delivery so the requested/end pair
  // can always be correlated, while the closing phase no longer labels a
  // following normal model request as a summary request.
  let activeCompaction = null;
  const eventChain = { current: Promise.resolve() };
  const modelRuntime = await ModelRuntime.create({
    authPath: join(isolatedDir, "auth.json"),
    modelsPath: join(isolatedDir, "models.json"),
  });
  modelRuntime.registerProvider(providerID, {
    name: "影策模型任务",
    baseUrl: "http://agent-runtime.invalid/v1",
    apiKey: "managed-by-go-bridge",
    api,
    authHeader: false,
    models: [{
      id: request.model.id,
      name: request.model.name || request.model.id,
      api,
      reasoning: Boolean(request.model.reasoning),
      // 档位由 Go 按运行策略和模型能力决定；这里只声明支持思考，避免 SDK 按自身档位表裁剪。
      input: request.model.input?.length ? request.model.input : ["text", "image"],
      cost: request.model.cost ?? { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
      contextWindow: Math.max(1, Number(request.model.contextWindow || 128000)),
      maxTokens: Math.max(1, Number(request.model.maxTokens || 8192)),
    }],
    streamSimple(model, context, options) {
      const stream = createAssistantMessageEventStream();
      const partial = {
        role: "assistant",
        content: [],
        api: model.api,
        provider: model.provider,
        model: model.id,
        usage: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, totalTokens: 0, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } },
        stopReason: "pending",
        timestamp: Date.now(),
      };
      void (async () => {
        stream.push({ type: "start", partial });
        // 审批暂停时 session.abort() 是异步生效的，SDK 可能在它生效前就开下一轮。
        // 这一轮不能发给服务端：运行正在等审批，再跑一步会多计一次费，
        // 新的工具调用还会和待审批的调用对不上，让整轮以检查点校验失败收场。
        if (pausedForApproval || terminatedByTool) {
          stream.push({ type: "error", reason: "aborted", error: { ...partial, stopReason: "aborted", errorMessage: pausedForApproval ? "paused for approval" : "terminated by tool" } });
          stream.end();
          return;
        }
        try {
          const purpose = activeCompaction?.phase === "summarizing" ? "compaction" : "conversation";
          // Deliver lifecycle events/snapshots before scheduling the next request.
          // In particular, compaction must be visible before its model call begins.
          await eventChain.current;
          if (pausedForApproval || terminatedByTool) {
            stream.push({ type: "error", reason: "aborted", error: { ...partial, stopReason: "aborted", errorMessage: pausedForApproval ? "paused for approval" : "terminated by tool" } });
            stream.end();
            return;
          }
          const result = await bridge(request, "/model", {
            modelId: model.id,
            purpose,
            systemPrompt: context.systemPrompt,
            messages: context.messages,
            tools: (context.tools ?? []).map((tool) => ({
              name: tool.name,
              description: tool.description,
              parameters: tool.parameters,
            })),
            thinkingLevel: options?.reasoning ?? "off",
            contextUsage: session.getContextUsage(),
          }, combineAbortSignals(runAbortController.signal, options?.signal));
          if (result.pause === true && result.reason === "awaiting_approval") {
            pausedForApproval = true;
            emit("approval_wait", { reason: result.reason });
            stream.push({ type: "error", reason: "aborted", error: { ...partial, stopReason: "aborted", errorMessage: "paused for approval" } });
            stream.end();
            return;
          }
          for (const text of result.steeringMessages ?? []) {
            await session.steer(text);
          }
          const message = createMessage(model, result);
          let contentIndex = 0;
          const thinking = message.content.find((item) => item.type === "thinking");
          if (thinking) {
            partial.content.push(thinking);
            contentIndex++;
          }
          if (result.text) {
            partial.content.push({ type: "text", text: result.text });
            stream.push({ type: "text_start", contentIndex, partial });
            stream.push({ type: "text_delta", contentIndex, delta: result.text, partial });
            stream.push({ type: "text_end", contentIndex, content: result.text, partial });
            contentIndex++;
          }
          for (const toolCall of message.content.filter((item) => item.type === "toolCall")) {
            partial.content.push(toolCall);
            stream.push({ type: "toolcall_start", contentIndex, partial });
            stream.push({ type: "toolcall_end", contentIndex, toolCall, partial });
            contentIndex++;
          }
          stream.push({ type: "done", reason: message.stopReason, message });
          stream.end(message);
        } catch (error) {
          stream.push({ type: "error", reason: "error", error: {
            ...partial,
            stopReason: "error",
            errorMessage: error instanceof Error ? error.message : String(error),
          } });
          stream.end();
        }
      })();
      return stream;
    },
  });

  const model = modelRuntime.getModel(providerID, request.model.id);
  if (!model) throw new Error("Agent model registration failed");

  let session;
  // 工具进入审批或 ask_user 等终结性工具请求停止时主动中止本轮；这是受控停止，不是失败。
  let pausedForApproval = false;
  let terminatedByTool = false;
  const executedToolCalls = new Set();
  const platformToolNamePattern = /^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$/;
  const seenToolNames = new Set();
  const tools = (request.tools ?? []).map((tool) => {
    const toolName = typeof tool?.name === "string" ? tool.name : "";
    if (!platformToolNamePattern.test(toolName)) {
      throw new Error(`Invalid platform tool name: ${JSON.stringify(tool?.name)}`);
    }
    if (seenToolNames.has(toolName)) {
      throw new Error(`Duplicate platform tool name: ${toolName}`);
    }
    seenToolNames.add(toolName);
    return {
      name: toolName,
      label: tool.label || toolName,
      description: tool.description || toolName,
      parameters: Type.Unsafe(tool.parameters ?? { type: "object", properties: {} }),
      executionMode: tool.executionMode || "sequential",
      async execute(toolCallId, params, signal) {
      if (pausedForApproval || terminatedByTool) {
        return {
          content: [{ type: "text", text: pausedForApproval ? "操作正在等待用户审批。" : "当前轮次已终止。" }],
          details: { skipped: true },
          isError: true,
          terminate: true,
        };
      }
      // SDK 在 execute 之前拒绝的调用也要先写回 Go 的调用游标。
      await eventChain.current;
      if (pausedForApproval || terminatedByTool) {
        return {
          content: [{ type: "text", text: pausedForApproval ? "操作正在等待用户审批。" : "当前轮次已终止。" }],
          details: { skipped: true },
          isError: true,
          terminate: true,
        };
      }
      executedToolCalls.add(toolCallId);
      const result = await bridge(request, "/tool", {
        callId: toolCallId,
        name: tool.name,
        arguments: params,
      }, combineAbortSignals(runAbortController.signal, signal));
      if (result.pause) {
        pausedForApproval = true;
        emit("approval_wait", { approvalId: result.approvalId, toolName: tool.name, callId: toolCallId });
        Promise.resolve(session.abort()).catch(() => {});
        return {
          content: [{ type: "text", text: result.content || "操作正在等待用户审批。" }],
          details: { approvalId: result.approvalId, paused: true },
          isError: true,
          terminate: true,
        };
      }
      // 工具结果必须是非空文本：交回 "null" 会让模型返回空回复。
      let text = typeof result.content === "string" ? result.content : JSON.stringify(result.content ?? result ?? {});
      if (!text || text === "null") text = JSON.stringify({ error: "工具没有返回结果" });
      if (result.terminate) {
        terminatedByTool = true;
        Promise.resolve(session.abort()).catch(() => {});
      }
      return {
        content: [{ type: "text", text }],
        details: result.details,
        isError: Boolean(result.isError),
        terminate: Boolean(result.terminate),
      };
    },
    };
  });

  let sessionManager;
  if (request.sessionJSONL) {
    const sessionFile = join(sessionDir, "session.jsonl");
    await writeFile(sessionFile, request.sessionJSONL, { mode: 0o600, flag: "wx" });
    sessionManager = SessionManager.open(sessionFile, sessionDir, workDir);
  } else {
    sessionManager = SessionManager.create(workDir, sessionDir);
  }
  // 严格隔离：不探索文件系统的 packages/skills/extensions/项目配置。
  // 技能由服务端的读取工具提供，这里不再按路径加载；projectTrusted=false 让 SDK
  // 不读取 <cwd>/.pi 设置，也不向上层目录收集 .agents/skills。
  // 同一个设置管理器也交给 createAgentSession，否则 SDK 会另建一个读文件的实例。
  const settingsManager = SettingsManager.inMemory({ cacheWarming: "off" }, { projectTrusted: false });
  const resourceLoader = new DefaultResourceLoader({
    cwd: workDir,
    agentDir,
    noExtensions: true,
    // Platform connections are governed by the Go bridge; never discover host MCP servers.
    disabledBuiltinExtensions: ["mcp", "codemode", "tool-search"],
    noSkills: true,
    noPromptTemplates: true,
    noThemes: true,
    noContextFiles: true,
    additionalSkillPaths: [],
    systemPrompt: request.systemPrompt,
    settingsManager,
  });
  await resourceLoader.reload();

  const contextWindow = Math.max(1, Number(request.model?.contextWindow || 128000));
  const sessionConfig = {
    cwd: workDir,
    agentDir,
    settingsManager,
    modelRuntime,
    model,
    resourceLoader,
    sessionManager,
    customTools: tools,
  };

  if (request.profile) {
    sessionConfig.profile = {
      revision: request.profile.revision,
      hash: request.profile.hash,
      layers: request.profile.layers || [],
    };
  }

  if (request.features) {
    sessionConfig.features = {
      planning: request.features.planningEnabled ?? true,
      forms: request.features.formsEnabled ?? true,
      approval: request.features.approvalRequired ?? [],
    };
  }

  if (request.permissions) {
    sessionConfig.permissions = request.permissions;
  }

  // 只启用平台声明的工具，彻底禁用 SDK 内置 OS 工具。
  const platformToolNames = tools.map((t) => t.name);
  const allowedPlatformTools = new Set(platformToolNames);
  sessionConfig.noTools = "builtin";
  sessionConfig.excludeTools = ["read", "bash", "powershell", "edit", "write", "grep", "find", "ls"];
  sessionConfig.tools = platformToolNames;

  if (runAbortController.signal.aborted) {
    throw runAbortController.signal.reason || new Error("Agent runtime aborted");
  }
  ({ session } = await createAgentSession(sessionConfig));
  activeSession = session;
  const unexpectedActiveTools = session.getActiveToolNames().filter((name) => !allowedPlatformTools.has(name));
  if (unexpectedActiveTools.length > 0) {
    try {
      await session.abort();
    } catch {
      // Ignore abort errors during security rejection.
    }
    throw new Error(`Unexpected non-platform active tools: ${unexpectedActiveTools.join(", ")}`);
  }
  if (runAbortController.signal.aborted) {
    try {
      await session.abort();
    } catch {
      // Ignore abort errors if terminated while initializing.
    }
  }

  const compactionConfig = request.compaction || {
    enabled: true,
    reserveTokens: Math.max(1024, Math.ceil(contextWindow * 0.2)),
    keepRecentTokens: Math.min(20000, Math.max(1024, Math.floor(contextWindow * 0.2))),
  };

  session.settingsManager.applyOverrides({
    compaction: compactionConfig,
    // 重试只由 Go 模型桥决定（按上游真实 HTTP 状态区分临时故障与参数错误）；
    // 这里再重试一层会让 400 也被重发、让 500 被重试 3×3 次。
    retry: { enabled: false },
  });

  let runtimeError = null;
  let eventChainError = null;
  let snapshotError = null;
  // 事件链串行执行，但单条 /event 瞬时失败不能毒化整条 Promise 链或触发未捕获 Rejection 崩进程。
  // 已有一次快照在排队时，它执行时读到的已是最新文件，不必为每条新条目再整份上传一次。
  let snapshotQueued = false;
  let lastSnapshotAt = 0;
  let snapshotTimer = null;
  const MAX_TELEMETRY_QUEUE = 64;
  const telemetryQueue = [];
  let telemetryWorkerPromise = null;
  let telemetryClosing = false;
  const telemetryAbortController = new AbortController();
  const sleep = (ms, signal) => new Promise((resolve) => {
    if (signal?.aborted) {
      resolve();
      return;
    }
    const timer = setTimeout(() => {
      signal?.removeEventListener("abort", onAbort);
      resolve();
    }, ms);
    const onAbort = () => {
      clearTimeout(timer);
      resolve();
    };
    signal?.addEventListener("abort", onAbort, { once: true });
  });
  const NON_FATAL_TELEMETRY_EVENTS = new Set([
    "message_start",
    "message_delta",
    "compaction_start",
    "compaction_end",
    "thinking_start",
    "thinking_delta",
    "thinking_end",
    "planning_start",
    "planning_update",
    "planning_end",
    "form_start",
    "form_update",
    "form_submit",
    "tool_call_start",
    "tool_call_end",
    "approval_requested",
  ]);
  const RETRYABLE_EVENT_TYPES = new Set(["message_end", "session_snapshot", "tool_validation_failed", "approval_requested", "compaction_start", "compaction_end"]);
  const isRetryableBridgeError = (error, payload) => {
    if (!RETRYABLE_EVENT_TYPES.has(payload?.type)) return false;
    if (error?.name === "AbortError" || error?.name === "TimeoutError") return false;
    if (typeof error?.status === "number") {
      return error.status === 409 || error.status === 429 || error.status >= 500;
    }
    return true;
  };
  const postEvent = async (payload, signalOverride) => {
    const parentSignal = signalOverride || runAbortController.signal;
    let lastError;
    for (let attempt = 0; attempt < 3; attempt += 1) {
      if (attempt > 0) await sleep(attempt * 200, parentSignal);
      if (parentSignal.aborted) break;
      try {
        return await bridge(request, "/event", payload, eventBridgeSignal(parentSignal));
      } catch (error) {
        lastError = error;
        if (parentSignal.aborted || !isRetryableBridgeError(error, payload)) break;
      }
    }
    throw lastError ?? (runAbortController.signal.reason instanceof Error
      ? runAbortController.signal.reason
      : new Error("run aborted"));
  };
  const enqueueEvent = (payload) => {
    const pending = eventChain.current
      .catch(() => undefined)
      .then(() => postEvent(payload))
      .catch((error) => {
        if (!NON_FATAL_TELEMETRY_EVENTS.has(payload?.type) && !eventChainError) {
          eventChainError = error;
        }
      });
    eventChain.current = pending;
    return pending;
  };
  const tryCoalesceDelta = (prev, next) => {
    if (!prev || !next || prev.type !== "message_delta" || next.type !== "message_delta") return null;
    if (prev.messageId !== next.messageId) return null;
    if (typeof prev.delta === "string" && typeof next.delta === "string") {
      return { ...prev, delta: prev.delta + next.delta };
    }
    if (prev.delta && next.delta && typeof prev.delta === "object" && typeof next.delta === "object" && prev.delta.type === next.delta.type) {
      if (typeof prev.delta.delta === "string" && typeof next.delta.delta === "string") {
        return { ...prev, delta: { ...prev.delta, delta: prev.delta.delta + next.delta.delta } };
      }
      if (typeof prev.delta.text === "string" && typeof next.delta.text === "string") {
        return { ...prev, delta: { ...prev.delta, text: prev.delta.text + next.delta.text } };
      }
    }
    return null;
  };
  const pumpTelemetry = () => {
    if (telemetryWorkerPromise) return telemetryWorkerPromise;
    const telemetrySignal = combineAbortSignals(runAbortController.signal, telemetryAbortController.signal);
    telemetryWorkerPromise = (async () => {
      while (telemetryQueue.length > 0 && !telemetrySignal.aborted && !telemetryClosing) {
        const nextPayload = telemetryQueue.shift();
        try {
          await postEvent(nextPayload, telemetrySignal);
        } catch {
          // Non-fatal telemetry failure never poisons subsequent events or run settlement.
        }
      }
    })().finally(() => {
      telemetryWorkerPromise = null;
      if (telemetryQueue.length > 0 && !telemetrySignal.aborted && !telemetryClosing) {
        pumpTelemetry();
      }
    });
    return telemetryWorkerPromise;
  };
  const enqueueTelemetryEvent = (payload) => {
    if (runAbortController.signal.aborted || telemetryClosing) return;
    const tail = telemetryQueue[telemetryQueue.length - 1];
    const merged = tryCoalesceDelta(tail, payload);
    if (merged) {
      telemetryQueue[telemetryQueue.length - 1] = merged;
      return;
    }
    if (telemetryQueue.length >= MAX_TELEMETRY_QUEUE) {
      const dropIdx = telemetryQueue.findIndex((item) => item?.type === "message_delta");
      telemetryQueue.splice(dropIdx >= 0 ? dropIdx : 0, 1);
    }
    telemetryQueue.push(payload);
    pumpTelemetry();
  };
  const drainTelemetry = async (timeoutMs = 2000) => {
    if (!telemetryWorkerPromise && telemetryQueue.length === 0) return;
    let timedOut = true;
    await Promise.race([
      pumpTelemetry().then(() => {
        timedOut = false;
      }),
      new Promise((resolve) => {
        const timer = setTimeout(resolve, timeoutMs);
        timer.unref?.();
      }),
    ]);
    telemetryClosing = true;
    telemetryQueue.length = 0;
    if (timedOut) telemetryAbortController.abort(new Error("telemetry drain timed out"));
  };
  let lastSnapshotOffset = 0;
  let lastSnapshotInode = 0;
  let snapshotEpoch = 0;
  const enqueueSessionSnapshot = (force = false) => {
    if (snapshotQueued) return;
    const now = Date.now();
    const elapsed = lastSnapshotAt > 0 ? now - lastSnapshotAt : 1000;
    if (!force && lastSnapshotAt > 0 && elapsed < 1000) {
      if (!snapshotTimer) {
        snapshotTimer = setTimeout(() => {
          snapshotTimer = null;
          enqueueSessionSnapshot(true);
        }, 1000 - elapsed);
        snapshotTimer.unref?.();
      }
      return;
    }
    if (snapshotTimer) {
      clearTimeout(snapshotTimer);
      snapshotTimer = null;
    }
    snapshotQueued = true;
    eventChain.current = eventChain.current
      .catch(() => undefined)
      .then(async () => {
        snapshotQueued = false;
        const epoch = snapshotEpoch;
        const sessionFile = sessionManager.getSessionFile();
        if (!sessionFile) return;
        let info;
        try {
          info = await stat(sessionFile);
        } catch (error) {
          if (error?.code === "ENOENT") return;
          throw error;
        }
        const canSendDelta = lastSnapshotOffset > 0 && info.ino === lastSnapshotInode && info.size >= lastSnapshotOffset;
        if (canSendDelta && info.size === lastSnapshotOffset) {
          lastSnapshotAt = Date.now();
          return;
        }
        const contextUsage = session.getContextUsage();
        if (canSendDelta) {
          const baseOffset = lastSnapshotOffset;
          const deltaLen = info.size - baseOffset;
          const handle = await open(sessionFile, "r");
          try {
            const buf = Buffer.allocUnsafe(deltaLen);
            let totalRead = 0;
            while (totalRead < deltaLen) {
              const { bytesRead } = await handle.read(buf, totalRead, deltaLen - totalRead, baseOffset + totalRead);
              if (bytesRead <= 0) break;
              totalRead += bytesRead;
            }
            if (epoch !== snapshotEpoch) return;
            // Only ship complete JSONL lines (ending at '\n') so a partial read never splits a multi-byte UTF-8 rune.
            const newlineIdx = totalRead > 0 ? buf.lastIndexOf(0x0a, totalRead - 1) : -1;
            const sendLen = totalRead === deltaLen ? totalRead : newlineIdx + 1;
            if (sendLen > 0) {
              const sessionJSONLDelta = buf.subarray(0, sendLen).toString("utf8");
              const res = await postEvent({
                type: "session_snapshot",
                mode: "delta",
                baseOffset,
                sessionJSONLDelta,
                contextUsage,
              });
              lastSnapshotAt = Date.now();
              if (!res?.needFull) {
                if (epoch === snapshotEpoch) {
                  lastSnapshotOffset = baseOffset + sendLen;
                }
                return;
              }
            } else if (totalRead === 0) {
              return;
            }
          } finally {
            await handle.close();
          }
        }
        let sessionJSONL;
        try {
          sessionJSONL = await readFile(sessionFile, "utf8");
        } catch (error) {
          if (error?.code === "ENOENT") return;
          throw error;
        }
        lastSnapshotAt = Date.now();
        await postEvent({
          type: "session_snapshot",
          sessionJSONL,
          contextUsage,
        });
        if (epoch === snapshotEpoch) {
          lastSnapshotOffset = Buffer.byteLength(sessionJSONL, "utf8");
          lastSnapshotInode = info.ino;
        }
      })
      .catch((error) => {
        if (!snapshotError) snapshotError = error;
      });
  };

  session.subscribe((event) => {
    // 转发完整的 Pi 事件流到 Go 后端
    if (event.type === "message_start") {
      const message = event.message;
      if (message?.role === "assistant") {
        // Route message_start through eventChain so it cannot race past message_end
        // and flip persisted IsGenerating back to true after turn completion.
        enqueueEvent({
          type: "message_start",
          role: "assistant",
          messageId: event.messageId,
        });
      }
    } else if (event.type === "message_delta") {
      // Streaming deltas are already delivered directly by Go assistant_delta SSE; skip forwarding dead message_delta rows.
      return;
    } else if (event.type === "message_end") {
      const message = event.message;
      if (message?.role === "toolResult" && message.isError && !pausedForApproval && !executedToolCalls.has(message.toolCallId)) {
        const error = message.content.filter((part) => part.type === "text").map((part) => part.text).join("\n");
        if (error.startsWith("Validation failed for tool ")) {
          enqueueEvent({
            type: "tool_validation_failed",
            callId: message.toolCallId,
            toolName: message.toolName,
            error: error.split("\n\nReceived arguments:")[0],
          });
        }
      }
      if (message?.role !== "assistant") return;
      if (pausedForApproval || terminatedByTool || message.stopReason === "aborted") return;
      if (message.stopReason === "error" || message.errorMessage) {
        runtimeError = new Error(message.errorMessage || "Agent assistant message failed");
        return;
      }
      // Pi may compact and retry a context-overflow error within this prompt.
      // A later successful response settles that recovered error.
      runtimeError = null;
      enqueueEvent({
        type: "message_end",
        messageId: event.messageId || message.id || crypto.randomUUID(),
        message,
        contextUsage: session.getContextUsage(),
      });
    } else if (event.type === "entry_appended") {
      enqueueSessionSnapshot();
    } else if (event.type === "compaction_start" || event.type === "compaction_end") {
      // Persist the compaction entry before reporting it to the server. If event
      // delivery fails, the summary and retained tail are still recoverable.
      if (event.type === "compaction_start") activeCompaction = { id: crypto.randomUUID(), phase: "summarizing" };
      else {
        snapshotEpoch += 1;
        lastSnapshotOffset = 0;
        lastSnapshotInode = 0;
      }
      const compaction = activeCompaction;
      if (event.type === "compaction_end" && compaction) compaction.phase = "closing";
      if (event.type === "compaction_end") enqueueSessionSnapshot(true);
      const eventDelivery = enqueueEvent({
        type: event.type,
        compactionId: compaction?.id,
        reason: event.reason,
        aborted: event.aborted,
        willRetry: event.willRetry,
        errorMessage: event.errorMessage,
        hasResult: Boolean(event.result),
        tokensBefore: event.result?.tokensBefore,
        estimatedTokensAfter: event.result?.estimatedTokensAfter,
        contextUsage: session.getContextUsage(),
      });
      if (event.type === "compaction_end" && compaction) {
        eventDelivery.then(
          () => {
            if (activeCompaction === compaction) activeCompaction = null;
          },
          () => {
            if (activeCompaction === compaction) activeCompaction = null;
          },
        );
      }
    }
  });

  try {
    if (runAbortController.signal.aborted) {
      throw runAbortController.signal.reason || new Error("Agent runtime aborted");
    }
    try {
      await session.prompt(request.prompt);
    } catch (error) {
      if (!pausedForApproval && !terminatedByTool) throw error;
    }
    if (runAbortController.signal.aborted) {
      throw runAbortController.signal.reason || new Error("Agent runtime aborted");
    }
    if (snapshotTimer) {
      clearTimeout(snapshotTimer);
      snapshotTimer = null;
    }
    await eventChain.current;
    await drainTelemetry(2000);
    if (eventChainError) throw eventChainError;
    if (runtimeError && !pausedForApproval && !terminatedByTool) throw runtimeError;
    const sessionFile = sessionManager.getSessionFile();
    if (sessionFile) {
      enqueueSessionSnapshot(true);
      await eventChain.current;
      // 如果增量同步未能推进到文件末尾（如从未成功落库），退回一次全量快照兜底。
      if (lastSnapshotOffset === 0) {
        let sessionJSONL = "";
        try {
          sessionJSONL = await readFile(sessionFile, "utf8");
        } catch (error) {
          if (error?.code !== "ENOENT") throw error;
        }
        if (sessionJSONL) {
          await postEvent({
            type: "session_snapshot",
            sessionJSONL,
            contextUsage: session.getContextUsage(),
          });
          snapshotError = null;
        }
      } else {
        let info;
        try {
          info = await stat(sessionFile);
        } catch (error) {
          if (error?.code !== "ENOENT") throw error;
        }
        if (info && info.size === lastSnapshotOffset && info.ino === lastSnapshotInode) {
          snapshotError = null;
        } else if (info) {
          const sessionJSONL = await readFile(sessionFile, "utf8");
          if (sessionJSONL) {
            await postEvent({
              type: "session_snapshot",
              sessionJSONL,
              contextUsage: session.getContextUsage(),
            });
            snapshotError = null;
          }
        }
      }
    }
    if (snapshotError && !pausedForApproval && !terminatedByTool) throw snapshotError;
    if (runAbortController.signal.aborted) {
      throw runAbortController.signal.reason || new Error("Agent runtime aborted");
    }
    emit("settled", {
      contextUsage: session.getContextUsage(),
      sessionFile,
      entries: sessionManager.getEntries().length,
    });
  } finally {
    process.off("SIGTERM", onSigTerm);
    process.off("SIGINT", onSigInt);
    telemetryClosing = true;
    telemetryQueue.length = 0;
    if (snapshotTimer) {
      clearTimeout(snapshotTimer);
      snapshotTimer = null;
    }
    runAbortController.abort();
    session.dispose();
  }
}

run().catch((error) => {
  emit("runtime_error", { message: error instanceof Error ? error.message : String(error) });
  process.exitCode = 1;
});
