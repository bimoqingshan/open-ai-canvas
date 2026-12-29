import { memo, useLayoutEffect, useRef, type RefObject } from "react";
import { Group, Leafer, Path, Rect, RenderEvent } from "leafer-ui";

import { canvasConnectionPath } from "@/components/canvas/canvas-connections";
import { CanvasConnectionDrafts } from "./canvas-connection-drafts";
import { useCanvasNodeResizeMotion } from "./canvas-node-resize-motion";
import type { CanvasNodeResizeMotion } from "@/lib/canvas/canvas-node-resize-motion";
import type { CanvasBatchConnectionPreview } from "@/lib/canvas/canvas-batch-connection";
import { agentConnectionEntranceDelay, prefersReducedMotion } from "@/lib/canvas/agent-canvas-entrance";
import { batchCellAnchor, type BatchScroll } from "@/lib/canvas/canvas-batch-references";
import type { CanvasInteractionChannel } from "@/lib/canvas/canvas-interaction-channel";
import { subscribeCanvasGraphicsViewportPreview, subscribeCanvasNodeDragPreview, subscribeCanvasSelectionPreview, type CanvasNodeDragPreview } from "@/lib/canvas/canvas-live-viewport";
import { calculateCanvasPreviewTransform, sameCanvasViewport, shouldRebaseCanvasRaster } from "@/lib/canvas/canvas-leafer-viewport";
import { canvasGraphicsPixelRatio } from "@/lib/canvas/canvas-device-profile";
import { canvasRasterPixelRatio, canvasRenderPolicy } from "@/lib/canvas/canvas-render-motion";
import { startCanvasRenderSession } from "@/lib/canvas/canvas-render-session";
import { offsetSelectedNodeBounds } from "@/lib/canvas/canvas-selection";
import { CANVAS_CONNECTION_STROKE_WIDTH, type CanvasTheme } from "@/lib/canvas-theme";
import type { CanvasDisplayConnection, CanvasNodeData, ConnectionHandle, Position, SelectionBox, ViewportTransform } from "@/types/canvas";

type NodeBounds = { left: number; top: number; width: number; height: number; count: number } | null;

type CanvasLeaferGraphicsLayerProps = {
    containerRef: RefObject<HTMLDivElement | null>;
    viewport: ViewportTransform;
    theme: CanvasTheme;
    displayConnections: CanvasDisplayConnection[];
    scriptScrollTopById?: Record<string, number>;
    batchScrollById?: Record<string, BatchScroll>;
    interactionChannel?: CanvasInteractionChannel;
    connectingParams: ConnectionHandle | null;
    batchConnectionPreview: CanvasBatchConnectionPreview | null;
    mouseWorld?: Position;
    getMouseWorld?: () => Position;
    subscribeMouseWorld?: (listener: () => void) => () => void;
    nodeById: Map<string, CanvasNodeData>;
    selectionBox: SelectionBox | null;
    selectedNodeBounds: NodeBounds;
};

const EMPTY_SCRIPT_SCROLL: Record<string, number> = {};

function resolveScriptScroll(props: CanvasLeaferGraphicsLayerProps) {
    return props.interactionChannel ? props.interactionChannel.getScriptScrollTopById() : props.scriptScrollTopById || EMPTY_SCRIPT_SCROLL;
}

function resolveBatchScroll(props: CanvasLeaferGraphicsLayerProps) {
    return props.interactionChannel ? props.interactionChannel.getBatchScrollById() : props.batchScrollById;
}

type LeaferScene = {
    leafer: Leafer;
    world: Group;
    host: HTMLDivElement;
};

type UnderlayScene = LeaferScene & {
    resizeMotion: CanvasNodeResizeMotion | null;
    connections: Group;
    connectionEntries: Map<string, ConnectionSceneEntry>;
    connectionIdsByNodeId: Map<string, Set<string>>;
    dragPreview: CanvasNodeDragPreview | null;
    dragPreviewConnectionIds: Set<string>;
    fadeRafIds: Set<number>;
};

