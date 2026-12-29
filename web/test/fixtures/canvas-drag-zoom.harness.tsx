import { expect, test } from "bun:test";
import { Window } from "happy-dom";
import type { CanvasNodeData, ContextMenuState, ViewportTransform } from "@/types/canvas";

const dom = new Window({ url: "http://localhost/canvas/test" });
let frameId = 0;
const frames = new Map<number, FrameRequestCallback>();
Object.assign(globalThis, {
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
        frames.set(++frameId, callback);
        return frameId;
    },
    cancelAnimationFrame: (id: number) => frames.delete(id),
    IS_REACT_ACT_ENVIRONMENT: true,
});
const { act, useLayoutEffect, useRef, useState } = await import("react");
const { createRoot } = await import("react-dom/client");
const { CanvasNode } = await import("@/components/canvas/canvas-node");
const { ConnectionPath } = await import("@/components/canvas/canvas-connections");
const { CanvasViewport } = await import("@/components/canvas/canvas-viewport");
const { CanvasRegionNotice } = await import("@/components/canvas/canvas-empty-viewport-notice");
const { CanvasConnectionCreateMenu, CanvasNodePanelOverlay, CanvasSelectionToolbar } = await import("@/components/canvas/canvas-workspace-overlays");
const { useCanvasViewportController } = await import("@/pages/canvas/use-canvas-viewport-controller");
const { useCanvasSelectionController } = await import("@/pages/canvas/use-canvas-selection-controller");
const { subscribeCanvasNodeDragPreview, observeCanvasGestureActive, setCanvasGestureActive, applyCanvasLiveViewport } = await import("@/lib/canvas/canvas-live-viewport");
const { CanvasGestureRenderWindow } = await import("@/pages/canvas/canvas-gesture-render-window");
const { useCanvasProgressiveNodeMount } = await import("@/pages/canvas/use-canvas-progressive-node-mount");
const { buildCanvasSpatialIndex, canvasNodeBounds } = await import("@/lib/canvas/canvas-spatial-index");
const { CanvasNodeType } = await import("@/types/canvas");
const noop = () => {};

test("多选工具栏和连线菜单随实时视口移动，手势回调不读取布局尺寸", async () => {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    let layoutReads = 0;
    const measure = (value: number) => ({
        configurable: true,
        get: () => {
            layoutReads++;
            return value;
        },
    });
    function Harness() {
        const containerRef = useRef<HTMLDivElement>(null);
        const viewport = { x: 0, y: 0, k: 1 };
        return (
            <>
                <div ref={containerRef} data-canvas-viewport />
                <CanvasSelectionToolbar bounds={{ left: 200, top: 160, width: 200, height: 80 }} viewport={viewport} containerRef={containerRef} count={2}>
                    <button type="button">对齐</button>
                </CanvasSelectionToolbar>
                <CanvasConnectionCreateMenu
                    pending={{ connection: { nodeId: "source", handleType: "source" }, position: { x: 160, y: 160 } }}
                    viewport={viewport}
                    viewportSize={{ width: 800, height: 600 }}
                    containerRef={containerRef}
                    canCreateDrawing={false}
                    getDisabledReason={() => ""}
                    onCreate={noop}
                    onClose={noop}
                />
            </>
        );
    }
    try {
        await act(() => root.render(<Harness />));
        const viewport = host.querySelector<HTMLDivElement>("[data-canvas-viewport]")!;
        const toolbar = host.querySelector<HTMLDivElement>("[data-canvas-selection-toolbar]")!;
        const menu = host.querySelector<HTMLDivElement>("[data-connection-create-menu]")!;
        Object.defineProperties(viewport, { clientWidth: measure(800), clientHeight: measure(600) });
        Object.defineProperties(toolbar, { offsetWidth: measure(300), offsetHeight: measure(38) });
        Object.defineProperties(menu, { offsetWidth: measure(288), offsetHeight: measure(400) });
        await act(() => root.render(<Harness />));
        const readsAfterMeasure = layoutReads;
        expect(readsAfterMeasure).toBeGreaterThan(0);
        act(() => {
            applyCanvasLiveViewport(viewport, { x: 70, y: 54, k: 0.5 }, false);
            expect(toolbar.style.transform).toBe("translate3d(220px, 120px, 0) translate(-50%, -100%)");
            expect(menu.style.translate).toBe("150px 134px");
            applyCanvasLiveViewport(viewport, { x: -200, y: -40, k: 0.5 }, false);
            expect(toolbar.style.transform).toBe("translate3d(162px, 94px, 0) translate(-50%, 0)");
            expect(menu.style.translate).toBe("12px 72px");
            expect(layoutReads).toBe(readsAfterMeasure);
        });
    } finally {
        await act(() => root.unmount());
        host.remove();
    }
});

function touchPointer(type: string, point: { x: number; y: number }, pointerId = 1) {
    const event = new dom.PointerEvent(type, { bubbles: true, cancelable: true, button: 0, clientX: point.x, clientY: point.y, pointerId, isPrimary: pointerId === 1 });
    Object.defineProperty(event, "pointerType", { value: "touch" });
    return event;
}

function flushFrames(now = performance.now()) {
    const pending = [...frames.values()];
    frames.clear();
    pending.forEach((callback) => callback(now));
}

