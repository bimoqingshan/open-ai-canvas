import { afterAll, expect, test } from "bun:test";
import { Window } from "happy-dom";
import { canvasAppearanceForTheme } from "@/lib/canvas/canvas-appearance";
import { CanvasNodeType, type CanvasConnection, type CanvasNodeData } from "@/types/canvas";
import type { CanvasHistorySnapshot } from "@/pages/canvas/use-canvas-history";

const dom = new Window({ url: "http://localhost/" });
for (const [key, value] of Object.entries({ window: dom, document: dom.document, navigator: dom.navigator, HTMLElement: dom.HTMLElement, Node: dom.Node, IS_REACT_ACT_ENVIRONMENT: true }))
    Object.defineProperty(globalThis, key, { configurable: true, writable: true, value });
const React = await import("react");
const { act } = React;
const { createRoot } = await import("react-dom/client");
const { useCanvasHistory } = await import("@/pages/canvas/use-canvas-history");
afterAll(() => dom.happyDOM.abort());

const makeNode = (id: string, title = id): CanvasNodeData => ({
    id,
    type: CanvasNodeType.Text,
    title,
    position: { x: 0, y: 0 },
    width: 200,
    height: 100,
});

const makeConnection = (id: string, fromNodeId: string, toNodeId: string): CanvasConnection => ({
    id,
    fromNodeId,
    toNodeId,
});

function setupHarness(initialNodes: CanvasNodeData[], initialConnections: CanvasConnection[] = []) {
    let nodes = initialNodes;
    let connections = initialConnections;
    const base = {
        chatSessions: [],
        activeChatId: null,
        canvasAppearance: canvasAppearanceForTheme("light"),
        backgroundMode: "dots" as const,
        showImageInfo: false,
    } satisfies Omit<CanvasHistorySnapshot, "nodes" | "connections">;
    let history!: ReturnType<typeof useCanvasHistory>;
    const noop = () => {};
    function Harness() {
        history = useCanvasHistory({
            ...base,
            nodes,
            connections,
            projectLoaded: true,
            setNodes: (next) => {
                nodes = typeof next === "function" ? next(nodes) : next;
            },
            setConnections: (next) => {
                connections = typeof next === "function" ? next(connections) : next;
            },
            setChatSessions: noop,
            setActiveChatId: noop,
            applyCanvasAppearance: noop,
            setBackgroundMode: noop,
            setShowImageInfo: noop,
            setSelectedNodeIds: noop,
            setSelectedConnectionId: noop,
            setContextMenu: noop,
        });
        return null;
    }
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const render = async () => {
        await act(async () => {
            root.render(<Harness />);
        });
    };
    const travel = async (direction: "undoCanvas" | "redoCanvas") => {
        await act(async () => {
            history[direction]();
            await new Promise((resolve) => setTimeout(resolve, 5));
        });
        await render();
    };
    return {
        get nodes() {
            return nodes;
        },
        set nodes(value: CanvasNodeData[]) {
            nodes = value;
        },
        get connections() {
            return connections;
        },
        set connections(value: CanvasConnection[]) {
            connections = value;
        },
        get history() {
            return history;
        },
        base,
        render,
        travel,
        async cleanup() {
            await act(async () => root.unmount());
            host.remove();
        },
    };
}

test("undo and redo after remote/Agent node and connection insertion preserve Agent entities", async () => {
    const nodeA = makeNode("node-a", "A");
    const nodeB = makeNode("node-b", "B");
    const nodeAgent = makeNode("node-agent", "Agent");
    const connLocal = makeConnection("conn-local", "node-a", "node-b");
    const connAgent = makeConnection("conn-agent", "node-a", "node-agent");
    const h = setupHarness([nodeA], []);
    try {
        await h.render();
        await act(async () => h.history.resetHistory({ ...h.base, nodes: h.nodes, connections: h.connections }));

        // Local user adds nodeB and connLocal.
        h.nodes = [nodeA, nodeB];
        h.connections = [connLocal];
        await h.render();
        await act(async () => h.history.commitHistoryNow());

        // Remote/Cloud Agent inserts nodeAgent and connAgent.
        const withAgentNodes = [nodeA, nodeB, nodeAgent];
        const withAgentConns = [connLocal, connAgent];
        h.nodes = withAgentNodes;
        h.connections = withAgentConns;
        await act(async () => h.history.syncRemoteHistory(withAgentNodes, withAgentConns));
        await h.render();

        // Undo local addition: nodeB & connLocal are removed, Agent entities survive.
        await h.travel("undoCanvas");
        expect(h.nodes.map((item) => item.id)).toEqual(["node-a", "node-agent"]);
        expect(h.connections.map((item) => item.id)).toEqual(["conn-agent"]);

        // Redo local addition: nodeB & connLocal return, Agent entities still survive.
        await h.travel("redoCanvas");
        expect(h.nodes.map((item) => item.id)).toEqual(["node-a", "node-b", "node-agent"]);
        expect(h.connections.map((item) => item.id)).toEqual(["conn-local", "conn-agent"]);
    } finally {
        await h.cleanup();
    }
});