type ConnectionSceneEntry = {
    resizeMotion: CanvasNodeResizeMotion | null;
    path: Path;
    connection: CanvasDisplayConnection["connection"];
    from: CanvasNodeData;
    to: CanvasNodeData;
    signature: string;
};

type OverlayScene = LeaferScene & {
    selection: Rect;
    selectionBounds: Rect;
    guides: Path;
    dragPreview: CanvasNodeDragPreview | null;
};

export const CanvasLeaferGraphicsLayer = memo(function CanvasLeaferGraphicsLayer(props: CanvasLeaferGraphicsLayerProps) {
    const resizeMotion = useCanvasNodeResizeMotion();
    const underlayHostRef = useRef<HTMLDivElement>(null);
    const overlayHostRef = useRef<HTMLDivElement>(null);
    const underlayRef = useRef<UnderlayScene | null>(null);
    const overlayRef = useRef<OverlayScene | null>(null);
    const viewportRef = useRef(props.viewport);
    const rasterViewportRef = useRef(props.viewport);
    const containerSizeRef = useRef({ width: 1, height: 1 });
    const propsRef = useRef(props);
    propsRef.current = props;

    useLayoutEffect(() => {
        const underlayHost = underlayHostRef.current;
        const overlayHost = overlayHostRef.current;
        // 子组件 layout effect 可能早于父层 ref 对外可见，host 的直接父元素才是此刻最可靠的画布容器。
        const container = (props.containerRef.current || underlayHost?.parentElement) as HTMLDivElement | null;
        if (!underlayHost || !overlayHost || !container) return;

        const underlay = createUnderlayScene(underlayHost, resizeMotion);
        const overlay = createOverlayScene(overlayHost);
        containerSizeRef.current = { width: Math.max(1, container.clientWidth), height: Math.max(1, container.clientHeight) };
        underlayRef.current = underlay;
        overlayRef.current = overlay;

        let lastWidth = 0;
        let lastHeight = 0;
        let lastPixelRatio = 0;
        const resize = () => {
            const rect = container.getBoundingClientRect();
            const width = Math.max(1, rect.width);
            const height = Math.max(1, rect.height);
            const pixelRatio = canvasRasterPixelRatio(width, height, canvasGraphicsPixelRatio(), canvasRenderPolicy(container).textureMiB);
            if (width === lastWidth && height === lastHeight && pixelRatio === lastPixelRatio) return;
            // Leafer 先更新宽高再应用 pixelRatio。扩到大屏前先降采样，避免临时按旧倍率分配整张位图。
            if (pixelRatio < lastPixelRatio) {
                underlay.leafer.pixelRatio = pixelRatio;
                overlay.leafer.pixelRatio = pixelRatio;
            }
            lastWidth = width;
            lastHeight = height;
            lastPixelRatio = pixelRatio;
            containerSizeRef.current = { width, height };
            const size = { width, height, pixelRatio };
            underlay.leafer.resize(size);
            overlay.leafer.resize(size);
            syncViewport(rasterViewportRef.current, size.width, size.height, underlay, overlay, propsRef.current);
            if (isViewportPreview(container, viewportRef.current, rasterViewportRef.current)) {
                applyScenePreview(viewportRef.current, rasterViewportRef.current, underlay, overlay);
            }
        };
        const session = startCanvasRenderSession(container, resize);
        for (const { leafer } of [underlay, overlay]) {
            let started = 0;
            leafer.on(RenderEvent.START, () => {
                started = performance.now();
            });
            leafer.on(RenderEvent.END, () => session.recordUpdate(performance.now() - started));
        }
        const resizeObserver = new ResizeObserver(resize);
        resizeObserver.observe(container);
        window.addEventListener("resize", resize);
        const unsubscribe = subscribeCanvasGraphicsViewportPreview(container, (next) => {
            session.recordUpdate();
            viewportRef.current = next;
            if (isViewportPreview(container, next, rasterViewportRef.current)) {
                if (shouldRebaseCanvasRaster(next, rasterViewportRef.current)) {
                    syncViewport(next, containerSizeRef.current.width, containerSizeRef.current.height, underlay, overlay, propsRef.current);
                    rasterViewportRef.current = next;
                    forceSceneRender(underlay, overlay);
                    resetScenePreview(underlay, overlay);
                    return;
                }
                applyScenePreview(next, rasterViewportRef.current, underlay, overlay);
                return;
            }
            resetScenePreview(underlay, overlay);
            if (sameCanvasViewport(next, rasterViewportRef.current)) return;
            syncViewport(next, containerSizeRef.current.width, containerSizeRef.current.height, underlay, overlay, propsRef.current);
            rasterViewportRef.current = next;
        });
        const unsubscribeSelection = subscribeCanvasSelectionPreview(container, (selection) => {
            syncSelection(overlay.selection, selection, propsRef.current.theme);
        });
        const unsubscribeNodeDrag = subscribeCanvasNodeDragPreview(container, (preview) => {
            session.recordUpdate();
            applyConnectionDragPreview(underlay, propsRef.current, preview);
            const previous = overlay.dragPreview?.guides;
            overlay.dragPreview = preview;
            if (previous?.vertical !== preview?.guides?.vertical || previous?.horizontal !== preview?.guides?.horizontal) {
                syncGuidePath(overlay, rasterViewportRef.current, containerSizeRef.current.width, containerSizeRef.current.height);
            }
            syncLiveSelectionBounds(overlay, propsRef.current, viewportRef.current.k);
        });
        const unsubscribeResize = resizeMotion?.subscribe((nodeId) => {
            // 只刷新这个节点的相邻连线，不重建整张图的连接索引。
            for (const connectionId of underlay.connectionIdsByNodeId.get(nodeId) || []) {
                const entry = underlay.connectionEntries.get(connectionId);
                if (entry) syncConnectionPath(entry, propsRef.current, underlay.dragPreview);
            }
        });
        const unsubscribeScroll = props.interactionChannel?.subscribeScroll((nodeId) => {
            const currentProps = propsRef.current;
            if (nodeId) {
                for (const connectionId of underlay.connectionIdsByNodeId.get(nodeId) || []) {
                    const entry = underlay.connectionEntries.get(connectionId);
                    if (!entry) continue;
                    syncConnectionPath(entry, currentProps, underlay.dragPreview);
                    entry.signature = connectionSceneSignature(entry.connection, entry.from, entry.to, currentProps);
                }
                return;
            }
            for (const entry of underlay.connectionEntries.values()) {
                syncConnectionPath(entry, currentProps, underlay.dragPreview);
                entry.signature = connectionSceneSignature(entry.connection, entry.from, entry.to, currentProps);
            }
        });
        resize();

        return () => {
            for (const rafId of underlay.fadeRafIds) cancelAnimationFrame(rafId);
            underlay.fadeRafIds.clear();
            unsubscribe();
            unsubscribeSelection();
            unsubscribeNodeDrag();
            unsubscribeResize?.();
            unsubscribeScroll?.();
            session.dispose();
            resizeObserver.disconnect();
            window.removeEventListener("resize", resize);
            underlay.leafer.destroy(true);
            overlay.leafer.destroy(true);
            underlayRef.current = null;
            overlayRef.current = null;
        };
    }, [props.containerRef, props.interactionChannel, resizeMotion]);

    useLayoutEffect(() => {
        const underlay = underlayRef.current;
        if (!underlay) return;
        rebuildConnections(underlay, props);
    }, [props.displayConnections, props.scriptScrollTopById, props.batchScrollById, props.theme]);

    useLayoutEffect(() => {
        const overlay = overlayRef.current;
        if (!overlay) return;
        syncOverlayContent(overlay, props, viewportRef.current.k);
    }, [props.selectedNodeBounds, props.selectionBox, props.theme]);

    useLayoutEffect(() => {
        const underlay = underlayRef.current;
        const overlay = overlayRef.current;
        const container = props.containerRef.current;
        if (!underlay || !overlay || !container) return;
        viewportRef.current = props.viewport;
        const hadPreview = hasScenePreview(underlay, overlay);
        if (hadPreview || !sameCanvasViewport(props.viewport, rasterViewportRef.current)) {
            syncViewport(props.viewport, containerSizeRef.current.width, containerSizeRef.current.height, underlay, overlay, props);
        }
        rasterViewportRef.current = props.viewport;
        // 新视口先同步到真实 DPR backing store，再撤销交互期的合成变换，避免出现跳帧。
        if (hadPreview) forceSceneRender(underlay, overlay);
        resetScenePreview(underlay, overlay);
    }, [props.containerRef, props.viewport]);

    useLayoutEffect(() => {
        const underlay = underlayRef.current;
        const overlay = overlayRef.current;
        const container = props.containerRef.current;
        if (!underlay || !overlay || !container) return;
        syncViewport(rasterViewportRef.current, containerSizeRef.current.width, containerSizeRef.current.height, underlay, overlay, props);
        if (isViewportPreview(container, viewportRef.current, rasterViewportRef.current)) {
            applyScenePreview(viewportRef.current, rasterViewportRef.current, underlay, overlay);
        }
    }, [props.containerRef, props.theme]);

    return (
        <>
            <div ref={underlayHostRef} data-canvas-leafer-underlay className="pointer-events-none absolute inset-0 z-0 overflow-hidden" aria-hidden />
            <div ref={overlayHostRef} data-canvas-leafer-overlay className="pointer-events-none absolute inset-0 z-[var(--z-canvas-overlay)] overflow-hidden" aria-hidden />
            <CanvasConnectionDrafts {...props} />
        </>
    );
});