test.each(["节点", "框选"])("%s拖到边缘，静止指针持续平移并在抬手时一次提交", async (kind) => {
    const source = { id: "source", title: "起点", type: CanvasNodeType.Text, position: { x: 60, y: 60 }, width: 100, height: 100 };
    const target = { ...source, id: "target", position: { x: 1010, y: 100 }, width: 50 };
    const viewportRef = { current: { x: 0, y: 0, k: 1 } };
    const selectedNodeIdsRef = { current: new Set<string>() };
    const commits: ViewportTransform[] = [];
    let written: CanvasNodeData[] = [];
    let view!: ReturnType<typeof useCanvasViewportController>;
    function Harness() {
        const common = {
            containerRef: useRef<HTMLDivElement>(null),
            nodesRef: useRef([source, target]),
            viewportRef,
            selectedNodeIdsRef,
            setSelectedNodeIds: noop,
            setSelectedConnectionId: noop,
        };
        view = useCanvasViewportController({
            ...common,
            agentFocus: null,
            size: { width: 1000, height: 600 },
            setViewport: (next) => commits.push(typeof next === "function" ? next({ x: 0, y: 0, k: 1 }) : next),
            setContextMenu: noop,
            setDialogNodeId: noop,
        });
        const controller = useCanvasSelectionController({
            ...common,
            edgePanViewport: view.edgePanViewport,
            historyPausedRef: useRef(false),
            screenToCanvas: view.screenToCanvas,
            setNodes: (next) => {
                written = typeof next === "function" ? next(common.nodesRef.current) : next;
            },
            cancelPendingConnectionCreate: noop,
            onCanvasSelectionStart: noop,
            onNodeInteractionStart: noop,
            onNodeClick: noop,
            onDeselect: noop,
        });
        return (
            <div ref={common.containerRef} data-canvas-viewport onPointerDown={controller.handleCanvasMouseDown}>
                <div data-node-id="source" onPointerDown={(event) => controller.handleNodeMouseDown(event, "source")} />
            </div>
        );
    }
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    try {
        await act(async () => root.render(<Harness />));
        const viewport = host.querySelector<HTMLElement>("[data-canvas-viewport]")!;
        viewport.getBoundingClientRect = () => ({ left: 0, top: 0, width: 1000, height: 600 }) as DOMRect;
        const dragNode = kind === "节点";
        const start = dragNode ? viewport.firstElementChild! : viewport;
        act(() => start.dispatchEvent(touchPointer("pointerdown", { x: dragNode ? 90 : 500, y: 90 })));
        const end = { x: 1000, y: 300 };
        act(() => {
            viewport.dispatchEvent(touchPointer("pointermove", end));
            flushFrames(0);
            flushFrames(50);
            flushFrames(100);
        });
        expect(viewportRef.current.x).toBe(-72);
        expect(commits).toHaveLength(0);
        expect(written).toHaveLength(0);
        expect(view.getPasteAnchor()).toEqual({ x: 1072, y: 300 });
        act(() => window.dispatchEvent(touchPointer("pointerup", end)));
        expect(commits).toEqual([{ x: -72, y: 0, k: 1 }]);
        if (dragNode) expect(written[0].position).toEqual({ x: 1042, y: 270 });
        else expect([...selectedNodeIdsRef.current]).toEqual(["target"]);
        act(() => flushFrames(150));
        expect(viewportRef.current.x).toBe(-72);
        viewport.dispatchEvent(touchPointer("pointerleave", end));
        expect(view.getPasteAnchor()).toBeNull();
    } finally {
        await act(async () => root.unmount());
        host.remove();
        frames.clear();
    }
});

test("拖框预览可见连线，抬手才提交，命中节点时不选连线", async () => {
    const from = { id: "from", type: CanvasNodeType.Text, title: "起点", position: { x: 0, y: 0 }, width: 100, height: 100 };
    const to = { ...from, id: "to", position: { x: 800, y: 0 } };
    let edges = new Set<string>();
    let nodes = new Set<string>();
    function Harness() {
        const containerRef = useRef<HTMLDivElement>(null);
        const controller = useCanvasSelectionController({
            containerRef,
            nodesRef: useRef([from, to]),
            viewportRef: useRef({ x: 0, y: 0, k: 1 }),
            selectedNodeIdsRef: useRef(nodes),
            selectedConnectionIds: edges,
            setSelectedConnectionIds: (ids) => {
                edges = ids;
            },
            historyPausedRef: useRef(false),
            screenToCanvas: (x, y) => ({ x, y }),
            setNodes: noop,
            setSelectedNodeIds: (next) => {
                nodes = typeof next === "function" ? next(nodes) : next;
            },
            setSelectedConnectionId: noop,
            cancelPendingConnectionCreate: noop,
            onCanvasSelectionStart: noop,
            onNodeInteractionStart: noop,
            onNodeClick: noop,
            onDeselect: noop,
        });
        return (
            <div ref={containerRef} data-canvas-viewport onPointerDown={controller.handleCanvasMouseDown}>
                <svg>
                    {["a", "b"].map((id, i) => (
                        <ConnectionPath key={id} connection={{ id, fromNodeId: from.id, toNodeId: to.id }} from={from} to={{ ...to, position: { x: 800, y: i * 40 } }} active={false} onSelect={noop} />
                    ))}
                </svg>
            </div>
        );
    }
    const host = document.createElement("main");
    host.id = "canvas-main";
    host.tabIndex = -1;
    document.body.append(host);
    const root = createRoot(host);
    try {
        await act(() => root.render(<Harness />));
        const viewport = host.querySelector<HTMLElement>("[data-canvas-viewport]")!;
        const tool = document.createElement("button");
        host.append(tool);
        tool.focus();
        expect(document.activeElement).toBe(tool);
        const pointer = (type: string, x: number, y: number) => new dom.PointerEvent(type, { bubbles: true, isPrimary: true, button: 0, clientX: x, clientY: y }) as unknown as PointerEvent;
        act(() => {
            viewport.dispatchEvent(pointer("pointerdown", 418, 30));
        });
        expect(document.activeElement === host).toBe(true);
        act(() => {
            window.dispatchEvent(pointer("pointermove", 421, 90));
            flushFrames();
        });
        expect(edges.size).toBe(0);
        expect(host.querySelector<SVGPathElement>("[data-connection-id]")!.style.stroke).toBe("var(--workspace-accent)");
        act(() => {
            window.dispatchEvent(pointer("pointerup", 421, 90));
        });
        expect(edges).toEqual(new Set(["a", "b"]));
        expect(host.querySelector<SVGPathElement>("[data-connection-id]")!.style.stroke).toBe("");
        act(() => {
            viewport.dispatchEvent(pointer("pointerdown", -10, -10));
        });
        act(() => {
            window.dispatchEvent(pointer("pointerup", 421, 110));
        });
        expect(nodes).toEqual(new Set(["from"]));
        expect(edges.size).toBe(0);
    } finally {
        await act(() => root.unmount());
        host.remove();
    }
});

