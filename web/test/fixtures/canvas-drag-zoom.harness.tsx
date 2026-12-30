import { expect, spyOn, test } from "bun:test";
import type { ComponentProps } from "react";
import { Window } from "happy-dom";
import type { CanvasDisplayConnection, CanvasNodeData, ContextMenuState, SelectionBox, ViewportTransform } from "@/types/canvas";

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
    SVGElement: dom.SVGElement,
    CSS: dom.CSS,
    ShadowRoot: dom.ShadowRoot,
    getComputedStyle: dom.getComputedStyle.bind(dom),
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
const { Minimap } = await import("@/components/canvas/canvas-mini-map");
const { CanvasRegionNotice } = await import("@/components/canvas/canvas-empty-viewport-notice");
const { CanvasConnectionCreateMenu, CanvasNodePanelOverlay, CanvasSelectionToolbar } = await import("@/components/canvas/canvas-workspace-overlays");
const { useCanvasViewportController } = await import("@/pages/canvas/use-canvas-viewport-controller");
const { useCanvasNodeOperations } = await import("@/pages/canvas/use-canvas-node-operations");
const { useCanvasSelectionController } = await import("@/pages/canvas/use-canvas-selection-controller");
const { subscribeCanvasNodeDragPreview, observeCanvasGestureActive, setCanvasGestureActive, applyCanvasLiveViewport, applyCanvasNodeSelectionPreview, canvasGridSnapSize } = await import("@/lib/canvas/canvas-live-viewport");
const { CanvasGestureRenderWindow } = await import("@/pages/canvas/canvas-gesture-render-window");
const { useCanvasProgressiveNodeMount } = await import("@/pages/canvas/use-canvas-progressive-node-mount");
const { buildCanvasSpatialIndex, canvasNodeBounds } = await import("@/lib/canvas/canvas-spatial-index");
const { CANVAS_WHEEL_GESTURE_IDLE_MS } = await import("@/lib/canvas/canvas-wheel-intent");
const { buildCanvasConnectionIndex } = await import("@/lib/canvas/canvas-connection-index");
const { applyCanvasEdgeSelectionPreview, queryCanvasConnectionHits } = await import("@/lib/canvas/canvas-connection-selection");
const { batchCellHandle } = await import("@/lib/canvas/canvas-batch-references");
const { useCanvasRenderModel } = await import("@/pages/canvas/use-canvas-render-model");
const { CanvasProjectWorldLayers } = await import("@/pages/canvas/canvas-project-world-layers");
const { canvasRenderPolicy } = await import("@/lib/canvas/canvas-render-motion");
const { createCanvasInteractionChannel } = await import("@/lib/canvas/canvas-interaction-channel");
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

test("连续捏合只逐帧补偿活动标题，普通标题按倍率校正，退出预览、取消和提交均清理局部倍率", async () => {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const containerRef = { current: null as HTMLDivElement | null };
    const selected: CanvasNodeData = { id: "selected", type: CanvasNodeType.Text, title: "选中", position: { x: 0, y: 80 }, width: 240, height: 160 };
    const normal = { ...selected, id: "normal", title: "普通", position: { x: 300, y: 80 } };
    function Harness({ preview = false }) {
        const [viewport, setViewport] = useState({ x: 0, y: 0, k: 1 });
        const props = {
            scale: viewport.k,
            isRelated: false,
            isFocusRelated: false,
            isConnectionTarget: false,
            showImageInfo: false,
            onMouseDown: noop,
            onHoverStart: noop,
            onHoverEnd: noop,
            onConnectStart: noop,
            onResize: noop,
            onContentChange: noop,
            onContextMenu: noop,
        };
        return (
            <CanvasViewport containerRef={containerRef} viewport={viewport} onViewportChange={setViewport}>
                <CanvasNode {...props} data={selected} isSelected />
                <CanvasNode {...props} data={normal} isSelected={false} renderLOD={preview ? "preview" : "full"} />
            </CanvasViewport>
        );
    }
    const title = (id: string) => host.querySelector<HTMLElement>(`[data-node-id="${id}"] .canvas-node-external-header`)!;
    const expectScale = (element: HTMLElement, scale?: number) => {
        expect(element.style.getPropertyValue("--canvas-live-scale")).toBe(scale === undefined ? "" : String(scale));
        expect(element.style.getPropertyValue("--canvas-live-inverse-scale")).toBe(scale === undefined ? "" : String(1 / scale));
    };
    try {
        await act(() => root.render(<Harness />));
        const surface = containerRef.current!;
        const start = () =>
            act(() => {
                surface.dispatchEvent(touchPointer("pointerdown", { x: 100, y: 100 }));
                surface.dispatchEvent(touchPointer("pointerdown", { x: 200, y: 100 }, 2));
            });
        const pinch = (x: number) =>
            act(() => {
                window.dispatchEvent(touchPointer("pointermove", { x, y: 100 }, 2));
                flushFrames();
            });
        start();
        pinch(225);
        expectScale(surface, 1);
        expectScale(title("selected"), 1.25);
        const first = title("normal");
        expectScale(first);
        pinch(300);
        expectScale(first, 2);
        pinch(350);
        expectScale(title("selected"), 2.5);
        expectScale(first, 2);
        await act(() => root.render(<Harness preview />));
        expect(first.isConnected).toBe(false);
        pinch(500);
        expectScale(first);
        await act(() => root.render(<Harness />));
        expectScale(title("normal"), 4);
        pinch(250);
        expectScale(title("normal"), 1.5);
        act(() => {
            window.dispatchEvent(touchPointer("pointercancel", { x: 250, y: 100 }, 2));
        });
        expectScale(surface, 1);
        expectScale(title("normal"));
        expectScale(title("selected"));
        start();
        pinch(400);
        act(() => {
            window.dispatchEvent(touchPointer("pointerup", { x: 400, y: 100 }, 2));
        });
        expectScale(surface, 3);
        expectScale(title("normal"));
        expectScale(title("selected"));
    } finally {
        await act(() => root.unmount());
        host.remove();
        frames.clear();
    }
});

test.each(["pointercancel", "blur", "pagehide", "visibilitychange"])("平移转双指捏合时隔离滚轮，%s 恢复手势前的视口且不提交", async (interruption) => {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const containerRef = { current: null as HTMLDivElement | null };
    const initial = { x: 40, y: 20, k: 1.2 };
    const commits: ViewportTransform[] = [];
    const previews: ViewportTransform[] = [];
    try {
        await act(() =>
            root.render(
                <CanvasViewport containerRef={containerRef} viewport={initial} onViewportChange={(value) => commits.push(value)} onViewportPreviewChange={(value) => previews.push(value)}>
                    <div />
                </CanvasViewport>,
            ),
        );
        const surface = containerRef.current!;
        const world = surface.querySelector<HTMLElement>("[data-canvas-world-layer]")!;
        const original = world.style.transform;
        const first = { x: 200, y: 100 };
        const second = { x: 300, y: 100 };
        act(() => {
            surface.dispatchEvent(touchPointer("pointerdown", { x: 160, y: 100 }));
            window.dispatchEvent(touchPointer("pointermove", first));
            surface.dispatchEvent(wheelAt(first, -120));
            flushFrames();
        });
        expect(previews).toEqual([{ x: 80, y: 20, k: 1.2 }]);
        expect(world.style.transform).not.toBe(original);
        act(() => {
            surface.dispatchEvent(touchPointer("pointerdown", second, 2));
            window.dispatchEvent(touchPointer("pointermove", { x: 400, y: 100 }, 2));
            surface.dispatchEvent(wheelAt(first, 120));
            window.dispatchEvent(touchPointer("pointercancel", second, 3));
        });
        expect(previews).toHaveLength(2);
        expect(previews.at(-1)?.k).toBeCloseTo(2.4);
        act(() => {
            if (interruption === "pointercancel") window.dispatchEvent(touchPointer("pointercancel", second, 2));
            else if (interruption === "visibilitychange") {
                const hidden = Object.getOwnPropertyDescriptor(document, "hidden");
                Object.defineProperty(document, "hidden", { configurable: true, value: true });
                try {
                    document.dispatchEvent(new Event("visibilitychange"));
                } finally {
                    if (hidden) Object.defineProperty(document, "hidden", hidden);
                    else Reflect.deleteProperty(document, "hidden");
                }
            } else window.dispatchEvent(new Event(interruption));
            window.dispatchEvent(touchPointer("pointerup", first));
            flushFrames();
        });
        expect(commits).toHaveLength(0);
        expect(previews.at(-1)).toEqual(initial);
        expect(world.style.transform).toBe(original);
        expect(surface.dataset.canvasViewportInteracting).toBeUndefined();
        expect(surface.hasPointerCapture(1) || surface.hasPointerCapture(2)).toBe(false);
    } finally {
        await act(() => root.unmount());
        host.remove();
        frames.clear();
    }
});

