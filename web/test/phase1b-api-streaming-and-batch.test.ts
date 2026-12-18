import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { resolve } from "node:path";

import { setActiveUserScope } from "../src/lib/user-scope";
import { runBackendGenerationTaskBatch } from "../src/services/api/generation-task";
import { requestStreamingClaude, requestStreamingResponse } from "../src/services/api/image-streaming";
import { closePaymentOrder, getPaymentOrder, queryPaymentOrder, refreshPaymentCheckout } from "../src/services/api/payments";
import { apiClient } from "../src/services/api/request";
import { clearResourceAccessCache, importResourceFromUrl, uploadResourceFile } from "../src/services/api/resources";
import { waitForGenerationTask, type CreateTaskInput, type GenerationTask } from "../src/services/api/task-center";
import { createModelChannel, defaultConfig, type AiConfig } from "../src/stores/use-config-store";

const originalWindow = Object.getOwnPropertyDescriptor(globalThis, "window");
const originalFetch = globalThis.fetch;
const originalAdapter = apiClient.defaults.adapter;
const originalXHR = globalThis.XMLHttpRequest;

function setupWindow(scope = "user-stream") {
    const storage = new Map<string, string>([["yingce:active-user-scope", scope]]);
    const browser = Object.assign(new EventTarget(), {
        setTimeout,
        clearTimeout,
        localStorage: {
            getItem: (key: string) => storage.get(key) ?? null,
            setItem: (key: string, value: string) => void storage.set(key, value),
            removeItem: (key: string) => void storage.delete(key),
            clear: () => storage.clear(),
            key: (index: number) => [...storage.keys()][index] ?? null,
            get length() {
                return storage.size;
            },
        },
    });
    Object.defineProperty(globalThis, "window", { configurable: true, value: browser });
    setActiveUserScope(scope);
    return { browser, storage };
}

beforeEach(() => {
    setupWindow("user-stream");
});

afterEach(() => {
    globalThis.fetch = originalFetch;
    apiClient.defaults.adapter = originalAdapter;
    Object.defineProperty(globalThis, "XMLHttpRequest", { configurable: true, writable: true, value: originalXHR });
    clearResourceAccessCache();
    if (originalWindow) Object.defineProperty(globalThis, "window", originalWindow);
    else Reflect.deleteProperty(globalThis, "window");
});

