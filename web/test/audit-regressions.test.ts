import { afterEach, describe, expect, test } from "bun:test";

import { resolveCanvasConnectionTarget } from "@/lib/canvas/canvas-connection-hit";
import { buildCanvasSpatialIndex, canvasNodeBounds } from "@/lib/canvas/canvas-spatial-index";
import { applyAgentEvent, upsertTextMessage } from "@/lib/canvas/cloud-agent-events";
import { parseAssetStorageDocumentRecovering } from "@/lib/asset-storage-revision";
import { captureUserSession, setActiveUserScope } from "@/lib/user-scope";
import { requestStreamingResponse } from "@/services/api/image-streaming";
import { uploadImage } from "@/services/image-storage";
import { resetRemoteUserDataSyncState, deleteCanvasProjectsWithRemoteSync, initializeRemoteUserDataSession } from "@/services/user-data-sync";
import { apiClient } from "@/services/api/request";
import { clearResourceAccessCache, getResourceAccess } from "@/services/api/resources";
import { createCanvasRealtimeClient } from "@/services/canvas-realtime-client";
import { CreationHistorySync, type HistorySyncStatus } from "@/services/creation-history-sync";
import { rebaseCanvasProjects, type CanvasStorageDocument } from "@/lib/canvas/canvas-storage-revision";
import { useCanvasHistoryStore } from "@/stores/canvas/use-canvas-history-store";
import { useCanvasStore } from "@/stores/canvas/use-canvas-store";
import { createModelChannel, defaultConfig } from "@/stores/use-config-store";
import { bootstrapAppearance } from "@/services/appearance-bootstrap";
import { DEFAULT_PUBLIC_APPEARANCE, useAppearanceStore } from "@/stores/use-appearance-store";
import { CanvasNodeType, type CanvasNodeData } from "@/types/canvas";

const originalScope = captureUserSession().userId;
const originalFetch = globalThis.fetch;
const originalAdapter = apiClient.defaults.adapter;