test("syncRemoteHistory flushes pending debounced local edit into past instead of discarding it", async () => {
    const nodeA = makeNode("node-a", "Original");
    const nodeAEdited = { ...nodeA, title: "Edited locally" };
    const nodeAgent = makeNode("node-agent", "Agent added");
    const h = setupHarness([nodeA], []);
    try {
        await h.render();
        await act(async () => h.history.resetHistory({ ...h.base, nodes: h.nodes, connections: h.connections }));

        // Local edit triggers the 180ms commit timer (not yet flushed).
        h.nodes = [nodeAEdited];
        await h.render();

        // Before 180ms elapses, Agent inserts nodeAgent and calls syncRemoteHistory.
        const mergedNodes = [nodeAEdited, nodeAgent];
        h.nodes = mergedNodes;
        await act(async () => h.history.syncRemoteHistory(mergedNodes, []));
        await h.render();

        expect(h.history.historyState.canUndo).toBe(true);

        // Undo reverts local edit on nodeA while preserving Agent's nodeAgent.
        await h.travel("undoCanvas");
        expect(h.nodes.map((item) => ({ id: item.id, title: item.title }))).toEqual([
            { id: "node-a", title: "Original" },
            { id: "node-agent", title: "Agent added" },
        ]);
    } finally {
        await h.cleanup();
    }
});

test("undo preserves redo stack when applyCanvasAppearance returns a normalized clone", async () => {
    const { normalizeCanvasAppearance } = await import("@/lib/canvas/canvas-appearance");
    const nodeA = makeNode("node-a", "A");
    const nodeB = makeNode("node-b", "B");
    let nodes = [nodeA];
    const emptyConnections: CanvasConnection[] = [];
    const emptyChatSessions: CanvasHistorySnapshot["chatSessions"] = [];
    let canvasAppearance = canvasAppearanceForTheme("light");
    let history!: ReturnType<typeof useCanvasHistory>;
    const noop = () => {};
    function AppearanceHarness() {
        history = useCanvasHistory({
            nodes,
            connections: emptyConnections,
            chatSessions: emptyChatSessions,
            activeChatId: null,
            canvasAppearance,
            backgroundMode: "dots",
            showImageInfo: false,
            projectLoaded: true,
            setNodes: (next) => {
                nodes = typeof next === "function" ? next(nodes) : next;
            },
            setConnections: noop,
            setChatSessions: noop,
            setActiveChatId: noop,
            applyCanvasAppearance: (next) => {
                const normalized = normalizeCanvasAppearance(next, "light");
                canvasAppearance = normalized;
                return normalized;
            },
            setBackgroundMode: noop,
            setShowImageInfo: noop,
            setSelectedNodeIds: noop,
            setSelectedConnectionId: noop,
            setContextMenu: noop,
        });
        return null;
    }
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const render = async () => {
        await act(async () => {
            root.render(<AppearanceHarness />);
        });
    };
    try {
        await render();
        await act(async () => history.resetHistory({ nodes, connections: emptyConnections, chatSessions: emptyChatSessions, activeChatId: null, canvasAppearance, backgroundMode: "dots", showImageInfo: false }));
        nodes = [nodeA, nodeB];
        await render();
        await act(async () => history.commitHistoryNow());
        await render();

        await act(async () => {
            history.undoCanvas();
        });
        await render();
        await act(async () => {
            await new Promise((resolve) => setTimeout(resolve, 220));
        });
        await render();

        expect(nodes.map((item) => item.id)).toEqual(["node-a"]);
        expect(history.historyState.canRedo).toBe(true);
        expect(history.historyState.canUndo).toBe(false);

        await act(async () => {
            history.redoCanvas();
        });
        await render();
        expect(nodes.map((item) => item.id)).toEqual(["node-a", "node-b"]);
    } finally {
        await act(async () => root.unmount());
        host.remove();
    }
});