describe("Phase 1B: Team workspace batch & agent SSE header", () => {
    test("runs team batch single-confirm, per-batch idempotency, and agent X-Canvas-Expected-User=userId in isolated team workspace", () => {
        const result = Bun.spawnSync([process.execPath, "test", "./test/fixtures/phase1b-team-workspace.harness.ts"], {
            cwd: resolve(import.meta.dir, ".."),
            timeout: 30000,
        });
        const output = new TextDecoder().decode(result.stdout) + new TextDecoder().decode(result.stderr);
        expect(result.exitCode, output).toBe(0);
        expect(output).toContain("2 pass");
    }, 35000);

    test("runBackendGenerationTaskBatch applies retryContextsByBatchIndex to each batch item", async () => {
        const createdInputs: CreateTaskInput[] = [];
        const channel = createModelChannel({
            id: "ch",
            name: "Ch",
            baseUrl: "https://relay.example/v1",
            apiKey: "key",
            models: ["img"],
            modelCosts: [{ model: "img", capability: "image", billingMode: "fixed_request", unitPriceMicrocredits: 0 }],
        });
        const config: AiConfig = { ...defaultConfig, channels: [channel], model: "ch::img", imageModel: "ch::img" };
        const results = await runBackendGenerationTaskBatch(
            {
                mode: "image",
                prompt: "draw",
                config,
                count: 2,
                retryContextsByBatchIndex: [
                    { retryOf: "task-a", attemptGroupId: "group-1", clientOperationId: "op-0" },
                    { retryOf: "task-b", attemptGroupId: "group-1", clientOperationId: "op-1" },
                ],
            },
            {
                createId: () => "id",
                createTask: async (input) => {
                    createdInputs.push(input);
                    return {
                        id: `created-${createdInputs.length}`,
                        type: "canvas_image",
                        status: "succeeded",
                        prompt: "draw",
                        attempts: 1,
                        resultJson: JSON.stringify({ images: [{ dataUrl: "https://cdn.example/1.png" }] }),
                        createdAt: "2026-01-01",
                        updatedAt: "2026-01-01",
                    };
                },
                waitTask: async (_id, opts) => opts!.initialTask!,
            },
        );
        expect(results.every((r) => r.status === "fulfilled")).toBe(true);
        expect(createdInputs.map((i) => (i.input?.metadata as Record<string, unknown>)?.clientOperationId)).toEqual(["op-0", "op-1"]);
        expect(createdInputs.map((i) => (i.input?.metadata as Record<string, unknown>)?.retryOf)).toEqual(["task-a", "task-b"]);
        expect(createdInputs.map((i) => (i.input?.metadata as Record<string, unknown>)?.attemptGroupId)).toEqual(["group-1", "group-1"]);
    });

    test("runBackendGenerationTaskBatch preserves batchIndex=0 when backend omits zero index and tasks resolve out of order", async () => {
        const updates: GenerationTask[] = [];
        const channel = createModelChannel({
            id: "ch",
            name: "Ch",
            baseUrl: "https://relay.example/v1",
            apiKey: "key",
            models: ["img"],
            modelCosts: [{ model: "img", capability: "image", billingMode: "fixed_request", unitPriceMicrocredits: 0 }],
        });
        const config: AiConfig = { ...defaultConfig, channels: [channel], model: "ch::img", imageModel: "ch::img" };
        await runBackendGenerationTaskBatch(
            {
                mode: "image",
                prompt: "draw",
                config,
                count: 2,
                onTaskUpdate: (task) => updates.push(task),
            },
            {
                createId: () => "id",
                createTask: async (input) => {
                    const idx = Number((input.input?.metadata as Record<string, unknown>)?.batchIndex ?? 0);
                    if (idx === 0) {
                        await new Promise((resolve) => setTimeout(resolve, 25));
                        // Simulate Go json:"batchIndex,omitempty" omitting batchIndex === 0.
                        return {
                            id: "task-0",
                            type: "canvas_image",
                            status: "succeeded",
                            prompt: "draw",
                            attempts: 1,
                            clientContext: { batchCount: 2 },
                            resultJson: JSON.stringify({ images: [{ dataUrl: "https://cdn.example/0.png" }] }),
                            createdAt: "2026-01-01",
                            updatedAt: "2026-01-01",
                        };
                    }
                    return {
                        id: "task-1",
                        type: "canvas_image",
                        status: "succeeded",
                        prompt: "draw",
                        attempts: 1,
                        clientContext: { batchIndex: 1, batchCount: 2 },
                        resultJson: JSON.stringify({ images: [{ dataUrl: "https://cdn.example/1.png" }] }),
                        createdAt: "2026-01-01",
                        updatedAt: "2026-01-01",
                    };
                },
                waitTask: async (_id, opts) => opts!.initialTask!,
            },
        );
        const byId = new Map(updates.map((task) => [task.id, task.clientContext?.batchIndex]));
        expect(byId.get("task-0")).toBe(0);
        expect(byId.get("task-1")).toBe(1);
    });
});

describe("Phase 1B: Task text SSE recovery, retryable HTTP errors & stalled read timeout", () => {
    const runningTask: GenerationTask = {
        id: "text-task-1",
        type: "canvas_text",
        status: "running",
        prompt: "write",
        textDraft: "Hello",
        attempts: 1,
        createdAt: "2026-01-01",
        updatedAt: "2026-01-01",
    };

    test("does not duplicate pre-seeded textDraft when replaying from sequence 1 and retries transient 503/429 before succeeding", async () => {
        const texts: string[] = [];
        let attempts = 0;
        apiClient.defaults.adapter = async (config) => ({
            config,
            status: 200,
            statusText: "OK",
            headers: {},
            data: { code: 0, data: { ...runningTask, status: "succeeded" }, msg: "ok" },
        });
        globalThis.fetch = (async () => {
            attempts += 1;
            if (attempts === 1) return new Response(JSON.stringify({ msg: "upstream busy" }), { status: 503 });
            if (attempts === 2) return new Response(JSON.stringify({ msg: "rate limited" }), { status: 429 });
            const sse = ['id: 1\nevent: delta\ndata: {"sequence":1,"content":"Hello"}\n\n', 'id: 2\nevent: delta\ndata: {"sequence":2,"content":" world"}\n\n', 'event: terminal\ndata: {"finalText":"Hello world"}\n\n'].join("");
            return new Response(sse, { headers: { "content-type": "text/event-stream" } });
        }) as typeof fetch;

        const done = await waitForGenerationTask(runningTask.id, {
            initialTask: runningTask,
            useTextEvents: true,
            intervalMs: 1,
            timeoutMs: 2000,
            onTextDelta: (text) => texts.push(text),
        });
        expect(done.status).toBe("succeeded");
        expect(attempts).toBe(3);
        expect(texts).toEqual(["Hello", "Hello world"]);
    });

    test("fails immediately on non-retryable 403 without retrying", async () => {
        let attempts = 0;
        globalThis.fetch = (async () => {
            attempts += 1;
            return new Response(JSON.stringify({ msg: "forbidden" }), { status: 403 });
        }) as typeof fetch;

        await expect(
            waitForGenerationTask(runningTask.id, {
                initialTask: runningTask,
                useTextEvents: true,
                intervalMs: 1,
                timeoutMs: 1000,
            }),
        ).rejects.toThrow("forbidden");
        expect(attempts).toBe(1);
    });

    test("aborts a stalled SSE stream bounded by timeoutMs and cancels the reader", async () => {
        let cancelled = false;
        globalThis.fetch = (async () => {
            return new Response(
                new ReadableStream({
                    start() {},
                    cancel() {
                        cancelled = true;
                    },
                }),
                { headers: { "content-type": "text/event-stream" } },
            );
        }) as typeof fetch;

        await expect(
            waitForGenerationTask(runningTask.id, {
                initialTask: runningTask,
                useTextEvents: true,
                intervalMs: 5,
                timeoutMs: 60,
            }),
        ).rejects.toThrow("超时");
        expect(cancelled).toBe(true);
    });
});