test("平移取消后可重新拖动，丢失指针捕获只结算本视口已松手的指针一次", async () => {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const containerRef = { current: null as HTMLDivElement | null };
    const commits: ViewportTransform[] = [];
    try {
        await act(() =>
            root.render(
                <CanvasViewport containerRef={containerRef} viewport={{ x: 10, y: 20, k: 1 }} onViewportChange={(value) => commits.push(value)}>
                    <div />
                </CanvasViewport>,
            ),
        );
        const surface = containerRef.current!;
        const pointer = (type: string, x: number, buttons = 0) => new dom.PointerEvent(type, { bubbles: true, button: 0, buttons, clientX: x, clientY: 50, pointerId: 5, pointerType: "mouse" });
        act(() => {
            surface.dispatchEvent(pointer("pointerdown", 100, 1));
            surface.dispatchEvent(pointer("pointermove", 160, 1));
            surface.dispatchEvent(pointer("pointercancel", 160));
            surface.dispatchEvent(pointer("pointerdown", 200, 1));
            surface.dispatchEvent(pointer("pointermove", 220, 1));
            surface.dispatchEvent(pointer("lostpointercapture", 220, 1));
            surface.firstElementChild!.dispatchEvent(pointer("lostpointercapture", 220));
        });
        expect(commits).toHaveLength(0);
        act(() => {
            surface.dispatchEvent(pointer("pointermove", 230, 1));
            surface.dispatchEvent(pointer("lostpointercapture", 230));
            surface.dispatchEvent(pointer("pointerup", 230));
        });
        expect(commits).toEqual([{ x: 40, y: 20, k: 1 }]);
    } finally {
        await act(() => root.unmount());
        host.remove();
        frames.clear();
    }
});

test("双击批图操作按钮不切组、不打开图片，双击卡片主体仍可切组和预览", async () => {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const photo: CanvasNodeData = { id: "photo", type: CanvasNodeType.Image, title: "图", position: { x: 0, y: 0 }, width: 300, height: 200, metadata: { batchRootId: "batch", content: "/photo.png" } };
    const batch: CanvasNodeData = { ...photo, id: "batch", metadata: { isBatchRoot: true, status: "error" } };
    const opened: string[] = [];
    const props = {
        scale: 1,
        isSelected: true,
        isRelated: false,
        isFocusRelated: false,
        isConnectionTarget: false,
        showImageInfo: false,
        onMouseDown: noop,
        onHoverStart: noop,
        onHoverEnd: noop,
        onConnectStart: noop,
        onResize: noop,
        onContentChange: noop,
        onContextMenu: noop,
        onRetry: noop,
        onViewImage: (node: CanvasNodeData) => opened.push(node.id),
        onToggleBatch: (id: string) => opened.push(id),
    };
    try {
        await act(() =>
            root.render(
                <>
                    <CanvasNode {...props} data={photo} />
                    <CanvasNode {...props} data={batch} batchCount={3} />
                </>,
            ),
        );
        const doubleClick = (selector: string) => host.querySelector(selector)!.dispatchEvent(new dom.MouseEvent("dblclick", { bubbles: true, detail: 2 }));
        act(() => {
            doubleClick('[aria-label="下载图片"] svg');
            doubleClick('[aria-label="展开图片组"]');
            doubleClick('[data-node-id="batch"] .canvas-gen-action');
        });
        expect(opened).toEqual([]);
        act(() => {
            doubleClick('[data-node-id="photo"] .canvas-node-shell');
            doubleClick('[data-node-id="batch"] .canvas-node-shell');
        });
        expect(opened).toEqual(["photo", "batch"]);
    } finally {
        await act(() => root.unmount());
        host.remove();
        frames.clear();
    }
});

