import { afterAll, expect, test } from "bun:test";
import localforage from "localforage";
import { Window } from "happy-dom";
import type { CanvasProject } from "@/stores/canvas/use-canvas-store";
import { CanvasNodeType, type CanvasConnection, type CanvasNodeData, type ViewportTransform } from "@/types/canvas";

const dom = new Window({ url: "http://localhost/" });
for (const [key, value] of Object.entries({
    window: dom,
    document: dom.document,
    navigator: dom.navigator,
    localStorage: dom.localStorage,
    HTMLElement: dom.HTMLElement,
    Node: dom.Node,
    Event: dom.Event,
    CustomEvent: dom.CustomEvent,
    getComputedStyle: dom.getComputedStyle.bind(dom),
    IS_REACT_ACT_ENVIRONMENT: true,
})) {
    Object.defineProperty(globalThis, key, { configurable: true, writable: true, value });
}

const disk = new Map<string, unknown>();
localforage.getItem = (async (key: string) => structuredClone(disk.get(key) ?? null)) as typeof localforage.getItem;
localforage.setItem = (async (key: string, value: unknown) => {
    disk.set(key, structuredClone(value));
    return value;
}) as typeof localforage.setItem;
localforage.removeItem = (async (key: string) => {
    disk.delete(key);
}) as typeof localforage.removeItem;

const React = await import("react");
const { act, useRef, useState } = React;
const { createRoot } = await import("react-dom/client");
const { createMemoryRouter, RouterProvider } = await import("react-router");
const { App } = await import("antd");
const { apiClient } = await import("@/services/api/request");
const { applyUserSession, suspendUserSession } = await import("@/lib/user-session");
const { CANVAS_STORE_KEY, flushCanvasStorePersistence, useCanvasStore } = await import("@/stores/canvas/use-canvas-store");
const { useUserStore } = await import("@/stores/use-user-store");
const { canvasAppearanceForTheme } = await import("@/lib/canvas/canvas-appearance");
const { useCanvasProjectLifecycle } = await import("@/pages/canvas/use-canvas-project-lifecycle");
const { resetRemoteUserDataSync, initializeRemoteUserDataSession } = await import("@/services/user-data-sync");

afterAll(async () => {
    await flushCanvasStorePersistence();
    suspendUserSession();
    await dom.happyDOM.abort();
});

function makeProject(id: string, nodes: CanvasNodeData[], revision = 1): CanvasProject {
    return {
        id,
        revision,
        title: "Recovered Canvas",
        createdAt: "2026-01-01T00:00:00.000Z",
        updatedAt: "2026-01-01T00:00:00.000Z",
        nodes,
        connections: [],
        chatSessions: [],
        activeChatId: null,
        backgroundMode: "dots",
        showImageInfo: false,
        viewport: { x: 0, y: 0, k: 1 },
        previsScenes: [],
    };
}

function makeNode(id: string, x = 0): CanvasNodeData {
    return {
        id,
        type: CanvasNodeType.Text,
        title: id,
        position: { x, y: 0 },
        width: 200,
        height: 100,
    };
}

test("applyUserSession preserves crash-recovered localStorage canvas journal when IndexedDB is empty", async () => {
    disk.clear();
    dom.localStorage.clear();
    const userId = "journal-recovery-user";
    const recovered = makeProject("canvas-recovered", [makeNode("n1", 42)], 0);
    // Simulate a browser crash right after writing the synchronous localStorage journal,
    // before the 400ms debounced IndexedDB commit ever wrote CANVAS_STORE_KEY.
    dom.localStorage.setItem(
        `yingce:canvas_store_journal:user:${encodeURIComponent(userId)}:tab-crashed`,
        JSON.stringify({
            version: 1,
            name: CANVAS_STORE_KEY,
            scope: userId,
            writerId: "tab-crashed",
            token: 1,
            savedAt: "2026-01-01T00:00:01.000Z",
            baseRevision: 0,
            baseProjects: [],
            projects: [recovered],
        }),
    );

    apiClient.defaults.adapter = async (config) => {
        if (config.url === "/model-catalog") {
            return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data: { source: "system", channels: [] }, msg: "ok" } };
        }
        return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data: {}, msg: "ok" } };
    };

    await applyUserSession({
        user: { id: userId, username: userId, displayName: userId, role: "user", status: "active" },
    });

    expect(useCanvasStore.getState().projects.map((p) => p.id)).toEqual(["canvas-recovered"]);
    expect(
        useCanvasStore
            .getState()
            .openProject("canvas-recovered")
            ?.nodes.map((n) => n.id),
    ).toEqual(["n1"]);
});