function createUnderlayScene(host: HTMLDivElement, resizeMotion: CanvasNodeResizeMotion | null): UnderlayScene {
    const leafer = new Leafer({ view: host, width: 1, height: 1, pixelRatio: 1, fill: "transparent", hittable: false, smooth: true });
    const world = new Group({ hittable: false });
    const connections = new Group({ hittable: false });
    world.add(connections);
    leafer.add(world);
    return { leafer, world, host, resizeMotion, connections, connectionEntries: new Map(), connectionIdsByNodeId: new Map(), dragPreview: null, dragPreviewConnectionIds: new Set(), fadeRafIds: new Set() };
}

function createOverlayScene(host: HTMLDivElement): OverlayScene {
    const leafer = new Leafer({ view: host, width: 1, height: 1, pixelRatio: 1, fill: "transparent", hittable: false, smooth: true });
    const world = new Group({ hittable: false });
    const selection = new Rect({ visible: false, hittable: false });
    const selectionBounds = new Rect({ visible: false, hittable: false, fill: "transparent" });
    const guides = new Path({ visible: false, hittable: false });
    world.add(selection);
    world.add(selectionBounds);
    world.add(guides);
    leafer.add(world);
    return { leafer, world, host, selection, selectionBounds, guides, dragPreview: null };
}