test.each(["节点", "框选"])("%s拖到边缘，静止指针持续平移并在抬手时一次提交", async (kind) => {
    const source = { id: "source", title: "起点", type: CanvasNodeType.Text, position: { x: 60, y: 60 }, width: 100, height: 100 };
    const target = { ...source, id: "target", position: { x: 1010, y: 100 }, width: 50 };
    const viewportRef = { current: { x: 0, y: 0, k: 1 } };
    const selectedNodeIdsRef = { current: new Set<string>() };
    const commits: ViewportTransform[] = [];
    let written: CanvasNodeData[] = [];
    let view!: ReturnType<typeof useCanvasViewportController>;
    let controller!: ReturnType<typeof useCanvasSelectionController>;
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
        controller = useCanvasSelectionController({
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
        expect(controller.isSelectionGestureActive()).toBe(true);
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
        expect(controller.isSelectionGestureActive()).toBe(true);
        act(() => window.dispatchEvent(touchPointer("pointerup", end)));
        expect(controller.isSelectionGestureActive()).toBe(false);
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

function connectionQuery(nodes: CanvasNodeData[], entries: CanvasDisplayConnection[]) {
    const scene = {
        index: buildCanvasConnectionIndex(
            nodes,
            entries.map(({ connection }) => connection),
        ).index,
        nodeById: new Map(nodes.map((node) => [node.id, node])),
        interactionChannel: createCanvasInteractionChannel(),
        filterConnections: (connections: CanvasDisplayConnection[]) => connections,
    };
    return (bounds: Parameters<typeof queryCanvasConnectionHits>[0]) => queryCanvasConnectionHits(bounds, scene);
}

test("拖框预览可见连线，抬手才提交，命中节点时不选连线", async () => {
    const from = { id: "from", type: CanvasNodeType.Text, title: "起点", position: { x: 0, y: 0 }, width: 100, height: 100 };
    const group = { ...from, id: "group", type: CanvasNodeType.Frame, position: { x: 830, y: 0 } };
    const to = { ...from, id: "to", position: { x: 800, y: 0 }, parentId: group.id };
    const targets = [to, { ...to, id: "to-2", position: { x: 800, y: 40 } }];
    const entries = targets.map((target, i) => ({ connection: { id: i ? "b" : "a", fromNodeId: from.id, toNodeId: target.id }, from, to: target }));
    const query = connectionQuery([from, ...targets], entries);
    let edges = new Set<string>();
    let nodes = new Set<string>();
    function Harness() {
        const containerRef = useRef<HTMLDivElement>(null);
        const controller = useCanvasSelectionController({
            containerRef,
            nodesRef: useRef([from, ...targets, group]),
            viewportRef: useRef({ x: 0, y: 0, k: 1 }),
            selectedNodeIdsRef: useRef(nodes),
            edgeSelection: {
                selectedIds: edges,
                query,
                commit: (ids) => {
                    edges = ids;
                },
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
                <div data-node-id={group.id} />
                <div data-node-id={to.id} onPointerDown={(event) => controller.handleNodeMouseDown(event, to.id)} />
                <svg>
                    {entries.map((entry) => (
                        <ConnectionPath key={entry.connection.id} {...entry} active={false} onSelect={noop} />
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
        const frame = viewport.querySelector<HTMLElement>('[data-node-id="group"]')!;
        const child = viewport.querySelector<HTMLElement>('[data-node-id="to"]')!;
        // 只擦过分组外的子节点，两种拖动方向都应选中整组，且不选连线。
        for (const [start, end, previous] of [
            [770, 810, from.id],
            [810, 770, to.id],
        ] as const) {
            act(() => viewport.dispatchEvent(pointer("pointerdown", start, -10)));
            act(() => {
                window.dispatchEvent(pointer("pointermove", end, 60));
                flushFrames();
            });
            expect(nodes).toEqual(new Set([previous]));
            expect(frame.dataset.canvasSelectionPreview).toBe("include");
            expect(child.dataset.canvasSelectionPreview).toBe(previous === to.id ? "remove" : undefined);
            act(() => window.dispatchEvent(pointer("pointerup", end, 60)));
            expect(nodes).toEqual(new Set(["group"]));
            expect(frame.dataset.canvasSelectionPreview).toBeUndefined();
            expect(child.dataset.canvasSelectionPreview).toBeUndefined();
            expect(edges.size).toBe(0);
            act(() => child.dispatchEvent(pointer("pointerdown", 810, 30)));
            act(() => window.dispatchEvent(pointer("pointerup", 810, 30)));
            expect(nodes).toEqual(new Set(["to"]));
        }
    } finally {
        await act(() => root.unmount());
        host.remove();
    }
});

test("框选随边缘平移跨出初始视口，补入的连线能预览，移出渲染窗口的线仍提交", async () => {
    const makeEdge = (id: string, x: number) => {
        const from = { id: id + "-from", type: CanvasNodeType.Text, title: "上", position: { x: x - 100, y: 0 }, width: 100, height: 100 };
        const to = { ...from, id: id + "-to", position: { x, y: 400 } };
        return { connection: { id, fromNodeId: from.id, toNodeId: to.id }, from, to };
    };
    const entries = [makeEdge("start", 750), makeEdge("next", 1040)];
    const nodes = entries.flatMap(({ from, to }) => [from, to]);
    const query = connectionQuery(nodes, entries);
    const viewportRef = { current: { x: 0, y: 0, k: 1 } };
    let selected = new Set<string>();
    function Harness() {
        const [page, setPage] = useState(0);
        const containerRef = useRef<HTMLDivElement>(null);
        const controller = useCanvasSelectionController({
            containerRef,
            nodesRef: useRef(nodes),
            viewportRef,
            edgePanViewport: {
                viewportRef,
                readContainerRect: () => ({ left: 0, top: 0, width: 1000, height: 600 }),
                preview(next) {
                    viewportRef.current = next;
                    setPage(next.x <= -40 ? 1 : 0);
                },
                commit: noop,
            },
            selectedNodeIdsRef: useRef(new Set<string>()),
            edgeSelection: {
                selectedIds: selected,
                query,
                commit: (ids) => {
                    selected = ids;
                },
            },
            historyPausedRef: useRef(false),
            screenToCanvas: (x, y) => ({ x: x - viewportRef.current.x, y }),
            setNodes: noop,
            setSelectedNodeIds: noop,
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
                    <ConnectionPath key={page} {...entries[page]} active={false} onSelect={noop} />
                </svg>
            </div>
        );
    }
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    try {
        await act(() => root.render(<Harness />));
        const viewport = host.querySelector<HTMLElement>("[data-canvas-viewport]")!;
        const end = { x: 1000, y: 280 };
        act(() => {
            viewport.dispatchEvent(touchPointer("pointerdown", { x: 500, y: 220 }));
            window.dispatchEvent(touchPointer("pointermove", end));
            flushFrames(0);
        });
        expect(host.querySelector<SVGPathElement>('[data-connection-id="start"]')!.style.stroke).toBe("var(--workspace-accent)");
        act(() => {
            flushFrames(50);
            flushFrames(100);
        });
        expect(selected.size).toBe(0);
        expect(host.querySelector('[data-connection-id="start"]')).toBeNull();
        const next = host.querySelector<SVGPathElement>('[data-connection-id="next"]')!;
        expect(next.style.stroke).toBe("var(--workspace-accent)");
        act(() => window.dispatchEvent(touchPointer("pointerup", end)));
        expect(selected).toEqual(new Set(["start", "next"]));
        expect(next.style.stroke).toBe("");
        act(() => {
            viewport.dispatchEvent(touchPointer("pointerdown", { x: 800, y: 220 }));
            window.dispatchEvent(touchPointer("pointermove", end));
            flushFrames(150);
        });
        expect(next.style.stroke).toBe("var(--workspace-accent)");
        act(() => window.dispatchEvent(touchPointer("pointercancel", end)));
        expect(next.style.stroke).toBe("");
        expect(selected).toEqual(new Set(["start", "next"]));
    } finally {
        await act(() => root.unmount());
        host.remove();
        frames.clear();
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
function wheelAt(point: { x: number; y: number }, deltaY: number, modifier: "ctrlKey" | "metaKey" = "ctrlKey") {
    const event = new dom.WheelEvent("wheel", { bubbles: true, cancelable: true, deltaY });
    Object.defineProperties(event, { clientX: { value: point.x }, clientY: { value: point.y }, [modifier]: { value: true } });
    return event;
}

test.each([
    { snapToGrid: false, gridSize: undefined, x: 400, y: 137 },
    { snapToGrid: true, gridSize: undefined, x: 408, y: 144 },
    { snapToGrid: true, gridSize: canvasGridSnapSize("dots", "sparse"), x: 396, y: 144 },
])("网格吸附 %o 时辅助线匹配实际落点，松手提交并清理手势", async ({ snapToGrid, gridSize, x, y }) => {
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
            gridSize,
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
        // 第一次右边缘位于 398，贴近目标左边缘 400；随后左边缘依次靠近、离开、再次靠近。
        expect(guides.slice(-4)).toEqual(snapToGrid ? [undefined, undefined, undefined, undefined] : [400, 400, undefined, 400]);
        expect(commits).toBe(afterDragStart);
        await act(async () => window.dispatchEvent(new dom.MouseEvent("mouseup", { clientX: 443, clientY: 177 })));
        expect(written?.[0].position).toEqual({ x, y });
        expect(node.style.translate).toBe("");
        expect(activity).toEqual([false, true, false]);
    } finally {
        stop();
        await act(async () => root.unmount());
        host.remove();
    }
});

const moving: CanvasNodeData = { id: "moving", type: CanvasNodeType.Text, title: "镜头", position: { x: 100, y: 100 }, width: 100, height: 100 };
const frameNode: CanvasNodeData = { ...moving, id: "frame", type: CanvasNodeType.Frame, position: { x: 300, y: 50 }, width: 300, height: 300 };

test.each(["节点", "框选"])("%s仅由发起指针结束，中断后撤回预览且可继续操作", async (kind) => {
    const drag = kind === "节点";
    const containerRef = { current: null as HTMLDivElement | null };
    const historyPausedRef = { current: false };
    const selectedNodeIdsRef = { current: new Set<string>() };
    const nodesRef = {
        current: [
            { ...moving, metadata: { content: "已完成的分镜" } },
            { ...frameNode, metadata: { folder: { assetFolderId: "one" } } },
        ],
    };
    const writes: CanvasNodeData[][] = [];
    const archived: string[] = [];
    let controller!: ReturnType<typeof useCanvasSelectionController>;
    function Harness() {
        const viewportRef = useRef({ x: 0, y: 0, k: 1 });
        controller = useCanvasSelectionController({
            containerRef,
            historyPausedRef,
            selectedNodeIdsRef,
            nodesRef,
            viewportRef,
            screenToCanvas: (x, y) => ({ x, y }),
            setNodes: (next) => writes.push(typeof next === "function" ? next(nodesRef.current) : next),
            onLinkedFolderDrop: (folder) => archived.push(folder.id),
            setSelectedNodeIds: noop,
            setSelectedConnectionId: noop,
            cancelPendingConnectionCreate: noop,
            onCanvasSelectionStart: noop,
            onNodeInteractionStart: noop,
            onNodeClick: noop,
            onDeselect: noop,
        });
        return (
            <CanvasViewport containerRef={containerRef} viewport={viewportRef.current} onViewportChange={noop} boxSelectEnabled onCanvasMouseDown={controller.handleCanvasMouseDown} onCanvasDeselect={controller.deselectCanvas}>
                <div data-node-id="moving" onMouseDown={(event) => controller.handleNodeMouseDown(event, moving.id)} />
            </CanvasViewport>
        );
    }
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    try {
        await act(() => root.render(<Harness />));
        const viewport = containerRef.current!;
        const node = host.querySelector<HTMLElement>("[data-node-id]")!;
        const start = drag ? node : viewport;
        const from = { clientX: drag ? 140 : 70, clientY: drag ? 140 : 70 };
        const to = { clientX: drag ? 443 : 210, clientY: 177 };
        const pointer = (type: string, init: PointerEventInit = {}) => new dom.PointerEvent(type, { bubbles: true, cancelable: true, pointerId: 7, pointerType: "mouse", isPrimary: true, button: 0, ...to, ...init });
        const begin = () => {
            act(() => {
                start.dispatchEvent(pointer("pointerdown", { ...from, buttons: 1 }));
                if (drag) node.dispatchEvent(new dom.MouseEvent("mousedown", { bubbles: true, button: 0, buttons: 1, ...from }));
                window.dispatchEvent(pointer("pointermove", { buttons: 1 }));
                flushFrames();
            });
            expect(controller.isSelectionGestureActive()).toBe(true);
            expect(historyPausedRef.current).toBe(drag);
            if (drag) expect(node.style.translate).not.toBe("");
            else expect(controller.selectionBox).not.toBeNull();
        };
        const release = () =>
            act(() => {
                window.dispatchEvent(pointer("pointerup"));
                window.dispatchEvent(new dom.MouseEvent("mouseup", { button: 0, ...to }));
            });
        for (const interrupt of ["lostpointercapture", "pagehide", "pointercancel"]) {
            begin();
            const preview = node.style.translate;
            act(() => {
                window.dispatchEvent(new dom.MouseEvent("mouseup", { button: 1, buttons: 1, ...to }));
                window.dispatchEvent(pointer("pointerup", { button: 2, buttons: 1 }));
                window.dispatchEvent(pointer("pointermove", { pointerId: 12, clientX: 900, buttons: 1 }));
                window.dispatchEvent(pointer("pointerup", { pointerId: 12 }));
                window.dispatchEvent(touchPointer("pointercancel", { x: 0, y: 0 }, 3));
                viewport.dispatchEvent(touchPointer("pointerdown", { x: 50, y: 50 }));
                window.dispatchEvent(touchPointer("pointerup", { x: 50, y: 50 }));
                node.dispatchEvent(pointer("lostpointercapture", { buttons: 1 }));
                flushFrames();
            });
            expect(controller.isSelectionGestureActive()).toBe(true);
            expect(writes).toHaveLength(0);
            expect(archived).toEqual([]);
            expect(selectedNodeIdsRef.current.has("moving")).toBe(drag);
            if (drag) expect(node.style.translate).toBe(preview);
            else expect(controller.selectionBox?.currentWorldX).toBe(210);
            act(() => {
                if (interrupt === "pagehide") window.dispatchEvent(new dom.Event("pagehide"));
                else viewport.dispatchEvent(pointer(interrupt, { buttons: 1 }));
            });
            expect(controller.isSelectionGestureActive()).toBe(false);
            expect(historyPausedRef.current).toBe(false);
            expect(controller.selectionBox).toBeNull();
            expect(node.style.translate).toBe("");
            release();
            expect(writes).toHaveLength(0);
            expect(archived).toEqual([]);
            if (!drag) expect(selectedNodeIdsRef.current.size).toBe(0);
        }
        begin();
        // 框选会阻止兼容鼠标事件，Chrome 在左键先松开时只报告 pointermove。
        act(() => {
            window.dispatchEvent(pointer("pointermove", { button: 1, buttons: 5 }));
            window.dispatchEvent(pointer("pointermove", { button: 0, buttons: 4 }));
        });
        expect(controller.isSelectionGestureActive()).toBe(false);
        act(() => {
            window.dispatchEvent(pointer("pointermove", { button: -1, buttons: 4, clientX: 10 }));
            window.dispatchEvent(pointer("pointerup", { button: 1, clientX: 10 }));
            viewport.dispatchEvent(pointer("lostpointercapture", { button: 1, clientX: 0, clientY: 0 }));
        });
        expect(writes).toHaveLength(drag ? 1 : 0);
        expect(archived).toEqual(drag ? ["frame"] : []);
        expect([...selectedNodeIdsRef.current]).toEqual(["moving"]);
        expect(historyPausedRef.current).toBe(false);
        // 已松手的失捕事件可能没有坐标，仍用最后一次有效位置，随后到达的 up 不重复归档。
        begin();
        act(() => viewport.dispatchEvent(pointer("lostpointercapture", { buttons: 0, clientX: 0, clientY: 0 })));
        expect(controller.isSelectionGestureActive()).toBe(false);
        release();
        expect(archived).toEqual(drag ? ["frame", "frame"] : []);
        expect([...selectedNodeIdsRef.current]).toEqual(["moving"]);
    } finally {
        await act(() => root.unmount());
        host.remove();
        frames.clear();
    }
});

async function dragDuringUpdate(start: CanvasNodeData[], updated: CanvasNodeData[], moveAgain = false) {
    const nodesRef = { current: start };
    const historyPausedRef = { current: false };
    const writes: CanvasNodeData[][] = [];
    const archived: string[] = [];
    let selection!: ReturnType<typeof useCanvasSelectionController>;
    function Harness() {
        const containerRef = useRef<HTMLDivElement>(null);
        selection = useCanvasSelectionController({
            containerRef,
            nodesRef,
            historyPausedRef,
            viewportRef: useRef({ x: 0, y: 0, k: 1 }),
            selectedNodeIdsRef: useRef(new Set<string>()),
            screenToCanvas: (x, y) => ({ x, y }),
            setNodes: (next) => writes.push(typeof next === "function" ? next(nodesRef.current) : next),
            onLinkedFolderDrop: (folder) => archived.push(folder.id),
            setSelectedNodeIds: noop,
            setSelectedConnectionId: noop,
            cancelPendingConnectionCreate: noop,
            onCanvasSelectionStart: noop,
            onNodeInteractionStart: noop,
            onNodeClick: noop,
            onDeselect: noop,
        });
        return (
            <div ref={containerRef} data-canvas-viewport onPointerDown={selection.handleCanvasMouseDown}>
                <div data-node-id={start[0].id} onMouseDown={(event) => selection.handleNodeMouseDown(event, start[0].id)} />
            </div>
        );
    }
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    try {
        await act(() => root.render(<Harness />));
        const node = host.querySelector<HTMLElement>("[data-node-id]")!;
        const move = () =>
            act(() => {
                window.dispatchEvent(new dom.MouseEvent("mousemove", { clientX: 443, clientY: 177 }));
                flushFrames();
            });
        act(() => node.dispatchEvent(new dom.MouseEvent("mousedown", { bubbles: true, clientX: 140, clientY: 140, button: 0 })));
        expect(selection.isSelectionGestureActive()).toBe(true);
        move();
        expect(historyPausedRef.current).toBe(true);
        nodesRef.current = updated;
        if (moveAgain) move();
        const stillDragging = selection.isSelectionGestureActive();
        act(() => window.dispatchEvent(new dom.MouseEvent("mouseup", { clientX: 443, clientY: 177 })));
        expect(selection.isSelectionGestureActive()).toBe(false);
        expect(historyPausedRef.current).toBe(false);
        expect(node.style.translate).toBe("");
        expect(selection.frameDropTargetId).toBeNull();
        return { writes, archived, stillDragging };
    } finally {
        await act(() => root.unmount());
        host.remove();
    }
}

test("拖动时被移动、锁定、删除或改组，在移动帧或直接抬手时取消，不写回旧坐标", async () => {
    for (const next of [[{ ...moving, position: { x: 102, y: 200 } }], [{ ...moving, metadata: { locked: true } }], [{ ...moving, width: 150 }], [{ ...moving, parentId: "frame" }, frameNode], [{ ...moving, metadata: { batchRootId: "new" } }], []])
        expect((await dragDuringUpdate([moving], next)).writes).toHaveLength(0);
    const interrupted = await dragDuringUpdate([moving], [{ ...moving, metadata: { locked: true } }], true);
    expect(interrupted.stillDragging).toBe(false);
    expect(interrupted.writes).toHaveLength(0);
});

test("所在分组折叠、拖动中的组成员增减和批次成员变化会取消整次拖动", async () => {
    const child = { ...moving, parentId: frameNode.id };
    const folded = { ...frameNode, metadata: { frame: { collapsed: true } } };
    expect((await dragDuringUpdate([child, frameNode], [child, folded])).writes).toHaveLength(0);
    expect((await dragDuringUpdate([frameNode], [frameNode, child])).writes).toHaveLength(0);
    expect((await dragDuringUpdate([frameNode, child], [frameNode])).writes).toHaveLength(0);
    const batch = { ...moving, metadata: { batchChildIds: ["one"] } };
    const item = { ...moving, id: "one", metadata: { batchRootId: batch.id } };
    expect((await dragDuringUpdate([batch, item], [{ ...batch, metadata: { batchChildIds: [] } }, item])).writes).toHaveLength(0);
});

test("后台字段变化不打断拖动，无关节点移位时按最新边界吸附，不使用旧的归档目标", async () => {
    const other = { ...moving, id: "target", position: { x: 400, y: 400 } };
    const changed = { ...moving, title: "新结果", metadata: { content: "新内容" } };
    const folder = { ...frameNode, metadata: { folder: { assetFolderId: "one" } } };
    const start = [{ ...moving, metadata: { content: "内容" } }, other, folder];
    const next = [changed, { ...other, position: { x: 406, y: 400 } }, { ...folder, position: { x: 800, y: 800 } }];
    const result = await dragDuringUpdate(start, next, true);
    expect(result.stillDragging).toBe(true);
    expect(result.writes).toHaveLength(1);
    expect(result.writes[0][0]).toMatchObject({ title: "新结果", position: { x: 406, y: 137 }, metadata: { content: "新内容" } });
    expect(result.archived).toEqual([]);
    expect((await dragDuringUpdate([moving, other], [changed, { ...other, position: { x: 600, y: 600 } }])).writes[0][0].position.x).toBe(403);
    expect((await dragDuringUpdate(start, [changed, other, folder])).archived).toEqual(["frame"]);
});

test("节点面板、工具栏与真实 Portal 内 Ctrl/⌘+滚轮只滚动对应菜单，普通滚轮和其他弹出菜单不被拦截", async () => {
    const { Popover } = await import("antd");
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const changes: ViewportTransform[] = [];
    function Harness() {
        const containerRef = useRef<HTMLDivElement>(null);
        const viewport = { x: 0, y: 0, k: 1 };
        return (
            <section>
                <CanvasViewport containerRef={containerRef} viewport={viewport} onViewportPreviewChange={(next) => changes.push(next)} onViewportChange={noop}>
                    <span />
                </CanvasViewport>
                <div data-canvas-node-toolbar>
                    <button id="tool" />
                </div>
                <CanvasNodePanelOverlay node={moving} viewport={viewport} containerRef={containerRef}>
                    <div id="outer" style={{ overflowY: "auto" }}>
                        <div id="inner" style={{ overflowY: "auto" }}>
                            <button id="item" />
                        </div>
                    </div>
                    <Popover
                        open
                        content={
                            <div id="popup" style={{ overflowY: "auto" }}>
                                <button id="choice" />
                            </div>
                        }
                    >
                        <button>参数</button>
                    </Popover>
                </CanvasNodePanelOverlay>
                <Popover
                    open
                    content={
                        <div id="other-popup" style={{ overflowY: "auto" }}>
                            无关菜单
                        </div>
                    }
                >
                    <button>其他</button>
                </Popover>
            </section>
        );
    }
    try {
        await act(async () => root.render(<Harness />));
        const find = (id: string) => document.getElementById(id)!;
        const scroll = (id: string, amount: number, modifier: "ctrlKey" | "metaKey" = "ctrlKey") => {
            const event = wheelAt({ x: 10, y: 10 }, amount, modifier);
            act(() => {
                find(id).dispatchEvent(event);
                flushFrames();
            });
            return event.defaultPrevented;
        };
        for (const id of ["inner", "outer", "popup", "other-popup"]) Object.defineProperties(find(id), { scrollHeight: { value: 300 }, clientHeight: { value: 200 } });
        expect(host.contains(find("popup"))).toBe(false);
        expect(scroll("tool", 30)).toBe(true);
        expect(scroll("item", 130)).toBe(true);
        expect(find("inner").scrollTop).toBe(100);
        expect(scroll("item", 50, "metaKey")).toBe(true);
        expect(find("outer").scrollTop).toBe(50);
        expect(scroll("choice", 120)).toBe(true);
        expect(find("popup").scrollTop).toBe(100);
        expect(scroll("choice", 30)).toBe(true);
        expect(scroll("other-popup", 40)).toBe(false);
        expect(find("other-popup").scrollTop).toBe(0);
        const ordinary = new dom.WheelEvent("wheel", { bubbles: true, cancelable: true, deltaY: 10 });
        find("item").dispatchEvent(ordinary as unknown as Event);
        expect(ordinary.defaultPrevented).toBe(false);
        expect(changes).toHaveLength(0);
    } finally {
        await act(() => root.unmount());
        host.remove();
    }
});

test("手动缩放到 800% 时步进、滚轮、双指捏合保持各自锚点，自动取景沿用原倍率", async () => {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const size = { width: 1000, height: 700 };
    const viewportRef = { current: { x: 80, y: 40, k: 1 } };
    const photo: CanvasNodeData = { id: "small", type: CanvasNodeType.Image, title: "小图", position: { x: 400, y: 300 }, width: 100, height: 100 };
    let view!: ReturnType<typeof useCanvasViewportController>;
    function Harness() {
        const containerRef = useRef<HTMLDivElement>(null);
        const [viewport, setViewport] = useState(viewportRef.current);
        view = useCanvasViewportController({
            agentFocus: null,
            containerRef,
            viewportRef,
            size,
            nodesRef: useRef([photo]),
            selectedNodeIdsRef: useRef(new Set<string>()),
            setViewport,
            setSelectedNodeIds: noop,
            setSelectedConnectionId: noop,
            setContextMenu: noop,
            setDialogNodeId: noop,
        });
        return (
            <CanvasViewport containerRef={containerRef} viewport={viewport} onViewportChange={view.handleViewportChange} onViewportPreviewChange={view.handleViewportPreviewChange}>
                <div data-canvas-world-layer />
            </CanvasViewport>
        );
    }
    const anchor = (x: number, y: number) => ({ x: (x - viewportRef.current.x) / viewportRef.current.k, y: (y - viewportRef.current.y) / viewportRef.current.k });
    try {
        await act(() => root.render(<Harness />));
        const surface = host.querySelector<HTMLDivElement>("[data-canvas-viewport]")!;
        surface.getBoundingClientRect = () => new dom.DOMRect(0, 0, size.width, size.height) as unknown as DOMRect;
        surface.setPointerCapture = noop;
        const center = anchor(500, 350);
        act(() => {
            view.setZoomScale(7.95);
            view.zoomCanvasIn();
        });
        expect(viewportRef.current.k).toBe(8);
        expect(anchor(500, 350)).toEqual(center);
        act(() => {
            view.focusCanvasImageNode(photo.id);
            flushFrames(performance.now() + 500);
        });
        expect(viewportRef.current.k).toBe(2);
        act(() => {
            view.fitCanvasContent();
            flushFrames(performance.now() + 500);
        });
        expect(viewportRef.current.k).toBe(1);
        const cursor = anchor(300, 120);
        act(() => {
            for (let i = 0; i < 16; i++) surface.dispatchEvent(wheelAt({ x: 300, y: 120 }, -120));
            flushFrames();
        });
        expect(viewportRef.current.k).toBe(8);
        expect(anchor(300, 120).x).toBeCloseTo(cursor.x);
        expect(anchor(300, 120).y).toBeCloseTo(cursor.y);
        act(() => {
            surface.dispatchEvent(touchPointer("pointerdown", { x: 250, y: 120 }, 1));
            surface.dispatchEvent(touchPointer("pointerdown", { x: 350, y: 120 }, 2));
            window.dispatchEvent(touchPointer("pointermove", { x: 300, y: 120 }, 2));
        });
        expect(viewportRef.current.k).toBe(4);
        expect(anchor(275, 120).x).toBeCloseTo(cursor.x);
        act(() => {
            window.dispatchEvent(touchPointer("pointermove", { x: 450, y: 120 }, 2));
            window.dispatchEvent(touchPointer("pointerup", { x: 450, y: 120 }, 2));
        });
        expect(viewportRef.current.k).toBe(8);
        expect(anchor(350, 120).x).toBeCloseTo(cursor.x);
        expect(anchor(350, 120).y).toBeCloseTo(cursor.y);
        expect(surface.style.getPropertyValue("--canvas-committed-scale")).toBe("8");
        expect(surface.style.getPropertyValue("--canvas-live-inverse-scale")).toBe("0.125");
    } finally {
        await act(() => root.unmount());
        host.remove();
        frames.clear();
    }
});

test("滚轮最后一帧尚未绘制时，拖动和快捷键先同步倍率，输入框和修饰键不打断", async () => {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const commits: ViewportTransform[] = [];
    let last = { x: 0, y: 0, k: 1 };
    const beforeInput: number[] = [];
    function Harness() {
        const containerRef = useRef<HTMLDivElement>(null);
        const [viewport, setViewport] = useState(last);
        return (
            <CanvasViewport
                containerRef={containerRef}
                viewport={viewport}
                onViewportPreviewChange={(next) => {
                    last = next;
                }}
                onViewportChange={(next) => {
                    commits.push(next);
                    setViewport(next);
                }}
            >
                <div data-node-id="a" onPointerDown={() => beforeInput.push(commits.length)} onKeyDown={() => beforeInput.push(commits.length)} />
                <input />
            </CanvasViewport>
        );
    }
    try {
        await act(() => root.render(<Harness />));
        const node = host.querySelector<HTMLElement>("[data-node-id]")!;
        const point = { x: 300, y: 120 };
        act(() => {
            node.dispatchEvent(wheelAt(point, -120));
            node.dispatchEvent(wheelAt(point, -120));
            node.dispatchEvent(new dom.PointerEvent("pointerdown", { bubbles: true, button: 0 }));
        });
        expect(beforeInput).toEqual([1]);
        expect(commits).toEqual([last]);
        act(() => {
            node.dispatchEvent(wheelAt(point, 120));
            host.querySelector("input")!.dispatchEvent(new dom.KeyboardEvent("keydown", { bubbles: true, key: "a" }));
            node.dispatchEvent(new dom.KeyboardEvent("keydown", { bubbles: true, key: "Control" }));
            node.dispatchEvent(new dom.KeyboardEvent("keydown", { bubbles: true, key: "3", ctrlKey: true }));
        });
        expect(beforeInput).toEqual([1, 1, 2]);
        expect(commits[1]).toEqual(last);
        expect(host.querySelector<HTMLElement>("[data-canvas-viewport]")!.dataset.canvasViewportInteracting).toBeUndefined();
        await act(async () => Bun.sleep(CANVAS_WHEEL_GESTURE_IDLE_MS + 20));
        act(() => {
            flushFrames();
            flushFrames();
        });
        expect(commits).toHaveLength(2);
    } finally {
        await act(() => root.unmount());
        host.remove();
        frames.clear();
    }
});

test("长帧期间滚轮停顿不提前提交，恢复滚动会重置空闲帧", async () => {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const commits: ViewportTransform[] = [];
    let latest = { x: 0, y: 0, k: 1 };
    function Harness() {
        return (
            <CanvasViewport
                containerRef={useRef<HTMLDivElement>(null)}
                viewport={latest}
                onViewportPreviewChange={(next) => {
                    latest = next;
                }}
                onViewportChange={(next) => commits.push(next)}
            >
                <div />
            </CanvasViewport>
        );
    }
    try {
        await act(() => root.render(<Harness />));
        const viewport = host.querySelector<HTMLElement>("[data-canvas-viewport]")!;
        for (const delta of [-120, -120]) {
            act(() => viewport.dispatchEvent(wheelAt({ x: 200, y: 150 }, delta)));
            await act(async () => Bun.sleep(CANVAS_WHEEL_GESTURE_IDLE_MS + 20));
            expect(commits).toHaveLength(0);
            act(() => flushFrames());
            expect(commits).toHaveLength(0);
            expect(viewport.dataset.canvasViewportInteracting).toBe("true");
        }
        act(() => flushFrames());
        expect(commits).toEqual([latest]);
        expect(viewport.dataset.canvasViewportInteracting).toBeUndefined();
    } finally {
        await act(() => root.unmount());
        host.remove();
        frames.clear();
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

test("自动整理和还原只取景当次选区，折叠子图跟随移动，继续操作时中断镜头并保留协作修改", async () => {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const image = (id: string, x: number, metadata?: CanvasNodeData["metadata"]): CanvasNodeData => ({ id, type: CanvasNodeType.Image, title: id, width: 200, height: 100, position: { x, y: 0 }, metadata });
    const original = [image("first", 100), image("root", 2600, { isBatchRoot: true, batchChildIds: ["child"] }), image("child", 3000, { batchRootId: "root" }), image("outside", 15000)];
    const nodesRef = { current: original };
    const viewportRef = { current: { x: 0, y: 0, k: 1 } };
    const selectedNodeIdsRef = { current: new Set(["first", "root"]) };
    const size = { width: 1200, height: 800 };
    let blocked = true;
    let snapshots = 0;
    let ops!: ReturnType<typeof useCanvasNodeOperations>;
    function Harness() {
        const containerRef = useRef<HTMLDivElement>(null);
        const [, setViewport] = useState(viewportRef.current);
        const common = { nodesRef, selectedNodeIdsRef, setSelectedNodeIds: noop, setSelectedConnectionId: noop, setContextMenu: noop, setDialogNodeId: noop };
        const view = useCanvasViewportController({ ...common, agentFocus: null, viewportRef, size, containerRef, setViewport });
        ops = useCanvasNodeOperations({
            ...common,
            projectId: "test",
            canAutoArrange: () => !blocked,
            focusArrangedNodes: view.focusArrangedNodes,
            commitHistoryNow: () => snapshots++,
            defaultDrawingEngine: "excalidraw",
            connectionsRef: { current: [{ id: "incoming", fromNodeId: "first", toNodeId: "root" }] },
            getCanvasCenter: view.getCanvasCenter,
            getPasteAnchor: view.getPasteAnchor,
            pulsePastedNodes: noop,
            setNodes: noop,
            setConnections: noop,
            onNodesDeleted: noop,
        });
        return <div ref={containerRef} data-canvas-viewport />;
    }
    const expectCentered = () => {
        const { x, y, k } = viewportRef.current;
        const [first, batch] = nodesRef.current;
        expect(x + ((first!.position.x + batch!.position.x + batch!.width) / 2) * k).toBeCloseTo(size.width / 2);
        expect(y + 50 * k).toBeCloseTo(size.height / 2);
        expect(x + first!.position.x * k).toBeGreaterThan(0);
    };
    try {
        await act(() => root.render(<Harness />));
        act(() => ops.autoArrangeCanvasNodes());
        expect(nodesRef.current).toBe(original);
        blocked = false;
        act(() => ops.autoArrangeCanvasNodes());
        expect(nodesRef.current[1]!.position.x).toBeLessThan(2600);
        expect(nodesRef.current[2]!.position.x - nodesRef.current[1]!.position.x).toBe(400);
        expect(nodesRef.current[3]).toBe(original[3]);
        act(() => flushFrames(performance.now() + 400));
        expectCentered();
        selectedNodeIdsRef.current = new Set(["outside"]);
        blocked = true;
        act(() => ops.onFinishAutoArrange!(true));
        expect(snapshots).toBe(1);
        blocked = false;
        act(() => ops.onFinishAutoArrange!(true));
        act(() => flushFrames(performance.now() + 400));
        expect(nodesRef.current).toEqual(original);
        expect(snapshots).toBe(2);
        expectCentered();

        selectedNodeIdsRef.current.clear();
        act(() => ops.autoArrangeCanvasNodes());
        act(() => flushFrames(performance.now() + 80));
        const interrupted = viewportRef.current;
        act(() => {
            host.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
            flushFrames(performance.now() + 400);
        });
        expect(viewportRef.current).toEqual(interrupted);
        const remote = image("outside", -500);
        const locked = { ...nodesRef.current[2]!, metadata: { batchRootId: "root", locked: true } };
        const movedRoot = nodesRef.current[1]!;
        nodesRef.current = [nodesRef.current[0]!, movedRoot, locked, remote];
        act(() => ops.onFinishAutoArrange!(true));
        expect(nodesRef.current.slice(1)).toEqual([movedRoot, locked, remote]);
        expect(snapshots).toBe(3);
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

test("小地图点击保持倍率并平滑居中，拖动取消还原视口，进入编辑会中断当前导航", async () => {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const initial = { x: 10, y: 20, k: 1.5 };
    const size = { width: 800, height: 600 };
    const viewportRef = { current: initial };
    let committed = initial;
    function Harness({ locked }: { locked: boolean }) {
        const containerRef = useRef<HTMLDivElement>(null);
        const [viewport, setViewport] = useState(initial);
        committed = viewport;
        const view = useCanvasViewportController({
            agentFocus: null,
            containerRef,
            nodesRef: useRef([]),
            viewportRef,
            size,
            selectedNodeIdsRef: useRef(new Set<string>()),
            setViewport,
            setSelectedNodeIds: noop,
            setSelectedConnectionId: noop,
            setContextMenu: noop,
            setDialogNodeId: noop,
        });
        return (
            <>
                <CanvasViewport containerRef={containerRef} viewport={viewport} onViewportPreviewChange={view.handleViewportPreviewChange} onViewportChange={view.handleViewportChange}>
                    <div />
                </CanvasViewport>
                <Minimap
                    nodes={[]}
                    viewport={viewport}
                    viewportSize={size}
                    canvasContainerRef={containerRef}
                    onViewportPreviewChange={view.edgePanViewport.preview}
                    onViewportChange={view.handleViewportChange}
                    onNavigate={view.navigateFromMinimap}
                    onCancelPreview={view.cancelMinimapPreview}
                    locked={locked}
                />
            </>
        );
    }
    try {
        await act(() => root.render(<Harness locked={false} />));
        const target = host.querySelector("canvas")!.parentElement!;
        const canvas = host.querySelector<HTMLElement>("[data-canvas-viewport]")!;
        let captured: number | null = null;
        target.setPointerCapture = (id) => {
            captured = id;
        };
        target.hasPointerCapture = (id) => captured === id;
        target.releasePointerCapture = () => {
            captured = null;
        };
        const pointer = (type: string, x: number, id = 1) => {
            target.dispatchEvent(new PointerEvent(type, { bubbles: true, button: 0, pointerId: id, clientX: x, clientY: 80 }));
        };
        act(() => {
            pointer("pointerdown", 120);
            pointer("pointermove", 122);
            pointer("pointermove", 190, 2);
            flushFrames();
            expect(viewportRef.current).toEqual(initial);
            pointer("pointerup", 120);
            flushFrames(performance.now() + 100);
        });
        expect(viewportRef.current.x).toBeGreaterThan(initial.x);
        expect(viewportRef.current.x).toBeLessThan(400);
        expect(committed).toEqual(initial);
        act(() => flushFrames(performance.now() + 350));
        const centered = { x: 400, y: 300, k: 1.5 };
        expect(committed).toEqual(centered);
        for (const cancel of ["pointercancel", "lostpointercapture"]) {
            act(() => {
                pointer("pointerdown", 120);
                pointer("pointermove", 160);
                flushFrames();
            });
            expect(viewportRef.current.x).not.toBe(centered.x);
            act(() => pointer(cancel, 160));
            expect(viewportRef.current).toEqual(centered);
            expect(committed).toEqual(centered);
            expect(canvas.dataset.canvasViewportInteracting).toBeUndefined();
        }
        act(() => {
            pointer("pointerdown", 80);
            pointer("pointerup", 80);
            flushFrames(performance.now() + 100);
        });
        const interrupted = viewportRef.current;
        await act(() => root.render(<Harness locked />));
        act(() => {
            pointer("pointerdown", 150);
            pointer("pointermove", 180);
            pointer("pointerup", 180);
            flushFrames(performance.now() + 500);
        });
        expect(committed).toEqual(interrupted);
        expect(viewportRef.current).toEqual(interrupted);
        expect(captured).toBeNull();
        expect(canvas.dataset.canvasViewportInteracting).toBeUndefined();
        await act(() => root.render(<Harness locked={false} />));
        act(() => {
            canvas.dispatchEvent(wheelAt({ x: 0, y: 0 }, 120));
            flushFrames(performance.now() + 40);
        });
        const zoom = viewportRef.current.k;
        expect(zoom).toBeLessThan(initial.k);
        act(() => {
            pointer("pointerdown", 120);
            pointer("pointerup", 120);
            flushFrames(performance.now() + 80);
        });
        // 滚轮手势的延迟提交不能打断小地图动画。
        await act(async () => Bun.sleep(CANVAS_WHEEL_GESTURE_IDLE_MS + 20));
        act(() => {
            flushFrames(performance.now() + 10);
            flushFrames(performance.now() + 20);
        });
        act(() => flushFrames(performance.now() + 350));
        expect(committed).toEqual({ x: 400, y: 300, k: zoom });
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

test("批量出图按实测图幅、工具栏和工作区取景，屏外图片使用节点尺寸", async () => {
    const host = document.createElement("main");
    document.body.append(host);
    const root = createRoot(host);
    const picture: CanvasNodeData = { ...moving, id: "photo", type: CanvasNodeType.Image, width: 300, height: 600, position: { x: 1800, y: 700 } };
    const other: CanvasNodeData = { ...picture, id: "wide", width: 3200, height: 440 };
    const viewportRef = { current: { x: 0, y: 0, k: 1 } };
    const selectedNodeIdsRef = { current: new Set<string>() };
    let view!: ReturnType<typeof useCanvasViewportController>;
    function Harness() {
        const containerRef = useRef<HTMLDivElement>(null);
        view = useCanvasViewportController({
            agentFocus: null,
            containerRef,
            viewportRef,
            size: { width: 1000, height: 700 },
            nodesRef: useRef([picture, other]),
            selectedNodeIdsRef,
            setViewport: noop,
            setSelectedNodeIds: noop,
            setSelectedConnectionId: noop,
            setContextMenu: noop,
            setDialogNodeId: noop,
        });
        return (
            <>
                <div className="canvas-topbar" />
                <div data-canvas-focus-bar />
                <div className="canvas-workspace-shell" />
                <div className="canvas-main-toolbar is-rail">
                    <div className="canvas-floating-dock" />
                </div>
                <div className="canvas-workspace-zoom-controls" />
                <div className="canvas-node-toolbar-dock" />
                <div ref={containerRef} data-canvas-viewport>
                    <div data-node-id="photo">
                        <div className="canvas-node-shell" />
                    </div>
                </div>
            </>
        );
    }
    try {
        await act(() => root.render(<Harness />));
        const rect = (selector: string, x: number, y: number, w: number, h: number) => {
            host.querySelector(selector)!.getBoundingClientRect = () => new dom.DOMRect(x, y, w, h) as unknown as DOMRect;
        };
        rect("[data-canvas-viewport]", 0, 0, 1000, 700);
        rect(".canvas-topbar", 0, 0, 1000, 64);
        rect(".canvas-workspace-shell", 0, 70, 230, 350);
        rect(".canvas-floating-dock", 100, 600, 600, 52);
        rect(".canvas-workspace-zoom-controls", 16, 650, 280, 36);
        rect(".canvas-node-shell", 0, 0, 350, 1300);
        Object.defineProperty(host.querySelector(".canvas-node-toolbar-dock")!, "offsetHeight", { value: 66 });
        act(() => {
            view.focusCanvasImageNode("photo");
            flushFrames(performance.now() + 300);
        });
        const { x, y, k } = viewportRef.current;
        expect(selectedNodeIdsRef.current.has("photo")).toBe(true);
        expect(y + picture.position.y * k).toBeGreaterThanOrEqual(64 + 66 + 30);
        expect(y + (picture.position.y + 1300) * k).toBeCloseTo(600 - 12);
        expect(x + picture.position.x * k).toBeGreaterThan(230);
        act(() => {
            view.focusCanvasImageNode("wide");
            flushFrames(performance.now() + 300);
        });
        const wide = viewportRef.current;
        expect(wide.x + other.position.x * wide.k).toBeGreaterThan(230);
        expect(wide.x + (other.position.x + other.width) * wide.k).toBeLessThan(1000);
        expect(wide.k).toBeGreaterThan(0.15);
        // 同一主工具栏在宽屏竖排，取景下沿应由底部缩放控件决定。
        rect(".canvas-workspace-shell", 0, 0, 0, 0);
        rect(".canvas-floating-dock", 16, 152, 54, 396);
        rect(".canvas-node-shell", 0, 0, 350 * wide.k, 1300 * wide.k);
        act(() => {
            view.focusCanvasImageNode("photo");
            flushFrames(performance.now() + 300);
        });
        const portrait = viewportRef.current;
        expect(portrait.y + (picture.position.y + 1300) * portrait.k).toBeCloseTo(650 - 12);
        expect(portrait.x + (picture.position.x + 350 / 2) * portrait.k).toBeCloseTo((16 + 54 + 1000) / 2);
        rect(".canvas-topbar", 0, 0, 0, 0);
        rect("[data-canvas-focus-bar]", 380, 8, 240, 40);
        rect(".canvas-node-shell", 0, 0, 350 * portrait.k, 1300 * portrait.k);
        act(() => {
            view.focusCanvasImageNode("photo");
            flushFrames(performance.now() + 300);
        });
        const focus = viewportRef.current;
        expect(focus.y + picture.position.y * focus.k).toBeCloseTo(8 + 40 + 12 + 66 + 30);
    } finally {
        await act(() => root.unmount());
        host.remove();
        frames.clear();
    }
});

test("手动定位和视口手势期间 Agent 只提示，静默后恢复跟随；接续缩放不会被旧倍率计时器提前提交", async () => {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const remote = { ...moving, id: "remote", position: { x: 6400, y: 3200 } };
    const viewportRef = { current: { x: 0, y: 0, k: 1 } };
    const selectedNodeIdsRef = { current: new Set<string>() };
    let view!: ReturnType<typeof useCanvasViewportController>;
    const commits: ViewportTransform[] = [];
    let time = 5000;
    const clock = spyOn(performance, "now").mockImplementation(() => time);
    function Harness({ notify = false }: { notify?: boolean }) {
        const containerRef = useRef<HTMLDivElement>(null);
        view = useCanvasViewportController({
            agentFocus: notify ? { nodes: [remote], created: true } : null,
            containerRef,
            viewportRef,
            size: { width: 1000, height: 700 },
            nodesRef: useRef([moving, remote]),
            selectedNodeIdsRef,
            setViewport: (next) => {
                commits.push(typeof next === "function" ? next(viewportRef.current) : next);
            },
            setSelectedNodeIds: noop,
            setSelectedConnectionId: noop,
            setContextMenu: noop,
            setDialogNodeId: noop,
        });
        return (
            <div ref={containerRef}>
                <div data-node-id="remote" />
            </div>
        );
    }
    const notify = async () => {
        await act(() => root.render(<Harness notify />));
        await act(async () => {
            await Bun.sleep(200);
            flushFrames(time + 3000);
        });
    };
    try {
        await act(() => root.render(<Harness />));
        const el = host.firstElementChild as HTMLDivElement;
        act(() => {
            view.focusCanvasNode(moving.id);
            flushFrames(time + 400);
        });
        const selected = viewportRef.current;
        await notify();
        expect(viewportRef.current).toEqual(selected);
        expect(el.querySelector("[data-agent-focus-pulse]")).not.toBeNull();
        time += 3000;
        act(() => view.setZoomScale(1.3));
        const count = commits.length;
        act(() => view.handleViewportPreviewChange({ x: 26, y: 36, k: 1.25 }));
        time += 3000;
        await notify();
        expect(commits.length).toBe(count);
        expect(el.dataset.canvasViewportInteracting).toBe("true");
        act(() => view.handleViewportChange(viewportRef.current));
        time += 3000;
        await notify();
        expect(viewportRef.current.x).toBeLessThan(-2000);
    } finally {
        clock.mockRestore();
        await act(() => root.unmount());
        host.remove();
        frames.clear();
    }
});

function worldFixture(nodes: CanvasNodeData[]) {
    const host = document.createElement("div");
    host.dataset.canvasViewport = "";
    document.body.append(host);
    const root = createRoot(host);
    const containerRef = { current: host };
    const interactionChannel = createCanvasInteractionChannel();
    const selection = new Set<string>();
    const box: SelectionBox = { startWorldX: 0, startWorldY: 0, currentWorldX: 900, currentWorldY: 500, strategy: "replace", initialSelectedNodeIds: [] };
    type Options = Partial<ComponentProps<typeof CanvasProjectWorldLayers>> & { previewNodeId?: string | null };
    function World({ previewNodeId = null, ...options }: Options) {
        const scale = options.viewportScale ?? 1;
        const model = useCanvasRenderModel({
            nodes,
            connections: [],
            viewport: { x: 0, y: 0, k: scale },
            viewportSize: { width: 1000, height: 600 },
            selectedNodeIds: options.selectedNodeIds ?? selection,
            dragPreview: null,
            collapsingBatchIds: selection,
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
            previewNodeId,
            contextMenu: null,
            previsNodeId: null,
            scriptEditorNodeId: null,
            dialogNodeId: null,
        });
        return (
            <CanvasProjectWorldLayers
                {...model}
                projectId="test"
                containerRef={containerRef}
                viewportScale={scale}
                interactionChannel={interactionChannel}
                selectedConnectionId={null}
                relatedConnectionIds={model.relatedHighlight.connectionIds}
                connectionTargetNodeId={null}
                connectingNodeId={null}
                isConnecting={false}
                connectionApproach={null}
                gestureNodes={[]}
                nodeStackOrder={[]}
                linkedFolderPreviewNodesById={new Map()}
                dragPreview={null}
                selectedNodeIds={selection}
                frameDropTargetId={null}
                relatedNodeIds={model.relatedHighlight.nodeIds}
                selectionBox={null}
                collapsingBatchIds={selection}
                openingBatchIds={selection}
                showImageInfo={false}
                batchSourceNodeIds={[]}
                batchConnectionPreview={null}
                isNodeDragging={false}
                selectionBoundsElementRef={{ current: null }}
                renderCanvasNodeContent={() => null}
                onConnectionSelect={noop}
                onConnectionContextMenu={noop}
                onNodeMouseDown={noop}
                onNodeHoverStart={noop}
                onNodeHoverEnd={noop}
                onConnectStart={noop}
                onNodeResize={noop}
                onToggleFrame={noop}
                onFolderStyleChange={noop}
                onFolderThemeChange={noop}
                onNodeTitleChange={noop}
                onNodeContextMenu={noop}
                onNodeContentChange={noop}
                onToggleBatch={noop}
                onSetBatchPrimary={noop}
                onRetry={noop}
                onReloadResource={noop}
                onOpenTaskDetails={noop}
                onViewImage={noop}
                onReplaceMedia={noop}
                onOpenTextEditor={noop}
                onOpenPrevis={noop}
                onOpenDrawing={noop}
                onStartBatchConnection={noop}
                {...options}
            />
        );
    }
    return {
        host,
        interactionChannel,
        box,
        render: (options: Options) => act(async () => root.render(<World {...options} />)),
        dispose: async () => {
            await act(async () => root.unmount());
            host.remove();
            frames.clear();
        },
    };
}

test("手势聚焦跟随拖动落点、单条和批量连线及框选预览，松手和挑选参考时清除", async () => {
    const world = worldFixture([moving, frameNode, { ...moving, id: "target" }, { ...moving, id: "other" }]);
    const kept = () => [...world.host.querySelectorAll<HTMLElement>("[data-canvas-gesture-keep]")].map((el) => el.dataset.nodeId).sort();
    const active = () => world.host.hasAttribute("data-canvas-gesture-focus");
    try {
        await world.render({ selectedNodeIds: new Set(["other"]) });
        expect(active()).toBe(false);
        const drag = { isNodeDragging: true, dragPreview: { x: 0, y: 0, nodeIds: new Set(["moving"]) } };
        await world.render({ ...drag, frameDropTargetId: "frame" });
        expect(active()).toBe(true);
        expect(kept()).toEqual(["frame", "moving"]);
        await world.render(drag);
        expect(kept()).toEqual(["moving"]);
        await world.render({ isConnecting: true, connectingNodeId: "moving", connectionTargetNodeId: "target", relatedNodeIds: new Set(["other"]) });
        expect(kept()).toEqual(["moving", "target"]);
        await world.render({ isConnecting: true, batchConnectionPreview: { sourceNodeIds: ["moving", "other"], targetNodeId: "target", mouseWorld: { x: 100, y: 100 }, status: "valid" } });
        expect(kept()).toEqual(["moving", "other", "target"]);
        await world.render({ selectionBox: world.box, selectedNodeIds: new Set(["other"]) });
        expect(kept()).toEqual(["other"]);
        applyCanvasNodeSelectionPreview(world.host, { includeNodeIds: new Set(["moving"]), removeNodeIds: new Set(["other"]) });
        expect(world.host.querySelector('[data-canvas-selection-preview="include"]')?.getAttribute("data-node-id")).toBe("moving");
        expect(world.host.querySelector('[data-canvas-selection-preview="remove"]')?.getAttribute("data-node-id")).toBe("other");
        applyCanvasNodeSelectionPreview(world.host, null);
        await world.render({});
        expect(active()).toBe(false);
        expect(kept()).toEqual([]);
        await world.render({ ...drag, referencePickStates: new Map([["target", "target"]]) });
        expect(active()).toBe(false);
    } finally {
        await world.dispose();
    }
});

test("平移补入的重叠节点按文档顺序绘制，保留点击置顶和相同 DOM 元素", async () => {
    const nodes = ["base", "middle", "top"].map((id) => ({ ...moving, id }));
    const world = worldFixture(nodes);
    const order = () => [...world.host.querySelectorAll<HTMLElement>("[data-node-id]")].map((element) => element.dataset.nodeId);
    try {
        await world.render({});
        const first = world.host.querySelector('[data-node-id="base"]');
        expect(order()).toEqual(["base", "middle", "top"]);
        await world.render({ candidateNodes: [nodes[2], nodes[1]], gestureNodes: [nodes[0]] });
        expect(order()).toEqual(["base", "middle", "top"]);
        expect(world.host.querySelector('[data-node-id="base"]') === first).toBe(true);
        await world.render({ candidateNodes: [nodes[1], nodes[0]], gestureNodes: [nodes[2]], nodeStackOrder: ["base"] });
        expect(order()).toEqual(["middle", "top", "base"]);
    } finally {
        await world.dispose();
    }
});

test("媒体缩放回到完整控件时按中心距离分帧，操作中的节点和任务即时恢复，拖动和框选暂停", async () => {
    const nodes = Array.from({ length: 16 }, (_, i) => ({
        ...moving,
        type: CanvasNodeType.Image,
        width: 128,
        id: String(i),
        position: { x: 50 + i * 50, y: 250 },
        metadata: { content: "data:image/svg+xml,%3Csvg/%3E", ...(i === 1 ? { status: "loading" as const } : {}) },
    }));
    const world = worldFixture(nodes);
    const full = () => [...world.host.querySelectorAll<HTMLElement>('[data-node-lod="full"]')].map((element) => element.dataset.nodeId);
    try {
        await world.render({ viewportScale: 0.2 });
        expect(full()).toHaveLength(0);
        const focused = { previewNodeId: "0", selectedNodeIds: new Set(["2"]) };
        act(() => setCanvasGestureActive(world.host, "canvasViewportInteracting", true));
        await world.render(focused);
        expect(full()).toEqual(["0", "1", "2"]);
        act(() => flushFrames());
        expect(full()).toHaveLength(3);
        act(() => setCanvasGestureActive(world.host, "canvasViewportInteracting", false));
        act(() => flushFrames());
        const count = 3 + canvasRenderPolicy(world.host).batch;
        expect(full()).toHaveLength(count);
        expect(full()).toContain("8");
        act(() => setCanvasGestureActive(world.host, "canvasNodeDragging", true));
        act(() => flushFrames());
        expect(full()).toHaveLength(count);
        await world.render({ ...focused, selectionBox: world.box });
        act(() => setCanvasGestureActive(world.host, "canvasNodeDragging", false));
        act(() => flushFrames());
        expect(full()).toHaveLength(count);
        await world.render(focused);
        for (let i = 0; i < nodes.length; i++) act(() => flushFrames());
        expect(full()).toHaveLength(nodes.length);
        await world.render({ viewportScale: 0.99 });
        expect(full()).toEqual(["1"]);
        await world.render({ viewportScale: 0.2 });
        expect(full()).toHaveLength(0);
    } finally {
        await world.dispose();
    }
});

test("批量表格内终段与外线同步框选，滚动后保持高亮，多选确认和清空均更新", async () => {
    const from = { ...moving, type: CanvasNodeType.Image };
    const table: CanvasNodeData = {
        ...moving,
        id: "table",
        type: CanvasNodeType.BatchTable,
        width: 1280,
        height: 560,
        position: { x: 500, y: 100 },
        metadata: { batchTable: { operation: "creative", concurrency: 1, referenceColumns: [{ id: "column", label: "图片" }], rows: [{ id: "row", enabled: true, prompt: "", inputNodeIds: [from.id] }] } },
    };
    const connection = { id: "cell", fromNodeId: from.id, toNodeId: table.id, toHandleId: batchCellHandle("row", "column") };
    const displayConnections = [{ connection, from, to: table }];
    const world = worldFixture([from, table]);
    const tail = () => world.host.querySelector<SVGGElement>('[data-batch-cell-connections="table"] > g')!;
    const outer = () => world.host.querySelector<SVGPathElement>('[data-connection-id="cell"]')!;
    const active = () => tail().querySelector("circle")?.getAttribute("fill-opacity");
    const preview = (ids: string[]) => act(() => applyCanvasEdgeSelectionPreview(world.host, new Set(ids)));
    try {
        await world.render({ displayConnections, selectionBox: world.box });
        expect(active()).toBe("0.65");
        preview(["cell"]);
        expect(active()).toBe("1");
        expect(outer().style.stroke).toBe("var(--workspace-accent)");
        expect(tail().querySelector("path")?.getAttribute("stroke-width")).toBe("2");
        expect(tail().querySelector("[data-connection-beam]")).toBeNull();
        const before = tail().querySelector("path")!.getAttribute("d");
        act(() => world.interactionChannel.setBatchScroll(table.id, { top: 20, left: 15 }));
        expect(tail().querySelector("path")!.getAttribute("d")).not.toBe(before);
        expect(active()).toBe("1");
        preview([]);
        expect(active()).toBe("0.65");
        expect(outer().style.stroke).toBe("");
        await world.render({ displayConnections: [], selectionBox: world.box });
        preview(["cell"]);
        await world.render({ displayConnections, selectionBox: world.box });
        expect(active()).toBe("1");
        act(() => applyCanvasEdgeSelectionPreview(world.host, null));
        await world.render({ displayConnections, selectedConnectionIds: new Set(["cell", "other"]) });
        expect(active()).toBe("1");
        expect(tail().querySelector("[data-connection-beam]")).not.toBeNull();
        await world.render({ displayConnections, selectedConnectionIds: new Set(["cell", ...Array.from({ length: 25 }, (_, i) => String(i))]) });
        expect(active()).toBe("1");
        expect(tail().querySelector("[data-connection-beam]")).toBeNull();
        await world.render({ displayConnections });
        expect(active()).toBe("0.65");
    } finally {
        await world.dispose();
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