afterEach(() => {
    setActiveUserScope(originalScope);
    globalThis.fetch = originalFetch;
    apiClient.defaults.adapter = originalAdapter;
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
        const response = new Response("not found", { status: 404 });
        globalThis.fetch = (async () => response) as unknown as typeof fetch;

        await expect(uploadImage("https://example.com/missing.png")).rejects.toThrow("读取图片失败（HTTP 404）");
        expect(response.bodyUsed).toBe(false);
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

describe("Wave 3 frontend audit regressions", () => {
    test("deleteCanvasProjectsWithRemoteSync throws on account switch without recording deleted projects", async () => {
        resetRemoteUserDataSyncState();
        setActiveUserScope("user-delete-a");
        captureUserSession();
        useCanvasStore.setState({
            projects: [
                {
                    id: "proj-switch-1",
                    title: "To Delete",
                    createdAt: "2026-12-18T00:00:00.000Z",
                    updatedAt: "2026-12-18T00:00:00.000Z",
                    nodes: [],
                    connections: [],
                    chatSessions: [],
                    activeChatId: null,
                },
            ],
        });
        const deletedBefore = useCanvasHistoryStore.getState().deletedProjects.length;
        apiClient.defaults.adapter = async (config) => {
            if ((config.method || "").toLowerCase() === "delete") {
                setActiveUserScope("user-delete-b");
                captureUserSession();
                return { status: 200, statusText: "OK", headers: {}, config, data: { code: 0, msg: "ok", data: {} } };
            }
            return {
                status: 200,
                statusText: "OK",
                headers: {},
                config,
                data: { code: 0, msg: "ok", data: { projects: [], assets: [], items: [], hasMore: false } },
            };
        };
        await initializeRemoteUserDataSession("user-delete-a").catch(() => undefined);

        await expect(deleteCanvasProjectsWithRemoteSync(["proj-switch-1"])).rejects.toThrow("账号已切换");
        expect(useCanvasHistoryStore.getState().deletedProjects.length).toBe(deletedBefore);
        resetRemoteUserDataSyncState();
    });

    test("enqueueResourceAccess forceRefresh bumps coalesced refreshEpoch instead of throwing stale abort", async () => {
        clearResourceAccessCache();
        setActiveUserScope("user-access-1");
        captureUserSession();
        apiClient.defaults.adapter = async (config) => {
            const payloads = JSON.parse(String(config.data || "[]")) as Array<{ resourceId: string }>;
            return {
                status: 200,
                statusText: "OK",
                headers: {},
                config,
                data: {
                    code: 0,
                    msg: "ok",
                    data: {
                        items: payloads.map((item) => ({
                            resourceId: item.resourceId,
                            access: {
                                url: `https://cdn.example.com/${item.resourceId}.png`,
                                expiresAt: new Date(Date.now() + 60_000).toISOString(),
                            },
                        })),
                    },
                },
            };
        };

        const first = getResourceAccess("resource:res-coalesce-1", "display", "original");
        const forced = getResourceAccess("resource:res-coalesce-1", "display", "original", "", { forceRefresh: true });
        const [resA, resB] = await Promise.all([first, forced]);
        expect(resA.url).toBe("https://cdn.example.com/res-coalesce-1.png");
        expect(resB.url).toBe("https://cdn.example.com/res-coalesce-1.png");
    });

    test("canvas realtime client resumeFromEnvironment runs watchdog inspect when socket stays open", () => {
        const listeners = new Map<string, Array<(event?: unknown) => void>>();
        const prevWindow = globalThis.window;
        (globalThis as unknown as { window: Record<string, unknown> }).window = {
            addEventListener: (name: string, fn: (event?: unknown) => void) => {
                listeners.set(name, [...(listeners.get(name) || []), fn]);
            },
            removeEventListener: (name: string, fn: (event?: unknown) => void) => {
                listeners.set(
                    name,
                    (listeners.get(name) || []).filter((item) => item !== fn),
                );
            },
        };
        try {
            let closeCalls = 0;
            const fakeSocket = {
                readyState: 1,
                bufferedAmount: 0,
                send: () => {},
                close: () => {
                    closeCalls++;
                },
                addEventListener: () => {},
                removeEventListener: () => {},
            } as unknown as WebSocket;

            let nowMs = 1_000;
            const client = createCanvasRealtimeClient({
                url: "wss://example.com/ws",
                socket: () => fakeSocket,
                now: () => nowMs,
            });
            const unsubscribe = client.subscribe(() => {});
            nowMs = 50_000;
            for (const fn of listeners.get("online") || []) fn();
            expect(closeCalls).toBe(1);
            unsubscribe();
            client.close();
        } finally {
            (globalThis as unknown as { window: typeof globalThis.window }).window = prevWindow;
        }
    });

    test("CreationHistorySync recovers after write failure and continues partial deletes", async () => {
        let shouldFailWrite = false;
        const deletedSynced: string[] = [];
        const statuses: HistorySyncStatus[] = [];
        const sync = new CreationHistorySync({
            read: async () => null,
            readLegacy: async () => [],
            write: async () => {
                if (shouldFailWrite) {
                    shouldFailWrite = false;
                    throw new Error("disk temporarily busy");
                }
            },
            api: {
                list: async () => ({ items: [], next: "" }),
                get: async (id) => ({ id, title: id, canvasId: "", updatedAt: "2026-12-18T00:00:00Z", revision: 1, metadataRevision: 1, messages: [] }),
                sync: async (id, mutation) => {
                    if (mutation.delete && id === "conv-fail") {
                        throw new Error("network blip");
                    }
                    if (mutation.delete) deletedSynced.push(id);
                    return { id, title: id, canvasId: "", updatedAt: "2026-12-18T00:00:00Z", revision: 2, metadataRevision: 2, deleted: Boolean(mutation.delete), messages: [] };
                },
            },
            prepare: async () => ({}),
            active: () => true,
            cloud: true,
            onChange: () => {},
            onStatus: (status) => {
                statuses.push(status);
            },
        });

        await sync.remove("conv-fail", []);
        await sync.remove("conv-ok", []);
        shouldFailWrite = true;
        await expect(sync.save([])).rejects.toThrow("disk temporarily busy");
        await sync.sync();
        expect(deletedSynced).toEqual(["conv-ok"]);
        expect(statuses.at(-1)).toMatchObject({ phase: "error", message: "network blip" });
    });

    test("rebaseCanvasProjects merges local deletions while preserving concurrent durable edits", () => {
        const baseProj = {
            id: "p1",
            title: "Project 1",
            createdAt: "2026-12-18T00:00:00Z",
            updatedAt: "2026-12-18T00:00:00Z",
            nodes: [{ id: "n1", title: "Node 1", type: CanvasNodeType.Text, position: { x: 0, y: 0 }, width: 100, height: 100 }],
            connections: [],
            chatSessions: [],
            activeChatId: null,
        };
        const durableProj = {
            ...baseProj,
            nodes: [baseProj.nodes[0], { id: "n2", title: "Durable Node", type: CanvasNodeType.Text, position: { x: 50, y: 0 }, width: 100, height: 100 }],
        };
        const document: CanvasStorageDocument = {
            state: { projects: [durableProj] },
            version: 1,
            storageRevision: 5,
            tombstones: { projects: {}, nodes: {}, connections: {}, sessions: {}, messages: {} },
        };
        const localProj = { ...baseProj, nodes: [] };
        const result = rebaseCanvasProjects({
            document,
            baseProjects: [baseProj],
            localProjects: [localProj],
            baseRevision: 5,
        });
        expect(result.conflicts).toEqual([]);
        expect(result.document.storageRevision).toBe(6);
        expect(result.document.state.projects[0]?.nodes.map((n) => n.id)).toEqual(["n2"]);
        expect(result.document.tombstones.nodes.p1?.n1).toBe(6);
    });
});

describe("Wave 4 frontend audit regressions", () => {
    test("bootstrapAppearance preserves existing store appearance when fetch fails", async () => {
        const previous = useAppearanceStore.getState().appearance;
        useAppearanceStore.setState({
            appearance: { ...DEFAULT_PUBLIC_APPEARANCE, brandName: "Custom Brand", brandSlug: "custom-brand" },
        });
        try {
            const result = await bootstrapAppearance(async () => {
                throw new Error("network unavailable");
            });
            expect(result.brandName).toBe("Custom Brand");
            expect(useAppearanceStore.getState().appearance.brandName).toBe("Custom Brand");
        } finally {
            useAppearanceStore.setState({ appearance: previous });
        }
    });
});