test("触摸拖拽取消后松手不提交，下一次拖动仍能正常提交", async () => {
    let cancel!: () => boolean;
    const node: CanvasNodeData = { id: "touch-node", type: CanvasNodeType.Text, title: "触摸节点", position: { x: 100, y: 100 }, width: 240, height: 160, metadata: {} };
    let written = node;
    function Harness() {
        const containerRef = useRef<HTMLDivElement>(null);
        const nodesRef = useRef([node]);
        const selectedNodeIdsRef = useRef(new Set<string>());
        const controller = useCanvasSelectionController({
            containerRef,
            nodesRef,
            viewportRef: useRef({ x: 0, y: 0, k: 1 }),
            selectedNodeIdsRef,
            historyPausedRef: useRef(false),
            screenToCanvas: (x, y) => ({ x, y }),
            setNodes: (update) => {
                const next = typeof update === "function" ? update([written]) : update;
                written = next[0];
            },
            setSelectedNodeIds: noop,
            setSelectedConnectionId: noop,
            cancelPendingConnectionCreate: noop,
            onCanvasSelectionStart: noop,
            onNodeInteractionStart: noop,
            onNodeClick: noop,
            onDeselect: noop,
        });
        cancel = controller.cancelActiveGesture;
        return (
            <div ref={containerRef} data-canvas-viewport>
                <CanvasNode
                    data={node}
                    scale={1}
                    isSelected={false}
                    isRelated={false}
                    isFocusRelated={false}
                    isConnectionTarget={false}
                    showImageInfo={false}
                    onMouseDown={controller.handleNodeMouseDown}
                    onHoverStart={noop}
                    onHoverEnd={noop}
                    onConnectStart={noop}
                    onResize={noop}
                    onContentChange={noop}
                    onContextMenu={noop}
                />
            </div>
        );
    }

    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    try {
        await act(async () => root.render(<Harness />));
        const nodeElement = host.querySelector<HTMLElement>("[data-node-id='touch-node'] .canvas-node-shell")!;
        await act(async () => nodeElement.dispatchEvent(touchPointer("pointerdown", { x: 140, y: 140 })));
        expect(host.querySelector<HTMLElement>("[data-canvas-viewport]")?.dataset.canvasNodeDragging).toBeUndefined();
        await act(async () => {
            window.dispatchEvent(touchPointer("pointermove", { x: 220, y: 190 }));
            flushFrames();
        });
        expect(host.querySelector<HTMLElement>("[data-canvas-viewport]")?.dataset.canvasNodeDragging).toBe("true");
        const preview = host.querySelector<HTMLElement>("[data-node-id='touch-node']")!.style.translate;
        expect(preview).toContain("80px");
        act(() => {
            expect(cancel()).toBe(true);
        });
        expect(host.querySelector<HTMLElement>("[data-canvas-viewport]")?.dataset.canvasNodeDragging).toBeUndefined();
        await act(async () => window.dispatchEvent(touchPointer("pointerup", { x: 220, y: 190 })));
        expect(written.position).toEqual({ x: 100, y: 100 });
        expect(cancel()).toBe(false);
        await act(async () => nodeElement.dispatchEvent(touchPointer("pointerdown", { x: 140, y: 140 })));
        await act(async () => {
            window.dispatchEvent(touchPointer("pointermove", { x: 220, y: 190 }));
            flushFrames();
        });
        await act(async () => window.dispatchEvent(touchPointer("pointerup", { x: 220, y: 190 })));
        expect(host.querySelector<HTMLElement>("[data-canvas-viewport]")?.dataset.canvasNodeDragging).toBeUndefined();
        expect(written.position).toEqual({ x: 180, y: 150 });
    } finally {
        await act(async () => root.unmount());
        host.remove();
        frames.clear();
    }
});