const AGENT_CONNECTION_FADE_MS = 360;

/** Agent 刚建的连线在两端节点入场后淡入；之后的路径同步会照常写回常规透明度。 */
function fadeInAgentConnection(scene: UnderlayScene, path: Path, delay: number) {
    const target = typeof path.opacity === "number" ? path.opacity : 0.8;
    path.opacity = 0;
    const start = performance.now() + delay;
    let rafId = 0;
    const step = (time: number) => {
        scene.fadeRafIds.delete(rafId);
        if (!path.parent) return;
        const progress = Math.min(1, Math.max(0, (time - start) / AGENT_CONNECTION_FADE_MS));
        path.opacity = target * progress;
        if (progress < 1) {
            rafId = requestAnimationFrame(step);
            scene.fadeRafIds.add(rafId);
        }
    };
    rafId = requestAnimationFrame(step);
    scene.fadeRafIds.add(rafId);
}

function rebuildConnections(scene: UnderlayScene, props: CanvasLeaferGraphicsLayerProps) {
    const nextIds = new Set(props.displayConnections.map(({ connection }) => connection.id));
    for (const [connectionId, entry] of scene.connectionEntries) {
        if (nextIds.has(connectionId)) continue;
        entry.path.remove();
        scene.connectionEntries.delete(connectionId);
    }

    scene.connectionIdsByNodeId.clear();
    const previewIds = scene.dragPreview ? scene.dragPreview.nodeIds : null;
    for (const { connection, from, to } of props.displayConnections) {
        const signature = connectionSceneSignature(connection, from, to, props);
        let entry = scene.connectionEntries.get(connection.id);
        let entranceDelay: number | null = null;
        if (!entry) {
            const path = new Path({ hittable: false });
            scene.connections.add(path);
            entry = { path, connection, from, to, resizeMotion: scene.resizeMotion, signature: "" };
            scene.connectionEntries.set(connection.id, entry);
            entranceDelay = agentConnectionEntranceDelay(connection.id);
        }
        entry.connection = connection;
        entry.from = from;
        entry.to = to;
        if (entry.signature !== signature || scene.dragPreview) {
            syncConnectionPath(entry, props, scene.dragPreview, previewIds);
            entry.signature = signature;
        }
        if (entranceDelay !== null && !prefersReducedMotion()) fadeInAgentConnection(scene, entry.path, entranceDelay);
        for (const nodeId of [from.id, to.id]) {
            const connectionIds = scene.connectionIdsByNodeId.get(nodeId) || new Set<string>();
            connectionIds.add(connection.id);
            scene.connectionIdsByNodeId.set(nodeId, connectionIds);
        }
    }

    scene.dragPreviewConnectionIds = collectPreviewConnectionIds(scene, scene.dragPreview);
}