describe("Phase 1B: image-streaming session isolation, reader cleanup & Claude tool_use parsing", () => {
    function claudeConfig(): AiConfig {
        const channel = createModelChannel({
            id: "cl",
            name: "Claude",
            baseUrl: "https://claude.example/v1",
            apiKey: "sk-test",
            apiFormat: "claude",
            models: ["claude-sonnet"],
        });
        return { ...defaultConfig, channels: [channel], model: "cl::claude-sonnet", textModel: "cl::claude-sonnet" };
    }

    test("requestStreamingClaude collects multi-line data frames, handles input_json_delta safely without crashing, and sends X-Canvas-Expected-User", async () => {
        let expectedUserHeader: string | null = null;
        globalThis.fetch = (async (_url, init) => {
            expectedUserHeader = new Headers(init?.headers).get("X-Canvas-Expected-User");
            const sse = [
                'event: content_block_delta\ndata: {"type":"content_block_delta","index":9,"delta":{"type":"input_json_delta","partial_json":"orphan"}}\n\n',
                'event: content_block_start\ndata: {"type":"content_block_start",\ndata: "index":1,"content_block":{"type":"tool_use","id":"call_1","name":"lookup"}}\n\n',
                'event: content_block_delta\ndata: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\\"q\\":\\"ok\\"}"}}\n\n',
                'event: content_block_delta\ndata: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Done"}}\n\n',
            ].join("");
            return new Response(sse, { headers: { "content-type": "text/event-stream" } });
        }) as typeof fetch;

        const result = await requestStreamingClaude(claudeConfig(), { model: "claude-sonnet", messages: [] });
        expect(expectedUserHeader).toBe("user-stream");
        expect(result.content).toBe("Done");
        expect(result.toolCalls).toEqual([{ id: "call_1", type: "function", function: { name: "lookup", arguments: '{"q":"ok"}' } }]);
    });

    test("requestStreamingResponse aborts and cancels reader on account switch", async () => {
        let cancelled = false;
        let seenSignal: AbortSignal | undefined;
        globalThis.fetch = (async (_url, init) => {
            seenSignal = init?.signal ?? undefined;
            return new Response(
                new ReadableStream({
                    start() {},
                    cancel() {
                        cancelled = true;
                    },
                }),
                { headers: { "content-type": "text/event-stream" } },
            );
        }) as typeof fetch;

        const channel = createModelChannel({ id: "oa", name: "OpenAI", baseUrl: "https://openai.example/v1", apiKey: "sk-test", models: ["gpt-5"] });
        const config: AiConfig = { ...defaultConfig, channels: [channel], model: "oa::gpt-5" };
        const pending = requestStreamingResponse(config, { model: "gpt-5" });
        await new Promise((resolve) => setTimeout(resolve, 10));
        setActiveUserScope("other-user");
        await expect(pending).rejects.toMatchObject({ name: "AbortError" });
        expect(seenSignal?.aborted).toBe(true);
        expect(cancelled).toBe(true);
    });
});

