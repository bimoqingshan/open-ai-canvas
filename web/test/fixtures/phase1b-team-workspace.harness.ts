import { afterAll, expect, test } from "bun:test";
import { Window } from "happy-dom";

const dom = new Window({ url: "http://localhost/teams/team-alpha/create" });
Object.assign(globalThis, {
    window: dom,
    document: dom.document,
    CustomEvent: dom.CustomEvent,
    localStorage: dom.localStorage,
});

const { setActiveUserScope } = await import("@/lib/user-scope");
const { apiClient } = await import("@/services/api/request");
const { runBackendGenerationTaskBatch } = await import("@/services/api/generation-task");
const { subscribeAgentEvents } = await import("@/services/api/agent");
const { createModelChannel, defaultConfig } = await import("@/stores/use-config-store");

const originalFetch = globalThis.fetch;

afterAll(async () => {
    globalThis.fetch = originalFetch;
    await dom.happyDOM.abort();
});

test("Team Workspace batch generation confirms once and uses unique per-batch idempotency keys without 400 collision", async () => {
    setActiveUserScope("member-1");
    let confirmCalls = 0;
    let confirmMessage = "";
    dom.confirm = (message?: string) => {
        confirmCalls += 1;
        confirmMessage = String(message || "");
        return true;
    };

    const quoteCalls: unknown[] = [];
    const submittedBodies: Array<{ idempotencyKey?: string; maxChargeMicrocredits?: number; input?: { metadata?: Record<string, unknown> } }> = [];
    let taskSeq = 0;
    apiClient.defaults.adapter = async (config) => {
        if (config.url === "/teams/team-alpha/workspace/tasks/quote") {
            quoteCalls.push(JSON.parse(String(config.data)));
            return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data: { maxChargeMicrocredits: 2_000_000 }, msg: "ok" } };
        }
        if (config.url === "/teams/team-alpha/workspace/tasks" && config.method === "post") {
            const parsed = JSON.parse(String(config.data)) as { idempotencyKey?: string; maxChargeMicrocredits?: number; input?: { metadata?: Record<string, unknown> } };
            submittedBodies.push(parsed);
            const id = `task-${++taskSeq}`;
            return {
                config,
                status: 200,
                statusText: "OK",
                headers: {},
                data: {
                    code: 0,
                    data: {
                        id,
                        type: "canvas_image",
                        status: "succeeded",
                        prompt: "cat",
                        attempts: 1,
                        resultJson: JSON.stringify({ images: [{ dataUrl: `/api/resources/${id}/file` }] }),
                        createdAt: "2026-01-01",
                        updatedAt: "2026-01-01",
                    },
                    msg: "ok",
                },
            };
        }
        if (config.url?.startsWith("/teams/team-alpha/workspace/tasks/") && config.method === "get") {
            const id = config.url.split("/").pop()!;
            return {
                config,
                status: 200,
                statusText: "OK",
                headers: {},
                data: {
                    code: 0,
                    data: {
                        id,
                        type: "canvas_image",
                        status: "succeeded",
                        prompt: "cat",
                        attempts: 1,
                        resultJson: JSON.stringify({ images: [{ dataUrl: `/api/resources/${id}/file` }] }),
                        createdAt: "2026-01-01",
                        updatedAt: "2026-01-01",
                    },
                    msg: "ok",
                },
            };
        }
        throw new Error(`Unexpected request: ${config.method} ${config.url}`);
    };

    const systemChannel = createModelChannel({
        id: "sys",
        name: "System",
        baseUrl: "/api/sys",
        apiKey: "system",
        scope: "system",
        models: ["img-model"],
        modelCosts: [{ model: "img-model", capability: "image", logicalModelId: "lm-img", billingMode: "fixed_request", unitPriceMicrocredits: 2_000_000 }],
    });
    const config = { ...defaultConfig, channels: [systemChannel], model: "sys::img-model", imageModel: "sys::img-model" };

    const results = await runBackendGenerationTaskBatch({
        mode: "image",
        prompt: "a cute cat",
        config,
        count: 3,
        metadata: { messageId: "msg-batch-1" },
        retryContextsByBatchIndex: [
            { retryOf: "old-0", attemptGroupId: "grp-1", clientOperationId: "op-retry-0" },
            { retryOf: "old-1", attemptGroupId: "grp-1", clientOperationId: "op-retry-1" },
            { retryOf: "old-2", attemptGroupId: "grp-1", clientOperationId: "op-retry-2" },
        ],
    });

    expect(results.every((r) => r.status === "fulfilled")).toBe(true);
    expect(confirmCalls).toBe(1);
    expect(quoteCalls).toHaveLength(1);
    expect(confirmMessage).toContain("3");
    expect(confirmMessage).toContain("6");
    expect(submittedBodies).toHaveLength(3);
    expect(submittedBodies.map((b) => b.idempotencyKey).sort()).toEqual(["op-retry-0:batch:0", "op-retry-1:batch:1", "op-retry-2:batch:2"]);
    expect(submittedBodies.map((b) => b.input?.metadata?.retryOf).sort()).toEqual(["old-0", "old-1", "old-2"]);
    expect(submittedBodies.every((b) => b.input?.metadata?.attemptGroupId === "grp-1")).toBe(true);

    // Also test shared messageId without retryContexts -> unique :batch:N keys and single confirm cancellation.
    confirmCalls = 0;
    dom.confirm = () => {
        confirmCalls += 1;
        return false;
    };
    await expect(
        runBackendGenerationTaskBatch({
            mode: "image",
            prompt: "cancelled batch",
            config,
            count: 2,
            metadata: { messageId: "msg-cancel" },
        }),
    ).rejects.toMatchObject({ name: "AbortError" });
    expect(confirmCalls).toBe(1);
    expect(submittedBodies).toHaveLength(3);
});

test("subscribeAgentEvents sends session.userId (not team-suffixed session.scope) as X-Canvas-Expected-User", async () => {
    setActiveUserScope("member-1");
    let capturedHeader: string | null = null;
    globalThis.fetch = (async (_input, init) => {
        capturedHeader = new Headers(init?.headers).get("X-Canvas-Expected-User");
        return new Response(new ReadableStream({ start() {} }), { headers: { "Content-Type": "text/event-stream" } });
    }) as typeof fetch;

    const stop = subscribeAgentEvents("run-team-1", () => {});
    await new Promise((resolve) => setTimeout(resolve, 10));
    stop();

    expect(capturedHeader).toBe("member-1");
});