// happy-dom 的 WheelEvent 未初始化 MouseEvent 坐标，显式补齐浏览器会提供的字段。
function wheelAt(point: { x: number; y: number }, deltaY: number) {
    const event = new dom.WheelEvent("wheel", { bubbles: true, cancelable: true, deltaY });
    Object.defineProperties(event, { clientX: { value: point.x }, clientY: { value: point.y }, ctrlKey: { value: true } });
    return event;
}

test.each([false, true])("网格吸附 %s 时辅助线匹配实际落点，松手提交并清理手势", async (snapToGrid) => {
    const nodes: CanvasNodeData[] = [100, 400].map((left) => ({ id: `node-${left}`, type: CanvasNodeType.Text, title: "镜头", position: { x: left, y: 100 }, width: 100, height: 80, metadata: {} }));
    let commits = 0;
    let written: CanvasNodeData[] | undefined;
    const guides: Array<number | undefined> = [];
    const activity: boolean[] = [];
    function Harness() {
        const containerRef = useRef<HTMLDivElement>(null);
        const controller = useCanvasSelectionController({
            containerRef,
            snapToGrid,
            nodesRef: useRef(nodes),
            viewportRef: useRef({ x: 0, y: 0, k: 1 }),
            selectedNodeIdsRef: useRef(new Set<string>()),
            historyPausedRef: useRef(false),
            screenToCanvas: (x, y) => ({ x, y }),
            setNodes: (update) => {
                written = typeof update === "function" ? update(nodes) : update;
            },
            setSelectedNodeIds: noop,
            setSelectedConnectionId: noop,
            cancelPendingConnectionCreate: noop,
            onCanvasSelectionStart: noop,
            onNodeInteractionStart: noop,
            onNodeClick: noop,
            onDeselect: noop,
        });
        useLayoutEffect(() => {
            commits++;
        });
        useLayoutEffect(() => subscribeCanvasNodeDragPreview(containerRef.current!, (preview) => guides.push(preview?.guides?.vertical)), []);
        return (
            <div ref={containerRef} data-canvas-viewport>
                <div data-node-id="node-100" onMouseDown={(event) => controller.handleNodeMouseDown(event, "node-100")} />
            </div>
        );
    }
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const stop = observeCanvasGestureActive(document, (active) => activity.push(active));
    try {
        await act(async () => root.render(<Harness />));
        const node = host.querySelector<HTMLElement>("[data-node-id]")!;
        await act(async () => node.dispatchEvent(new dom.MouseEvent("mousedown", { bubbles: true, button: 0, clientX: 140, clientY: 140 })));
        const afterDown = commits;
        await act(async () => {
            window.dispatchEvent(new dom.MouseEvent("mousemove", { clientX: 338, clientY: 177 }));
            const pending = [...frames.values()];
            frames.clear();
            pending.forEach((callback) => callback(performance.now()));
        });
        const afterDragStart = commits;
        expect(afterDragStart).toBe(afterDown + 1);
        for (const clientX of [441, 467, 443]) {
            await act(async () => {
                window.dispatchEvent(new dom.MouseEvent("mousemove", { clientX, clientY: 177 }));
                const pending = [...frames.values()];
                frames.clear();
                pending.forEach((callback) => callback(performance.now()));
            });
        }
        expect(guides.slice(-4)).toEqual(snapToGrid ? [undefined, undefined, undefined, undefined] : [undefined, 400, undefined, 400]);
        expect(commits).toBe(afterDragStart);
        await act(async () => window.dispatchEvent(new dom.MouseEvent("mouseup", { clientX: 443, clientY: 177 })));
        expect(written?.[0].position).toEqual(snapToGrid ? { x: 408, y: 144 } : { x: 400, y: 137 });
        expect(node.style.translate).toBe("");
        expect(activity).toEqual([false, true, false]);
    } finally {
        stop();
        await act(async () => root.unmount());
        host.remove();
    }
});