function connectionSceneSignature(connection: CanvasDisplayConnection["connection"], from: CanvasNodeData, to: CanvasNodeData, props: CanvasLeaferGraphicsLayerProps) {
    const scriptScrollTopById = resolveScriptScroll(props);
    const batchScrollById = resolveBatchScroll(props);
    const fromCell = batchCellAnchor(from, connection.fromHandleId, batchScrollById?.[from.id]);
    const toCell = batchCellAnchor(to, connection.toHandleId, batchScrollById?.[to.id]);
    return [
        connection.id,
        connection.fromNodeId,
        connection.toNodeId,
        connection.fromHandleId || "",
        connection.toHandleId || "",
        from.id,
        from.position.x,
        from.position.y,
        from.width,
        from.height,
        to.id,
        to.position.x,
        to.position.y,
        to.width,
        to.height,
        scriptScrollTopById[from.id] || 0,
        scriptScrollTopById[to.id] || 0,
        fromCell?.x,
        fromCell?.y,
        toCell?.x,
        toCell?.y,
        props.theme.connection.stroke,
    ].join("|");
}

function syncConnectionPath(entry: ConnectionSceneEntry, props: CanvasLeaferGraphicsLayerProps, preview: CanvasNodeDragPreview | null, previewIds: ReadonlySet<string> | null = preview?.nodeIds || null) {
    const scriptScrollTopById = resolveScriptScroll(props);
    const batchScrollById = resolveBatchScroll(props);
    const from = translatePreviewNode(entry.resizeMotion?.resolveNode(entry.from) || entry.from, previewIds, preview);
    const to = translatePreviewNode(entry.resizeMotion?.resolveNode(entry.to) || entry.to, previewIds, preview);
    entry.path.set({
        path: canvasConnectionPath(entry.connection, from, to, scriptScrollTopById[entry.from.id] || 0, scriptScrollTopById[entry.to.id] || 0, batchScrollById?.[entry.from.id], batchScrollById?.[entry.to.id]).pathD,
        stroke: props.theme.connection.stroke,
        strokeWidth: CANVAS_CONNECTION_STROKE_WIDTH,
        strokeScaleFixed: true,
        strokeCap: "round",
        opacity: 0.8,
        hittable: false,
    });
}

