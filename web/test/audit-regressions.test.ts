import { afterEach, describe, expect, test } from "bun:test";

import { resolveCanvasConnectionTarget } from "@/lib/canvas/canvas-connection-hit";
import { buildCanvasSpatialIndex, canvasNodeBounds } from "@/lib/canvas/canvas-spatial-index";
import { applyAgentEvent, upsertTextMessage } from "@/lib/canvas/cloud-agent-events";
import { parseAssetStorageDocumentRecovering } from "@/lib/asset-storage-revision";
import { captureUserSession, setActiveUserScope } from "@/lib/user-scope";
import { requestStreamingResponse } from "@/services/api/image-streaming";
import { uploadImage } from "@/services/image-storage";
import { resetRemoteUserDataSyncState } from "@/services/user-data-sync";
import { createModelChannel, defaultConfig } from "@/stores/use-config-store";
import { CanvasNodeType, type CanvasNodeData } from "@/types/canvas";

const originalFetch = globalThis.fetch;

afterEach(() => {
    globalThis.fetch = originalFetch;
});

describe("Wave 1 frontend audit regressions", () => {
    test("createModelChannel preserves modelAliases and transport routing metadata", () => {
        const channel = createModelChannel({
            id: "relay-1",
            name: "Custom Relay",
            baseUrl: "https://api.example.com/v1",
            models: ["model-a"],
            modelAliases: { "model-a": "upstream-a" },
            mediaTransport: "gateway",
            proxyUrl: "https://proxy.example.com",
            catalogProviderId: "cat-1",
            capabilities: ["image", "video"],
            concurrencyLimit: 6,
        });

        expect(channel.modelAliases).toEqual({ "model-a": "upstream-a" });
        expect(channel.mediaTransport).toBe("gateway");
        expect(channel.proxyUrl).toBe("https://proxy.example.com");
        expect(channel.catalogProviderId).toBe("cat-1");
        expect(channel.capabilities).toEqual(["image", "video"]);
        expect(channel.concurrencyLimit).toBe(6);
    });

    test("requestStreamingResponse throws AbortError when caller signal aborts mid-stream", async () => {
        const callerController = new AbortController();
        const stream = new ReadableStream<Uint8Array>({
            start(controller) {
                controller.enqueue(new TextEncoder().encode('data: {"type":"response.output_text.delta","delta":"partial"}\n\n'));
                setTimeout(() => {
                    callerController.abort();
                }, 15);
            },
        });
        globalThis.fetch = (async () =>
            new Response(stream, {
                status: 200,
                headers: { "content-type": "text/event-stream" },
            })) as unknown as typeof fetch;

        const config = {
            ...defaultConfig,
            baseUrl: "https://api.example.com/v1",
            apiKey: "test-key",
            model: "test-model",
            channels: [],
        };

        let caught: unknown;
        try {
            await requestStreamingResponse(config, { model: "test-model", input: "hi" }, undefined, { signal: callerController.signal });
        } catch (error) {
            caught = error;
        }
        expect(caught).toBeInstanceOf(DOMException);
        expect((caught as DOMException).name).toBe("AbortError");
    });

    test("uploadImage rejects non-ok HTTP fetch responses before creating a Blob", async () => {
        setActiveUserScope("user-test-upload");
        captureUserSession();
        globalThis.fetch = (async () => new Response("not found", { status: 404 })) as unknown as typeof fetch;

        await expect(uploadImage("https://example.com/missing.png")).rejects.toThrow("读取图片失败：HTTP 404");
    });

    test("resolveCanvasConnectionTarget honors spatialIndex and hiddenNodeIds", () => {
        const visible: CanvasNodeData = { id: "visible", title: "Visible", type: CanvasNodeType.Text, position: { x: 100, y: 200 }, width: 300, height: 200 };
        const hidden: CanvasNodeData = { id: "hidden", title: "Hidden", type: CanvasNodeType.Text, position: { x: 100, y: 200 }, width: 300, height: 200 };
        const nodes = [hidden, visible];
        const spatialIndex = buildCanvasSpatialIndex(nodes.map((node) => ({ id: node.id, bounds: canvasNodeBounds(node), value: node.id })));
        const nodeById = new Map(nodes.map((node) => [node.id, node]));

        const result = resolveCanvasConnectionTarget({
            nodes,
            nodeById,
            hiddenNodeIds: new Set(["hidden"]),
            spatialIndex,
            current: { nodeId: "source", handleType: "source" },
            point: { x: 90, y: 300 },
            radius: 30,
            bodyNodeId: "hidden",
            scriptScrollTopById: {},
            canConnect: () => true,
        });

        expect(result.nodeId).toBe("visible");
    });

    test("resetRemoteUserDataSyncState clears state cleanly without throwing", () => {
        expect(() => resetRemoteUserDataSyncState()).not.toThrow();
    });

    test("parseAssetStorageDocumentRecovering preserves valid assets beside a corrupt sibling", () => {
        const validAsset = {
            id: "asset-ok",
            kind: "image",
            title: "OK",
            coverUrl: "",
            tags: [],
            createdAt: "2026-08-29T00:00:00.000Z",
            updatedAt: "2026-08-29T00:00:00.000Z",
            data: { dataUrl: "opaque://ok", width: 10, height: 10, bytes: 1, mimeType: "image/png" },
        };
        const corruptAsset = { id: "asset-bad", kind: "image" };
        const recovered = parseAssetStorageDocumentRecovering(
            JSON.stringify({
                state: { assets: [validAsset, corruptAsset] },
                version: 1,
                storageRevision: 3,
                tombstones: { assets: {} },
            }),
        );
        expect(recovered.document.state.assets.map((item) => item.id)).toEqual(["asset-ok"]);
        expect(recovered.invalid).toHaveLength(1);
    });
});

describe("Wave 2 frontend audit regressions", () => {
    test("upsertTextMessage sets reasoning in a single pass without cloning unrelated messages", () => {
        const other = { id: "msg-other", role: "user" as const, text: "hi" };
        const first = upsertTextMessage([other], "r-1", "step 1", true, true);
        expect(first[0]).toBe(other);
        expect(first[1]).toEqual({ id: "r-1", role: "assistant", text: "step 1", streaming: true, reasoning: true });

        const second = upsertTextMessage(first, "r-1", " -> step 2", true, true);
        expect(second[0]).toBe(other);
        expect(second[1]).toEqual({ id: "r-1", role: "assistant", text: "step 1 -> step 2", streaming: true, reasoning: true });

        const noop = upsertTextMessage([other, { id: "r-1", role: "assistant", text: "done", streaming: false, reasoning: true }], "r-1", "done", false, true);
        expect(noop[1].reasoning).toBe(true);
    });

    test("applyAgentEvent handles reasoning_delta directly without losing reasoning flag", () => {
        let messages: Parameters<typeof upsertTextMessage>[0] = [];
        applyAgentEvent(
            {
                eventId: "ev-1",
                runId: "run-1",
                seq: 1,
                type: "reasoning_delta",
                payload: { messageId: "think-1", text: "analyzing..." },
                createdAt: "2026-12-18T00:00:00Z",
            },
            (updater) => {
                messages = typeof updater === "function" ? updater(messages) : updater;
            },
            () => {},
            () => {},
        );
        expect(messages).toHaveLength(1);
        expect(messages[0]).toMatchObject({ id: "think-1", role: "assistant", text: "analyzing...", streaming: true, reasoning: true });
    });
});