test.each([0.5, 1.2])("Ctrl+滚轮、多选拖拽和松手在初始缩放 %s 保持鼠标锚点", async (scale) => {
    let latestNodes: CanvasNodeData[] = [];
    let latestViewport: ViewportTransform = { x: 60, y: 40, k: scale };
    const original = [
        { x: 100, y: 160 },
        { x: 500, y: 600 },
    ];
    function Harness() {
        const containerRef = useRef<HTMLDivElement>(null);
        const [nodes, setNodes] = useState<CanvasNodeData[]>(original.map((position, i) => ({ id: `node-${i}`, type: CanvasNodeType.Text, title: `node-${i}`, position, width: 100, height: 80, metadata: {} })));
        latestNodes = nodes;
        const nodesRef = useRef(nodes);
        nodesRef.current = nodes;
        const [viewport, setViewport] = useState(latestViewport);
        const viewportRef = useRef(viewport);
        const selectedNodeIdsRef = useRef(new Set(["node-0", "node-1"]));
        const historyPausedRef = useRef(false);
        const controller = useCanvasSelectionController({
            containerRef,
            nodesRef,
            viewportRef,
            selectedNodeIdsRef,
            historyPausedRef,
            screenToCanvas: (x, y) => ({ x: (x - viewportRef.current.x) / viewportRef.current.k, y: (y - viewportRef.current.y) / viewportRef.current.k }),
            setNodes,
            setSelectedNodeIds: noop,
            setSelectedConnectionId: noop,
            cancelPendingConnectionCreate: noop,
            onCanvasSelectionStart: noop,
            onNodeInteractionStart: noop,
            onNodeClick: noop,
            onDeselect: noop,
        });
        const preview = (next: ViewportTransform) => {
            latestViewport = next;
            viewportRef.current = next;
        };
        return (
            <CanvasViewport
                containerRef={containerRef}
                viewport={viewport}
                onViewportPreviewChange={preview}
                onViewportChange={(next) => {
                    preview(next);
                    setViewport(next);
                }}
            >
                {nodes.map((node) => (
                    <div key={node.id} data-node-id={node.id} onMouseDown={(event) => controller.handleNodeMouseDown(event, node.id)}>
                        {node.title}
                    </div>
                ))}
            </CanvasViewport>
        );
    }
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const flush = () => {
        const pending = [...frames.values()];
        frames.clear();
        pending.forEach((callback) => callback(performance.now()));
    };
    await act(async () => root.render(<Harness />));
    try {
        const node = host.querySelector<HTMLElement>('[data-node-id="node-0"]')!;
        const grab = { x: 20, y: 30 };
        let mouse = { x: 60 + 120 * scale, y: 40 + 190 * scale };
        await act(async () => node.dispatchEvent(new dom.MouseEvent("mousedown", { bubbles: true, button: 0, clientX: mouse.x, clientY: mouse.y })));
        expect(host.querySelector<HTMLElement>("[data-canvas-viewport]")?.dataset.canvasNodeDragging).toBeUndefined();
        mouse = { x: mouse.x + 110, y: mouse.y + 77 };
        await act(async () => {
            window.dispatchEvent(new dom.MouseEvent("mousemove", { clientX: mouse.x, clientY: mouse.y }));
            flush();
        });
        expect(host.querySelector<HTMLElement>("[data-canvas-viewport]")?.dataset.canvasNodeDragging).toBe("true");
        for (const deltaY of [-120, 120, -120]) {
            await act(async () => {
                const wheel = wheelAt(mouse, deltaY);
                node.dispatchEvent(wheel);
                expect(wheel.defaultPrevented).toBe(true);
                flush();
            });
            mouse = { x: mouse.x + 31, y: mouse.y + 19 };
            await act(async () => {
                window.dispatchEvent(new dom.MouseEvent("mousemove", { clientX: mouse.x, clientY: mouse.y }));
                flush();
            });
            const [dx, dy] = node.style.translate.split(" ").map(parseFloat);
            expect(node.style.translate, host.innerHTML).not.toBe("");
            expect(latestViewport.x + (original[0].x + dx + grab.x) * latestViewport.k).toBeCloseTo(mouse.x, 6);
            expect(latestViewport.y + (original[0].y + dy + grab.y) * latestViewport.k).toBeCloseTo(mouse.y, 6);
        }
        // 最后一次缩放后直接松手，不依赖补发 mousemove。
        await act(async () => {
            node.dispatchEvent(wheelAt(mouse, 120));
            flush();
        });
        await act(async () => window.dispatchEvent(new dom.MouseEvent("mouseup", { clientX: mouse.x, clientY: mouse.y })));
        expect(latestViewport.x + (latestNodes[0].position.x + grab.x) * latestViewport.k).toBeCloseTo(mouse.x, 6);
        expect(latestViewport.y + (latestNodes[0].position.y + grab.y) * latestViewport.k).toBeCloseTo(mouse.y, 6);
        expect(latestNodes[1].position.x - latestNodes[0].position.x).toBeCloseTo(400, 6);
        expect(latestNodes[1].position.y - latestNodes[0].position.y).toBeCloseTo(440, 6);
    } finally {
        await act(async () => root.unmount());
        host.remove();
        frames.clear();
    }
});

test("平移中补入新视区，折返或结束后不累积预览节点", async () => {
    const nodes: CanvasNodeData[] = [1600, 1650, 3000].map((left) => ({ id: String(left), type: CanvasNodeType.Text, title: "镜头", position: { x: left, y: 60 }, width: 40, height: 30 }));
    const index = buildCanvasSpatialIndex(nodes.map((node) => ({ id: node.id, value: node, bounds: canvasNodeBounds(node) })));
    const connection = { connection: { id: "adjacent", fromNodeId: "1600", toNodeId: "1650" }, from: nodes[0], to: nodes[1] };
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    let queryCount = 0;
    let pageCommits = 0;
    function Harness() {
        const containerRef = useRef<HTMLDivElement>(null);
        useLayoutEffect(() => {
            pageCommits++;
        });
        return (
            <CanvasGestureRenderWindow
                containerRef={containerRef}
                viewport={{ x: 0, y: 0, k: 1 }}
                size={{ width: 400, height: 200 }}
                connections={[]}
                filterConnections={(entries) => entries}
                query={(bounds) => {
                    queryCount++;
                    const visible = index.query(bounds);
                    return { nodes: visible, connections: visible.includes(nodes[0]) ? [connection] : [] };
                }}
            >
                {(incoming, edges) => (
                    <div ref={containerRef} data-canvas-viewport>
                        {[...incoming.map((node) => node.id), ...edges.map((edge) => edge.connection.id)].join(",")}
                    </div>
                )}
            </CanvasGestureRenderWindow>
        );
    }
    try {
        await act(async () =>
            root.render(
                <main id="canvas-main">
                    <Harness />
                </main>,
            ),
        );
        const main = host.querySelector("#canvas-main")!;
        const container = host.querySelector<HTMLDivElement>("[data-canvas-viewport]")!;
        const move = (x: number) => act(async () => applyCanvasLiveViewport(container, { x, y: 0, k: 1 }));
        expect(main.hasAttribute("data-canvas-reduce-effects")).toBe(false);
        await act(async () => setCanvasGestureActive(container, "canvasViewportInteracting", true));
        expect(main.hasAttribute("data-canvas-reduce-effects")).toBe(true);
        await move(-1400);
        expect(container.textContent).toBe("1600,1650,adjacent");
        await move(-1410);
        expect(queryCount).toBe(1);
        await move(-2800);
        expect(container.textContent).toBe("3000");
        await move(0);
        expect(container.textContent).toBe("");
        await move(-1400);
        await act(async () => setCanvasGestureActive(container, "canvasViewportInteracting", false));
        expect(main.hasAttribute("data-canvas-reduce-effects")).toBe(false);
        expect(container.textContent).toBe("");
        expect(pageCommits).toBe(1);
    } finally {
        await act(async () => root.unmount());
        host.remove();
    }
});