function translatePreviewNode(node: CanvasNodeData, previewIds: ReadonlySet<string> | null, preview: CanvasNodeDragPreview | null) {
    if (!preview || !previewIds?.has(node.id) || (preview.x === 0 && preview.y === 0)) return node;
    return { ...node, position: { x: node.position.x + preview.x, y: node.position.y + preview.y } };
}

function collectPreviewConnectionIds(scene: UnderlayScene, preview: CanvasNodeDragPreview | null) {
    const connectionIds = new Set<string>();
    if (!preview) return connectionIds;
    for (const nodeId of preview.nodeIds) {
        scene.connectionIdsByNodeId.get(nodeId)?.forEach((connectionId) => connectionIds.add(connectionId));
    }
    return connectionIds;
}

function applyConnectionDragPreview(scene: UnderlayScene, props: CanvasLeaferGraphicsLayerProps, preview: CanvasNodeDragPreview | null) {
    const affectedConnectionIds = new Set(scene.dragPreviewConnectionIds);
    const previewIds = preview?.nodeIds || null;
    collectPreviewConnectionIds(scene, preview).forEach((connectionId) => affectedConnectionIds.add(connectionId));
    scene.dragPreview = preview;
    scene.dragPreviewConnectionIds = collectPreviewConnectionIds(scene, preview);
    for (const connectionId of affectedConnectionIds) {
        const entry = scene.connectionEntries.get(connectionId);
        if (!entry) continue;
        syncConnectionPath(entry, props, preview, previewIds);
    }
}

function syncOverlayContent(scene: OverlayScene, props: CanvasLeaferGraphicsLayerProps, viewportScale: number) {
    const selection = props.selectionBox;
    scene.selection.visible = Boolean(selection);
    if (selection) {
        syncSelection(scene.selection, selection, props.theme);
    }

    const bounds = props.selectedNodeBounds;
    scene.selectionBounds.visible = Boolean(bounds && !selection);
    if (bounds && !selection) {
        syncSelectionBounds(scene.selectionBounds, liveSelectedNodeBounds(bounds, scene.dragPreview), viewportScale);
        scene.selectionBounds.stroke = props.theme.node.label;
    }
}

function syncSelection(rect: Rect, selection: SelectionBox, theme: CanvasTheme) {
    rect.set({
        x: Math.min(selection.startWorldX, selection.currentWorldX),
        y: Math.min(selection.startWorldY, selection.currentWorldY),
        width: Math.abs(selection.currentWorldX - selection.startWorldX),
        height: Math.abs(selection.currentWorldY - selection.startWorldY),
        fill: theme.canvas.selectionFill,
        stroke: theme.node.label,
        opacity: selection.hitMode === "intersect" ? 0.82 : 0.68,
    });
}

function syncViewport(viewport: ViewportTransform, width: number, height: number, underlay: UnderlayScene, overlay: OverlayScene, props: CanvasLeaferGraphicsLayerProps) {
    const scale = Math.max(viewport.k, 0.05);
    for (const scene of [underlay, overlay]) scene.world.set({ x: viewport.x, y: viewport.y, scaleX: scale, scaleY: scale });

    overlay.selection.set({
        strokeWidth: 1 / scale,
        cornerRadius: 2 / scale,
        dashPattern: [4 / scale, 4 / scale],
    });
    if (props.selectedNodeBounds) syncSelectionBounds(overlay.selectionBounds, liveSelectedNodeBounds(props.selectedNodeBounds, overlay.dragPreview), scale);
    overlay.selectionBounds.set({
        strokeWidth: 1 / scale,
        cornerRadius: 2 / scale,
        dashPattern: [4 / scale, 4 / scale],
        opacity: 0.68,
    });
    overlay.guides.set({
        stroke: props.theme.accent.primary,
        strokeWidth: 1 / scale,
        dashPattern: [5 / scale, 5 / scale],
        opacity: 0.72,
    });
    syncGuidePath(overlay, viewport, width, height);
}

