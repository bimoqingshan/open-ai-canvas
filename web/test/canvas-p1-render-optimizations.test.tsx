import { afterAll, describe, expect, test } from "bun:test";
import { Window } from "happy-dom";
import type { CanvasDisplayConnection, CanvasNodeData, ViewportTransform } from "@/types/canvas";

const savedGlobals: Record<string, unknown> = {};
const dom = new Window({ url: "http://localhost/canvas/p1-test" });
let rafSeq = 0;
const rafCallbacks = new Map<number, FrameRequestCallback>();

function installGlobals() {
    const entries: Record<string, unknown> = {
        window: dom,
        document: dom.document,
        navigator: dom.navigator,
        localStorage: dom.localStorage,
        sessionStorage: dom.sessionStorage,
        Element: dom.Element,
        HTMLElement: dom.HTMLElement,
        Node: dom.Node,
        Event: dom.Event,
        CustomEvent: dom.CustomEvent,
        MouseEvent: dom.MouseEvent,
        PointerEvent: dom.PointerEvent,
        MutationObserver: dom.MutationObserver,
        ResizeObserver: dom.ResizeObserver,
        requestAnimationFrame: (callback: FrameRequestCallback) => {
            const id = ++rafSeq;
            rafCallbacks.set(id, callback);
            return id;
        },
        cancelAnimationFrame: (id: number) => {
            rafCallbacks.delete(id);
        },
        IS_REACT_ACT_ENVIRONMENT: true,
    };
    for (const [key, value] of Object.entries(entries)) {
        savedGlobals[key] = (globalThis as Record<string, unknown>)[key];
        Object.defineProperty(globalThis, key, { configurable: true, writable: true, value });
    }
}

function flushAnimationFrames() {
    const pending = [...rafCallbacks.entries()];
    rafCallbacks.clear();
    for (const [, callback] of pending) callback(16);
}

installGlobals();

afterAll(() => {
    for (const [key, value] of Object.entries(savedGlobals)) {
        Object.defineProperty(globalThis, key, { configurable: true, writable: true, value });
    }
});

const { act, useRef } = await import("react");
const { createRoot } = await import("react-dom/client");
const { renderToStaticMarkup } = await import("react-dom/server");
const { CanvasNodeType } = await import("@/types/canvas");
const { Minimap } = await import("@/components/canvas/canvas-mini-map");
const { CanvasFrameNode } = await import("@/components/canvas/canvas-frame-node");
const { CanvasGestureRenderWindow } = await import("@/pages/canvas/canvas-gesture-render-window");
const { useCanvasRenderModel } = await import("@/pages/canvas/use-canvas-render-model");
const { createCanvasInteractionChannel } = await import("@/lib/canvas/canvas-interaction-channel");

const noop = () => {};

function makeNode(id: string, overrides: Partial<CanvasNodeData> = {}): CanvasNodeData {
    return {
        id,
        type: CanvasNodeType.Image,
        title: id,
        position: { x: 0, y: 0 },
        width: 200,
        height: 150,
        metadata: { content: `/img/${id}.png` },
        ...overrides,
    };
}

function makeFrame(id: string, overrides: Partial<CanvasNodeData> = {}): CanvasNodeData {
    return {
        id,
        type: CanvasNodeType.Frame,
        title: id,
        position: { x: 0, y: 0 },
        width: 600,
        height: 400,
        metadata: { frame: { collapsed: false } },
        ...overrides,
    };
}