test("节点面板跟随实时视口，容器尺寸只在布局变化时重新读取", async () => {
    const node: CanvasNodeData = { id: "image", type: CanvasNodeType.Image, title: "图片", position: { x: 200, y: 100 }, width: 100, height: 80 };
    const viewport = { x: 0, y: 0, k: 1 };
    const host = document.createElement("div");
    const container = document.createElement("div") as HTMLDivElement;
    let viewportWidth = 600;
    let dimensionReads = 0;
    Object.defineProperties(container, {
        clientWidth: { get: () => (++dimensionReads, viewportWidth) },
        clientHeight: { get: () => (++dimensionReads, 400) },
    });
    container.getBoundingClientRect = () => new dom.DOMRect(0, 0, viewportWidth, 400) as DOMRect;
    document.body.append(host, container);
    const root = createRoot(host);
    const containerRef = { current: container };
    try {
        await act(async () =>
            root.render(
                <CanvasNodePanelOverlay node={node} viewport={viewport} containerRef={containerRef} panelWidth={200}>
                    参数
                </CanvasNodePanelOverlay>,
            ),
        );
        const panel = host.querySelector<HTMLElement>("[data-canvas-node-panel]")!;
        const readsAfterMount = dimensionReads;
        await act(async () => applyCanvasLiveViewport(container, { ...viewport, x: 200, y: 40 }));
        expect(panel.style.transform).toBe("translate3d(350px, 230px, 0)");
        expect(dimensionReads).toBe(readsAfterMount);

        viewportWidth = 380;
        await act(async () => window.dispatchEvent(new Event("resize")));
        expect(panel.style.transform).toBe("translate3d(168px, 230px, 0)");
        expect(dimensionReads).toBeGreaterThan(readsAfterMount);
    } finally {
        await act(async () => root.unmount());
        host.remove();
        container.remove();
    }
});

test("平移暂停屏外挂载，跨入缓冲区时立即显示进入屏幕的节点", async () => {
    const nodes: CanvasNodeData[] = [0, 410, 550].map((x) => ({ id: String(x), type: CanvasNodeType.Text, title: `节点 ${x}`, position: { x, y: 0 }, width: 30, height: 30 }));
    const viewport = { x: 0, y: 0, k: 1 };
    const view = { left: 0, right: 400, top: 0, bottom: 200 };
    const size = { width: 400, height: 200 };
    const immediate = new Set(["0"]);
    const index = buildCanvasSpatialIndex(nodes.slice(1).map((node) => ({ id: node.id, value: node, bounds: canvasNodeBounds(node) })));
    const query = (bounds: typeof view) => ({ nodes: index.query(bounds), connections: [] });
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);

    function World({ containerRef, incoming }: { containerRef: React.RefObject<HTMLDivElement | null>; incoming: CanvasNodeData[] }) {
        const mounted = useCanvasProgressiveNodeMount(nodes, immediate, view, containerRef);
        return <div ref={containerRef}>{[...new Set([...mounted, ...incoming])].map((node) => node.id).join(",")}</div>;
    }

    function Harness() {
        const containerRef = useRef<HTMLDivElement>(null);
        return (
            <CanvasGestureRenderWindow containerRef={containerRef} viewport={viewport} size={size} connections={[]} filterConnections={(entries) => entries} query={query}>
                {(incoming) => <World containerRef={containerRef} incoming={incoming} />}
            </CanvasGestureRenderWindow>
        );
    }

    const flushFrame = () => {
        const pending = [...frames.values()];
        frames.clear();
        pending.forEach((frame) => frame(performance.now()));
    };
    try {
        await act(async () => root.render(<Harness />));
        const container = host.firstElementChild as HTMLDivElement;
        expect(container.textContent).toBe("0");
        await act(async () => {
            setCanvasGestureActive(container, "canvasViewportInteracting", true);
            flushFrame();
        });
        expect(container.textContent).toBe("0");
        await act(async () => applyCanvasLiveViewport(container, { ...viewport, x: -25 }));
        expect(container.textContent).toBe("0,410");
        await act(async () => applyCanvasLiveViewport(container, { ...viewport, x: -175 }));
        expect(container.textContent).toBe("0,410,550");
        await act(async () => {
            setCanvasGestureActive(container, "canvasViewportInteracting", false);
            flushFrame();
        });
        expect(container.textContent).toBe("0,410,550");
    } finally {
        await act(async () => root.unmount());
        host.remove();
        frames.clear();
    }
});