function isViewportPreview(container: HTMLDivElement, viewport: ViewportTransform, rasterViewport: ViewportTransform) {
    return container.dataset.canvasViewportInteracting === "true" && !sameCanvasViewport(viewport, rasterViewport);
}

function applyScenePreview(viewport: ViewportTransform, rasterViewport: ViewportTransform, ...scenes: LeaferScene[]) {
    // 将已栅格画面的屏幕坐标映射到实时视口，缩放手势期间不触碰 Leafer 场景树。
    const { ratio, x, y } = calculateCanvasPreviewTransform(viewport, rasterViewport);
    for (const scene of scenes) {
        scene.host.style.transformOrigin = "0 0";
        scene.host.style.transform = `translate3d(${x}px, ${y}px, 0) scale(${ratio})`;
        scene.host.style.willChange = "transform";
        scene.host.dataset.canvasLeaferPreview = "true";
    }
}

function hasScenePreview(...scenes: LeaferScene[]) {
    return scenes.some((scene) => scene.host.dataset.canvasLeaferPreview === "true");
}

function resetScenePreview(...scenes: LeaferScene[]) {
    for (const scene of scenes) {
        scene.host.style.transform = "";
        scene.host.style.transformOrigin = "";
        scene.host.style.willChange = "";
        delete scene.host.dataset.canvasLeaferPreview;
    }
}

function forceSceneRender(...scenes: LeaferScene[]) {
    for (const scene of scenes) scene.leafer.forceRender(undefined, true);
}

function liveSelectedNodeBounds(bounds: NonNullable<NodeBounds>, preview: CanvasNodeDragPreview | null) {
    return offsetSelectedNodeBounds(bounds, preview);
}

function syncLiveSelectionBounds(scene: OverlayScene, props: CanvasLeaferGraphicsLayerProps, viewportScale: number) {
    const bounds = props.selectedNodeBounds;
    const selection = props.selectionBox;
    scene.selectionBounds.visible = Boolean(bounds && !selection);
    if (!bounds || selection) return;
    syncSelectionBounds(scene.selectionBounds, liveSelectedNodeBounds(bounds, scene.dragPreview), viewportScale);
    scene.selectionBounds.stroke = props.theme.node.label;
}

function syncSelectionBounds(rect: Rect, bounds: NonNullable<NodeBounds>, viewportScale: number) {
    const padding = 12 / Math.max(viewportScale, 0.05);
    rect.set({
        x: bounds.left - padding,
        y: bounds.top - padding,
        width: bounds.width + padding * 2,
        height: bounds.height + padding * 2,
    });
}

function syncGuidePath(overlay: OverlayScene, viewport: ViewportTransform, width: number, height: number) {
    const guides = overlay.dragPreview?.guides;
    if (guides?.vertical === undefined && guides?.horizontal === undefined) {
        overlay.guides.visible = false;
        return;
    }
    const scale = Math.max(viewport.k, 0.05);
    const left = -viewport.x / scale;
    const top = -viewport.y / scale;
    const right = left + width / scale;
    const bottom = top + height / scale;
    const commands: string[] = [];
    if (typeof guides.vertical === "number") commands.push(`M ${guides.vertical} ${top} L ${guides.vertical} ${bottom}`);
    if (typeof guides.horizontal === "number") commands.push(`M ${left} ${guides.horizontal} L ${right} ${guides.horizontal}`);
    overlay.guides.set({ visible: true, path: commands.join(" ") });
}