test("cached canvas open preserves viewport, in-flight drag and undo stack when remote load matches or rebases cleanly when remote differs", async () => {
    disk.clear();
    dom.localStorage.clear();
    resetRemoteUserDataSync();

    const userId = "lifecycle-user";
    const cached = makeProject("canvas-live", [makeNode("node-a", 10)], 1);
    let remoteResponse: CanvasProject = structuredClone(cached);
    let releaseRemote!: () => void;
    let remoteGate = new Promise<void>((resolve) => {
        releaseRemote = resolve;
    });

    apiClient.defaults.adapter = async (config) => {
        if (config.url === "/model-catalog") {
            return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data: { source: "system", channels: [] }, msg: "ok" } };
        }
        if (config.url === "/canvas-projects/canvas-live" && config.method === "get") {
            await remoteGate;
            return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data: { project: structuredClone(remoteResponse) }, msg: "ok" } };
        }
        if (config.url?.includes("/sync-status")) {
            return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data: { revision: remoteResponse.revision, leases: [] }, msg: "ok" } };
        }
        return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data: {}, msg: "ok" } };
    };

    await applyUserSession({
        user: { id: userId, username: userId, displayName: userId, role: "user", status: "active" },
    });
    useCanvasStore.setState({ projects: [structuredClone(cached)], hydrated: true });
    await flushCanvasStorePersistence();
    await initializeRemoteUserDataSession(userId);
    useUserStore.getState().setHydrated(true);

    let resetCalls = 0;
    let syncRemoteCalls = 0;
    let latestState!: {
        nodes: CanvasNodeData[];
        viewport: ViewportTransform;
        nodesRef: React.MutableRefObject<CanvasNodeData[]>;
        viewportRef: React.MutableRefObject<ViewportTransform>;
        historyPausedRef: React.MutableRefObject<boolean>;
        setNodes: React.Dispatch<React.SetStateAction<CanvasNodeData[]>>;
        setViewport: React.Dispatch<React.SetStateAction<ViewportTransform>>;
        retryLoad: () => void;
    };

    function LifecycleHarness() {
        const [nodes, setNodes] = useState<CanvasNodeData[]>([]);
        const [connections, setConnections] = useState<CanvasConnection[]>([]);
        const [chatSessions, setChatSessions] = useState<CanvasProject["chatSessions"]>([]);
        const [activeChatId, setActiveChatId] = useState<string | null>(null);
        const [canvasAppearance, setCanvasAppearance] = useState(() => canvasAppearanceForTheme("light"));
        const [backgroundMode, setBackgroundMode] = useState<CanvasProject["backgroundMode"]>("dots");
        const [showImageInfo, setShowImageInfo] = useState(false);
        const [viewport, setViewport] = useState<ViewportTransform>({ x: 0, y: 0, k: 1 });
        const [projectLoaded, setProjectLoaded] = useState(false);
        const nodesRef = useRef<CanvasNodeData[]>([]);
        const connectionsRef = useRef<CanvasConnection[]>([]);
        const chatSessionsRef = useRef<CanvasProject["chatSessions"]>([]);
        const activeChatIdRef = useRef<string | null>(null);
        const viewportRef = useRef<ViewportTransform>({ x: 0, y: 0, k: 1 });
        const historyPausedRef = useRef(false);

        const lifecycle = useCanvasProjectLifecycle({
            projectId: "canvas-live",
            projectLoaded,
            nodes,
            connections,
            chatSessions,
            activeChatId,
            canvasAppearance,
            backgroundMode,
            showImageInfo,
            viewport,
            nodesRef,
            connectionsRef,
            chatSessionsRef,
            activeChatIdRef,
            viewportRef,
            historyPausedRef,
            setNodes,
            setConnections,
            setChatSessions,
            setActiveChatId,
            setCanvasAppearance,
            setBackgroundMode,
            setShowImageInfo,
            setViewport,
            setProjectLoaded,
            resetHistory: React.useCallback(() => {
                resetCalls += 1;
            }, []),
            syncRemoteHistory: React.useCallback(() => {
                syncRemoteCalls += 1;
            }, []),
            cleanupAssetImages: () => {},
            cleanupCanvasFiles: () => {},
        });
        latestState = { nodes, viewport, nodesRef, viewportRef, historyPausedRef, setNodes, setViewport, retryLoad: lifecycle.retryLoad };
        return null;
    }

    const router = createMemoryRouter([{ path: "/canvas/:id", element: <LifecycleHarness /> }], { initialEntries: ["/canvas/canvas-live"] });
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    try {
        await act(async () => {
            root.render(
                <App>
                    <RouterProvider router={router} />
                </App>,
            );
        });
        // Cached open already ran once.
        expect(resetCalls).toBe(1);
        expect(latestState.nodes.map((n) => n.id)).toEqual(["node-a"]);

        // Simulate user panning viewport (500ms debounced, not yet in store) and dragging node-a mid-flight.
        await act(async () => {
            latestState.historyPausedRef.current = true;
            const dragged = [{ ...latestState.nodesRef.current[0], position: { x: 250, y: 80 } }];
            latestState.nodesRef.current = dragged;
            latestState.setNodes(dragged);
            const panned = { x: 320, y: -140, k: 1.5 };
            latestState.viewportRef.current = panned;
            latestState.setViewport(panned);
        });

        // Case A: Remote load completes with identical content -> must NOT reset nodes, viewport, or history.
        releaseRemote();
        await act(async () => {
            await Bun.sleep(20);
        });
        expect(resetCalls).toBe(1);
        expect(syncRemoteCalls).toBe(0);
        expect(latestState.viewport).toEqual({ x: 320, y: -140, k: 1.5 });
        expect(latestState.nodes[0].position).toEqual({ x: 250, y: 80 });

        // Case B: Remote content differs (another device added node-remote) while user is still mid-drag with moved viewport.
        remoteResponse = makeProject("canvas-live", [makeNode("node-a", 10), makeNode("node-remote", 500)], 2);
        remoteGate = new Promise<void>((resolve) => {
            releaseRemote = resolve;
        });
        await act(async () => {
            latestState.retryLoad();
        });
        releaseRemote();
        await act(async () => {
            await Bun.sleep(20);
        });
        expect(resetCalls).toBe(1);
        expect(syncRemoteCalls).toBe(1);
        expect(latestState.viewport).toEqual({ x: 320, y: -140, k: 1.5 });
        expect(latestState.nodes.map((n) => n.id)).toEqual(["node-a", "node-remote"]);
        expect(latestState.nodes.find((n) => n.id === "node-a")?.position).toEqual({ x: 250, y: 80 });
    } finally {
        await act(async () => root.unmount());
        host.remove();
    }
});