test("仅可编辑且被单独选中的连线显示随线剪刀，单击先选中，点击剪刀才断开", async () => {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const from: CanvasNodeData = { id: "from", title: "来源", type: CanvasNodeType.Text, position: { x: 0, y: 0 }, width: 200, height: 100 };
    const to = { ...from, id: "to", position: { x: 500, y: 0 } };
    const connection = { id: "edge", fromNodeId: from.id, toNodeId: to.id };
    const cuts: string[] = [];
    const cut = (id: string) => cuts.push(id);
    function Harness({ editable = true, dragging = false }: { editable?: boolean; dragging?: boolean }) {
        const [selected, setSelected] = useState(false);
        return (
            <svg>
                <ConnectionPath connection={connection} from={from} to={to} active selected={selected} hideVisual={dragging} visualMode="hover-only" onSelect={() => setSelected(true)} onCut={editable ? cut : undefined} />
            </svg>
        );
    }
    try {
        await act(() => root.render(<Harness />));
        const path = host.querySelector<SVGPathElement>("[data-connection-id]")!;
        const scissors = () => host.querySelector<SVGGElement>("[data-connection-scissors]");
        const matrix = () => ({ inverse: () => ({ a: 0.5, b: 0, c: 0, d: 0.5, e: -20, f: 0 }) });
        Object.defineProperty(path, "getScreenCTM", { value: matrix });
        Object.defineProperty(path.parentNode, "getScreenCTM", { value: matrix });
        const move = (clientX: number) =>
            act(() => {
                path.dispatchEvent(new PointerEvent("pointermove", { bubbles: true, clientX, clientY: 106 }));
            });
        move(740);
        expect(scissors()).toBeNull();
        act(() => {
            path.dispatchEvent(new MouseEvent("click", { bubbles: true, clientX: 740, clientY: 106 }));
        });
        expect(cuts).toEqual([]);
        const projectedX = () => Number.parseFloat(scissors()!.style.transform.slice("translate(".length));
        expect(projectedX()).toBeCloseTo(350);
        move(900);
        expect(projectedX()).toBeCloseTo(430);
        await act(() => root.render(<Harness dragging />));
        expect(scissors()).toBeNull();
        await act(() => root.render(<Harness editable={false} />));
        move(640);
        expect(scissors()).toBeNull();
        await act(() => root.render(<Harness />));
        move(700);
        act(() => {
            scissors()!.dispatchEvent(new MouseEvent("click", { bubbles: true }));
        });
        expect(cuts).toEqual(["edge"]);
        act(() => {
            scissors()!.dispatchEvent(new MouseEvent("mouseout", { bubbles: true }));
        });
        expect(scissors()).toBeNull();
    } finally {
        await act(() => root.unmount());
        host.remove();
    }
});

test("分区取景保留延迟测量图片后的跳转入口，按最新尺寸定位，用户平移后收起", async () => {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const image = (x: number): CanvasNodeData => ({ id: String(x), type: CanvasNodeType.Image, title: "图片", width: 360, height: 240, position: { x, y: 0 } });
    const far = image(120000);
    const nodesRef = { current: [...Array.from({ length: 11 }, (_, i) => image(i * 420)), far] };
    const viewportRef = { current: { x: 0, y: 0, k: 1 } };
    const size = { width: 1200, height: 800 };
    let view!: ReturnType<typeof useCanvasViewportController>;
    function Harness() {
        const containerRef = useRef<HTMLDivElement>(null);
        const [, setViewport] = useState(viewportRef.current);
        view = useCanvasViewportController({
            agentFocus: null,
            containerRef,
            nodesRef,
            viewportRef,
            size,
            selectedNodeIdsRef: useRef(new Set<string>()),
            setViewport,
            setSelectedNodeIds: noop,
            setSelectedConnectionId: noop,
            setContextMenu: noop,
            setDialogNodeId: noop,
        });
        return <div ref={containerRef}>{view.fitRegions && <CanvasRegionNotice fit={view.fitRegions} onNavigate={view.showRegion} onDismiss={view.dismissFitRegions} />}</div>;
    }
    try {
        await act(() => root.render(<Harness />));
        act(() => {
            view.fitCanvasContent();
            flushFrames(performance.now() + 300);
        });
        expect(host.textContent).toContain("已定位主体 11/12");
        nodesRef.current = nodesRef.current.map((node) => (node === far ? { ...node, width: 400, metadata: { naturalWidth: 800, naturalHeight: 480 } } : node));
        await act(() => root.render(<Harness />));
        const button = [...host.querySelectorAll("button")].find((element) => element.textContent === "远处 1")!;
        act(() => {
            button.click();
            flushFrames(performance.now() + 300);
        });
        expect(host.textContent).toContain("已定位远处 1/12");
        const { k, x } = viewportRef.current;
        expect(x + (far.position.x + 200) * k).toBeCloseTo(size.width / 2);
        act(() => view.handleViewportPreviewChange({ ...viewportRef.current, x: x + 5 }));
        expect(host.querySelector(".canvas-region-notice")).toBeNull();
    } finally {
        await act(() => root.unmount());
        host.remove();
    }
});