describe("Phase 1B: resources float rounding & direct S3 session abort + payments AbortSignal", () => {
    test("rounds float width/height/durationMs in session upload and importResourceFromUrl", async () => {
        const payloads: Array<{ url: string; body: Record<string, unknown> }> = [];
        const size = 3 * 1024 * 1024;
        apiClient.defaults.adapter = async (config) => {
            const parsed = typeof config.data === "string" ? (JSON.parse(config.data) as Record<string, unknown>) : {};
            payloads.push({ url: String(config.url), body: parsed });
            if (config.url === "/resources/import") {
                return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data: { resource: { id: "imp-r", kind: "video", status: "ready", publicUrl: "", size: 1 } } } };
            }
            if (config.url === "/resources/uploads") {
                return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data: { uploadId: "u1", mode: "server-chunks", chunkSize: size, chunkCount: 1 } } };
            }
            if (config.url?.includes("/chunks/")) {
                return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data: { index: 0 } } };
            }
            if (config.url?.endsWith("/complete")) {
                return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data: { resource: { id: "sess-r", kind: "video", status: "ready", publicUrl: "", size } } } };
            }
            throw new Error(`Unexpected ${config.url}`);
        };

        await importResourceFromUrl("https://cdn.example/v.mp4", "video", { width: 1920.4, height: 1080.7, durationMs: 4321.6 });
        await uploadResourceFile(new Blob([new Uint8Array(size)], { type: "video/mp4" }), "video", { fileName: "v.mp4", width: 1280.6, height: 720.2, durationMs: 9999.9 });

        const importReq = payloads.find((p) => p.url === "/resources/import");
        const sessionReq = payloads.find((p) => p.url === "/resources/uploads");
        expect(importReq?.body).toMatchObject({ width: 1920, height: 1081, durationMs: 4322 });
        expect(sessionReq?.body).toMatchObject({ width: 1281, height: 720, durationMs: 10000 });
    });

    test("aborts in-flight direct-s3 XHR upload immediately when user session switches", async () => {
        const size = 3 * 1024 * 1024;
        let xhrAborted = false;
        let xhrStarted!: () => void;
        const xhrStartedPromise = new Promise<void>((resolve) => {
            xhrStarted = resolve;
        });

        class HangingXHR {
            timeout = 0;
            status = 0;
            upload: { onprogress?: (event: { lengthComputable: boolean; loaded: number }) => void } = {};
            onload: (() => void) | null = null;
            onerror: (() => void) | null = null;
            ontimeout: (() => void) | null = null;
            onabort: (() => void) | null = null;
            open() {}
            setRequestHeader() {}
            getResponseHeader() {
                return "";
            }
            abort() {
                xhrAborted = true;
                this.onabort?.();
            }
            send() {
                xhrStarted();
            }
        }
        Object.defineProperty(globalThis, "XMLHttpRequest", { configurable: true, writable: true, value: HangingXHR });
        apiClient.defaults.adapter = async (config) => {
            if (config.url === "/resources/uploads") {
                return {
                    config,
                    status: 200,
                    statusText: "OK",
                    headers: {},
                    data: {
                        code: 0,
                        data: {
                            uploadId: "up-s3-abort",
                            mode: "direct-s3",
                            chunkSize: size,
                            chunkCount: 1,
                            direct: { multipart: false, partSize: size, partCount: 1, concurrency: 1, putUrl: "https://s3.example/put" },
                        },
                    },
                };
            }
            return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data: {} } };
        };

        const uploading = uploadResourceFile(new Blob([new Uint8Array(size)]), "video", { fileName: "abort.mp4" });
        await xhrStartedPromise;
        setActiveUserScope("switched-user");
        await expect(uploading).rejects.toMatchObject({ name: "AbortError" });
        expect(xhrAborted).toBe(true);
    });

    test("payment order APIs forward AbortSignal to transport", async () => {
        const seenSignals: Array<AbortSignal | undefined> = [];
        const resolvers: Array<() => void> = [];
        apiClient.defaults.adapter = async (config) => {
            seenSignals.push(config.signal as AbortSignal | undefined);
            await new Promise<void>((resolve) => resolvers.push(resolve));
            return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data: { order: { id: "ord-1" } } } };
        };
        const controller = new AbortController();
        const calls = [getPaymentOrder("ord-1", controller.signal), queryPaymentOrder("ord-1", controller.signal), closePaymentOrder("ord-1", controller.signal), refreshPaymentCheckout("ord-1", controller.signal)];
        await new Promise((resolve) => setTimeout(resolve, 0));

        expect(seenSignals).toHaveLength(4);
        expect(seenSignals.every((sig) => Boolean(sig) && !sig!.aborted)).toBe(true);
        controller.abort();
        expect(seenSignals.every((sig) => sig!.aborted)).toBe(true);
        for (const resolve of resolvers) resolve();
        const settled = await Promise.allSettled(calls);
        expect(settled.every((item) => item.status === "rejected" && (item.reason as { name?: string })?.name === "AbortError")).toBe(true);
    });
});