describe("P1 #15 canvas render optimizations", () => {
    test("15a: Minimap coalesces pointermove viewport updates via rAF and flushes on pointerup / cancels on unmount", async () => {
        rafCallbacks.clear();
        const host = document.createElement("div");
        document.body.append(host);
        const root = createRoot(host);
        const previews: ViewportTransform[] = [];
        const commits: ViewportTransform[] = [];

        await act(async () => {
            root.render(
                <Minimap
                    nodes={[makeNode("n1")]}
                    viewport={{ x: 0, y: 0, k: 1 }}
                    viewportSize={{ width: 1000, height: 800 }}
                    onNavigate={() => undefined}
                    onCancelPreview={noop}
                    onViewportPreviewChange={(vp) => previews.push(vp)}
                    onViewportChange={(vp) => commits.push(vp)}
                />,
            );
        });

        const target = host.querySelector<HTMLDivElement>(".cursor-crosshair")!;
        target.setPointerCapture = noop;
        target.hasPointerCapture = () => false;
        target.getBoundingClientRect = () => ({ left: 0, top: 0, width: 240, height: 160, right: 240, bottom: 160, x: 0, y: 0, toJSON: () => ({}) }) as DOMRect;

        await act(async () => {
            target.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, button: 0, pointerId: 1, clientX: 50, clientY: 50 }));
        });
        expect(previews).toHaveLength(0);

        // Dispatch 4 rapid pointermove events before the next animation frame.
        await act(async () => {
            target.dispatchEvent(new PointerEvent("pointermove", { bubbles: true, pointerId: 1, clientX: 60, clientY: 60 }));
            target.dispatchEvent(new PointerEvent("pointermove", { bubbles: true, pointerId: 1, clientX: 70, clientY: 70 }));
            target.dispatchEvent(new PointerEvent("pointermove", { bubbles: true, pointerId: 1, clientX: 80, clientY: 80 }));
            target.dispatchEvent(new PointerEvent("pointermove", { bubbles: true, pointerId: 1, clientX: 120, clientY: 90 }));
        });
        expect(previews).toHaveLength(0);
        expect(rafCallbacks.size).toBe(1);

        // Flush rAF -> exactly one coalesced update at the final point.
        await act(async () => {
            flushAnimationFrames();
        });
        expect(previews).toHaveLength(1);

        // Dispatch another move and immediately release before rAF fires -> pointerup flushes latest coords and cancels pending rAF.
        await act(async () => {
            target.dispatchEvent(new PointerEvent("pointermove", { bubbles: true, pointerId: 1, clientX: 150, clientY: 110 }));
            expect(rafCallbacks.size).toBe(1);
            target.dispatchEvent(new PointerEvent("pointerup", { bubbles: true, pointerId: 1, clientX: 150, clientY: 110 }));
        });
        expect(rafCallbacks.size).toBe(0);
        expect(previews).toHaveLength(2);
        expect(commits).toHaveLength(1);
        expect(commits[0]).toEqual(previews[1]);

        // Unmount while a rAF is pending -> cancels rAF cleanly.
        await act(async () => {
            target.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, button: 0, pointerId: 2, clientX: 40, clientY: 40 }));
            target.dispatchEvent(new PointerEvent("pointermove", { bubbles: true, pointerId: 2, clientX: 90, clientY: 90 }));
            expect(rafCallbacks.size).toBe(1);
            root.unmount();
        });
        expect(rafCallbacks.size).toBe(0);
        host.remove();
    });

    test("15b: CanvasFrameNode skips re-renders on scale changes when unselected unless crossing hover-lock threshold", async () => {
        const host = document.createElement("div");
        document.body.append(host);
        const root = createRoot(host);
        const frame = makeFrame("frame-1", { metadata: { frame: { collapsed: true } } });
        const children: CanvasNodeData[] = [];

        const props = {
            data: frame,
            childNodes: children,
            scale: 1,
            isSelected: false,
            isDropTarget: false,
            onMouseDown: noop,
            onResize: noop,
            onToggleCollapsed: noop,
            onFolderStyleChange: noop,
            onTitleChange: noop,
            onContextMenu: noop,
        };

        await act(async () => {
            root.render(<CanvasFrameNode {...props} />);
        });
        const shell = host.querySelector<HTMLElement>(".canvas-frame-shell")!;
        expect(shell.dataset.canvasFrameHoverLocked).toBe("false");
        expect(renderToStaticMarkup(<CanvasFrameNode {...props} />)).toContain("--canvas-live-inverse-scale");

        // Unselected scale change on same side of 0.32 -> comparator returns true (skips re-render).
        const originalCompare = (CanvasFrameNode as unknown as { compare: (a: typeof props, b: typeof props) => boolean }).compare;
        expect(originalCompare(props, { ...props, scale: 1.75 })).toBe(true);
        // Crossing 0.32 threshold -> re-renders so data-canvas-frame-hover-locked stays accurate.
        expect(originalCompare(props, { ...props, scale: 0.2 })).toBe(false);
        // Selected frame -> re-renders on any scale change so resize handles stay accurate.
        expect(originalCompare({ ...props, isSelected: true }, { ...props, isSelected: true, scale: 1.75 })).toBe(false);

        await act(async () => {
            root.render(<CanvasFrameNode {...props} scale={0.2} />);
        });
        expect(host.querySelector<HTMLElement>(".canvas-frame-shell")!.dataset.canvasFrameHoverLocked).toBe("true");

        await act(async () => root.unmount());
        host.remove();
    });

    const renderDefaults = {
        connections: [],
        viewport: { x: 0, y: 0, k: 1 },
        viewportSize: { width: 1200, height: 800 },
        selectedNodeIds: new Set<string>(),
        dragPreview: null,
        collapsingBatchIds: new Set<string>(),
        addedSkills: [],
        infoNodeId: null,
        cropNodeId: null,
        regionEditNodeId: null,
        imageEditNodeId: null,
        annotationNodeId: null,
        splitNodeId: null,
        upscaleNodeId: null,
        superResolveNodeId: null,
        angleNodeId: null,
        lightingNodeId: null,
        emotionNodeId: null,
        previewNodeId: null,
        contextMenu: null,
        previsNodeId: null,
        scriptEditorNodeId: null,
        dialogNodeId: null,
    };

    test("稀疏画布按投影宽度精简普通小图，单选、编辑或放大后恢复", () => {
        const nodes = [makeNode("small", { width: 240, height: 640 }), makeNode("boundary", { width: 256 }), makeNode("batch", { metadata: { content: "/img/batch.png", isBatchRoot: true } })];
        function Harness({ k, active, editing }: { k: number; active?: string; editing?: string }) {
            const model = useCanvasRenderModel({ ...renderDefaults, nodes, viewport: { x: 0, y: 0, k }, selectedNodeIds: new Set(active ? [active] : []), imageEditNodeId: editing ?? null });
            return nodes.map((node) => model.nodeRenderLODById.get(node.id)).join(",");
        }
        expect(renderToStaticMarkup(<Harness k={0.5} />)).toBe("preview,full,full");
        expect(renderToStaticMarkup(<Harness k={0.5} active="small" />)).toBe("full,full,full");
        expect(renderToStaticMarkup(<Harness k={0.5} editing="small" />)).toBe("full,full,full");
        expect(renderToStaticMarkup(<Harness k={0.6} />)).toBe("full,full,full");
    });

    test("15b: useCanvasRenderModel keeps frameChildrenById and layoutNodes stable across unrelated edits", async () => {
        const host = document.createElement("div");
        document.body.append(host);
        const root = createRoot(host);
        const frame = makeFrame("f1");
        const child = makeNode("c1", { parentId: "f1" });
        const outside = makeNode("o1", { position: { x: 800, y: 0 } });
        const results: Array<{ frameChildren?: CanvasNodeData[]; layoutNodes: CanvasNodeData[] }> = [];

        function Harness({ nodes }: { nodes: CanvasNodeData[] }) {
            const model = useCanvasRenderModel({ ...renderDefaults, nodes });
            results.push({ frameChildren: model.frameChildrenById.get("f1"), layoutNodes: model.layoutNodes });
            return null;
        }

        await act(async () => {
            root.render(<Harness nodes={[frame, child, outside]} />);
        });
        // Metadata-only edit on an unrelated node outside the frame.
        const outsideEdited = { ...outside, metadata: { content: "/img/o1-v2.png" } };
        await act(async () => {
            root.render(<Harness nodes={[frame, child, outsideEdited]} />);
        });

        expect(results).toHaveLength(2);
        expect(results[1].frameChildren).toBe(results[0].frameChildren);
        expect(results[1].layoutNodes).toBe(results[0].layoutNodes);

        await act(async () => root.unmount());
        host.remove();
    });

    test("15c: CanvasGestureRenderWindow skips hover subscription when hideNodeConnections is false and stabilizes visibleConnections", async () => {
        const host = document.createElement("div");
        document.body.append(host);
        const root = createRoot(host);
        const channel = createCanvasInteractionChannel();
        const a = makeNode("a");
        const b = makeNode("b");
        const edge: CanvasDisplayConnection = { connection: { id: "e1", fromNodeId: "a", toNodeId: "b" }, from: a, to: b };
        const connections = [edge];
        const query = () => ({ nodes: [], connections: [] });
        let childRenderCount = 0;
        let lastEdges: CanvasDisplayConnection[] = [];

        const filterConnections = (entries: CanvasDisplayConnection[], hoveredNodeId: string | null) => {
            // Always returns a fresh array like Array.prototype.filter does.
            if (!hoveredNodeId) return [...entries];
            return entries.filter((item) => item.from.id === hoveredNodeId || item.to.id === hoveredNodeId);
        };

        const renderChild = (_nodes: CanvasNodeData[], edges: CanvasDisplayConnection[]) => {
            childRenderCount += 1;
            lastEdges = edges;
            return <div data-edges={edges.length} />;
        };

        function Harness({ hide }: { hide: boolean }) {
            const containerRef = useRef<HTMLDivElement>(null);
            return (
                <div ref={containerRef}>
                    <CanvasGestureRenderWindow
                        containerRef={containerRef}
                        viewport={{ x: 0, y: 0, k: 1 }}
                        size={{ width: 800, height: 600 }}
                        query={query}
                        connections={connections}
                        interactionChannel={channel}
                        hideNodeConnections={hide}
                        filterConnections={filterConnections}
                    >
                        {renderChild}
                    </CanvasGestureRenderWindow>
                </div>
            );
        }

        // When hideNodeConnections is false, hover changes must not re-render children.
        await act(async () => {
            root.render(<Harness hide={false} />);
        });
        expect(childRenderCount).toBe(1);
        await act(async () => {
            channel.setHoveredNodeId("a");
            channel.setHoveredNodeId("other");
            channel.setHoveredNodeId(null);
        });
        expect(childRenderCount).toBe(1);

        // When hideNodeConnections is true, hovering a node that yields the same visible connection entries preserves reference stability.
        await act(async () => {
            root.render(<Harness hide={true} />);
        });
        const countAfterHideOn = childRenderCount;
        const stableEdges = lastEdges;
        await act(async () => {
            channel.setHoveredNodeId("a");
        });
        expect(childRenderCount).toBe(countAfterHideOn);
        expect(lastEdges).toBe(stableEdges);

        // Hovering an unrelated node changes visible connections from [edge] to [] -> children re-renders.
        await act(async () => {
            channel.setHoveredNodeId("other");
        });
        expect(childRenderCount).toBe(countAfterHideOn + 1);
        expect(lastEdges).toHaveLength(0);

        await act(async () => root.unmount());
        host.remove();
    });
});