test("快捷菜单使用画布中心或最新指针，换算到缩放后的画布坐标；粘贴高亮只作用于新节点", async () => {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const node = (id: string): CanvasNodeData => ({ id, type: CanvasNodeType.Image, title: id, width: 160, height: 90, position: { x: 0, y: 0 } });
    const nodesRef = { current: [node("first"), node("second"), node("old")] };
    let view!: ReturnType<typeof useCanvasViewportController>;
    let menu: ContextMenuState | null = null;
    function Harness() {
        const containerRef = useRef<HTMLDivElement>(null);
        view = useCanvasViewportController({
            agentFocus: null,
            containerRef,
            nodesRef,
            viewportRef: useRef({ x: 20, y: 40, k: 2 }),
            size: { width: 800, height: 600 },
            selectedNodeIdsRef: useRef(new Set<string>()),
            setViewport: noop,
            setSelectedNodeIds: noop,
            setSelectedConnectionId: noop,
            setContextMenu: (value) => {
                menu = typeof value === "function" ? value(menu) : value;
            },
            setDialogNodeId: noop,
        });
        return (
            <div ref={containerRef}>
                {nodesRef.current.map(({ id }) => (
                    <div key={id} data-node-id={id} />
                ))}
            </div>
        );
    }
    try {
        await act(() => root.render(<Harness />));
        const el = host.firstElementChild!;
        el.getBoundingClientRect = () => new dom.DOMRect(10, 20, 800, 600) as unknown as DOMRect;
        view.openCreateMenu();
        expect(menu).toEqual({ type: "canvas", createOpen: true, x: 410, y: 320, position: { x: 190, y: 130 } });
        el.dispatchEvent(new dom.PointerEvent("pointermove", { clientX: 230, clientY: 200 }) as unknown as Event);
        view.openCreateMenu();
        expect(menu).toEqual({ type: "canvas", createOpen: true, x: 230, y: 200, position: { x: 100, y: 70 } });
        el.dispatchEvent(new dom.PointerEvent("pointerleave") as unknown as Event);
        view.openCreateMenu();
        expect(menu).toMatchObject({ x: 410, y: 320 });
        view.pulsePastedNodes(nodesRef.current.slice(0, 2));
        flushFrames();
        expect(Array.from(host.querySelectorAll("[data-agent-focus-pulse]"), (el) => el.getAttribute("data-node-id"))).toEqual(["first", "second"]);
    } finally {
        await act(() => root.unmount());
        host.remove();
        frames.clear();
    }
});

test("屏内节点和正在编辑的节点立即出现，远处节点按距离分批挂载，拖动时暂停", async () => {
    const { CanvasRenderGovernor, registerCanvasRenderer } = await import("@/lib/canvas/canvas-render-motion");
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const containerRef = { current: host };
    const unregister = registerCanvasRenderer(host, new CanvasRenderGovernor(4, 2));
    const view = { left: 0, top: 0, right: 400, bottom: 200 };
    const nodes: CanvasNodeData[] = [600, 400, 450, 500, 0, 900].map((x) => ({ id: String(x), type: CanvasNodeType.Text, title: String(x), position: { x, y: 0 }, width: 20, height: 20 }));
    const immediate = new Set(["0", "900"]);
    function World() {
        return useCanvasProgressiveNodeMount(nodes, immediate, view, containerRef)
            .map((node) => node.id)
            .join(",");
    }

    try {
        await act(async () => root.render(<World />));
        expect(host.textContent).toBe("0,900");
        act(() => flushFrames());
        expect(host.textContent).toBe("400,450,0,900");
        setCanvasGestureActive(host, "canvasNodeDragging", true);
        act(() => flushFrames());
        expect(host.textContent).toBe("400,450,0,900");
        setCanvasGestureActive(host, "canvasNodeDragging", false);
        act(() => flushFrames());
        expect(host.textContent).toContain("500");
    } finally {
        unregister();
        await act(async () => root.unmount());
        host.remove();
        frames.clear();
    }
});

test("慢帧只在停手后降档，马上继续手势会取消切换，静置不再请求帧", async () => {
    const { startCanvasRenderSession } = await import("@/lib/canvas/canvas-render-session");
    const { canvasRenderPolicy } = await import("@/lib/canvas/canvas-render-motion");
    const host = document.createElement("div");
    document.body.append(host);
    const changes: number[] = [];
    const session = startCanvasRenderSession(host, () => changes.push(canvasRenderPolicy(host).batch));
    try {
        expect(frames.size).toBe(0);
        expect(canvasRenderPolicy(host).batch).toBe(4);
        setCanvasGestureActive(host, "canvasViewportInteracting", true);
        for (let n = 0; n <= 250; n++) {
            session.recordUpdate(13);
            flushFrames(n * 16);
        }
        expect(canvasRenderPolicy(host).batch).toBe(4);
        flushFrames(4016);
        expect(frames.size).toBe(0);
        setCanvasGestureActive(host, "canvasViewportInteracting", false);
        setCanvasGestureActive(host, "canvasNodeDragging", true);
        await Bun.sleep(450);
        expect(changes).toEqual([]);
        setCanvasGestureActive(host, "canvasNodeDragging", false);
        await Bun.sleep(450);
        expect(changes).toEqual([2]);
        expect(frames.size).toBe(0);
    } finally {
        session.dispose();
        host.remove();
        frames.clear();
    }
});
