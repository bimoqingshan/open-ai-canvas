import { useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type ReactNode, type RefObject } from "react";

import type { BatchScroll } from "@/lib/canvas/canvas-batch-references";
import type { CanvasInteractionChannel } from "@/lib/canvas/canvas-interaction-channel";
import { observeCanvasGestureActive, subscribeCanvasGraphicsViewportPreview } from "@/lib/canvas/canvas-live-viewport";
import { intersectsCanvasBounds } from "@/lib/canvas/canvas-node-visibility";
import { canvasNodeRenderPadding } from "@/lib/canvas/canvas-render-budget";
import { canvasNodeBounds, type CanvasSpatialBounds } from "@/lib/canvas/canvas-spatial-index";
import type { CanvasViewportSize } from "@/lib/canvas/canvas-viewport";
import type { CanvasDisplayConnection, CanvasNodeData, ViewportTransform } from "@/types/canvas";

type Preview = { nodes: CanvasNodeData[]; connections: CanvasDisplayConnection[] };
type Query = (bounds: CanvasSpatialBounds) => Preview;
const EMPTY: Preview = { nodes: [], connections: [] };

function screenBounds(view: ViewportTransform, size: CanvasViewportSize, padding: number): CanvasSpatialBounds {
    return { left: (-view.x - padding) / view.k, top: (-view.y - padding) / view.k, right: (size.width - view.x + padding) / view.k, bottom: (size.height - view.y + padding) / view.k };
}

const EMPTY_BATCH_SCROLL: Record<string, BatchScroll> = {};
const NOOP_SUBSCRIBE = () => () => {};
const RETURN_NULL = () => null;
const RETURN_EMPTY_BATCH_SCROLL = () => EMPTY_BATCH_SCROLL;

export function CanvasGestureRenderWindow({
    containerRef,
    viewport,
    size,
    query,
    connections,
    interactionChannel,
    hideNodeConnections = false,
    filterConnections,
    children,
}: {
    containerRef: RefObject<HTMLDivElement | null>;
    viewport: ViewportTransform;
    size: CanvasViewportSize;
    query: Query;
    connections: CanvasDisplayConnection[];
    interactionChannel?: CanvasInteractionChannel;
    hideNodeConnections?: boolean;
    filterConnections: (entries: CanvasDisplayConnection[], hoveredNodeId: string | null, batchScrollById: Record<string, BatchScroll>) => CanvasDisplayConnection[];
    children: (nodes: CanvasNodeData[], connections: CanvasDisplayConnection[]) => ReactNode;
}) {
    const hoveredNodeId = useSyncExternalStore(hideNodeConnections && interactionChannel ? interactionChannel.subscribeHoveredNodeId : NOOP_SUBSCRIBE, hideNodeConnections && interactionChannel ? interactionChannel.getHoveredNodeId : RETURN_NULL);
    const batchScrollById = useSyncExternalStore(interactionChannel ? interactionChannel.subscribeBatchScroll : NOOP_SUBSCRIBE, interactionChannel ? interactionChannel.getBatchScrollById : RETURN_EMPTY_BATCH_SCROLL);
    const [snapshot, setSnapshot] = useState<{ viewport: ViewportTransform; preview: Preview } | null>(null);
    const latest = useRef<ViewportTransform | null>(null);
    const queryRef = useRef(query);
    queryRef.current = query;
    const preview = snapshot?.viewport === viewport ? snapshot.preview : EMPTY;
    useLayoutEffect(() => {
        const container = containerRef.current;
        if (!container) return;
        const padding = canvasNodeRenderPadding(false);
        let covered = screenBounds(viewport, size, 0);
        let previous = EMPTY;
        const pendingNodes = new Map<CanvasNodeData, CanvasSpatialBounds>();
        const update = (next: ViewportTransform) => {
            if (container.dataset.canvasViewportInteracting !== "true") return;
            latest.current = next;
            const view = screenBounds(next, size, 0);
            let result = previous;
            if (view.left < covered.left || view.top < covered.top || view.right > covered.right || view.bottom > covered.bottom) {
                covered = screenBounds(next, size, padding);
                const { nodes, connections } = queryRef.current(covered);
                const retained = new Set(nodes);
                const mounted = previous.nodes.filter((node) => retained.has(node));
                const mountedNodes = new Set(mounted);
                pendingNodes.clear();
                for (const node of nodes) {
                    if (!mountedNodes.has(node)) pendingNodes.set(node, canvasNodeBounds(node));
                }
                result = { nodes: mounted, connections };
            }
            // 查询缓冲区只收集候选。真正进入屏幕时才挂载，已进入的节点保留到离开缓冲区。
            const entering: CanvasNodeData[] = [];
            for (const [node, bounds] of pendingNodes) {
                if (!intersectsCanvasBounds(bounds, view)) continue;
                entering.push(node);
                pendingNodes.delete(node);
            }
            if (entering.length) result = { ...result, nodes: [...result.nodes, ...entering] };
            if (result === previous) return;
            if (
                result.nodes.length === previous.nodes.length &&
                result.connections.length === previous.connections.length &&
                result.nodes.every((node, index) => node === previous.nodes[index]) &&
                result.connections.every((entry, index) => entry.connection === previous.connections[index].connection)
            )
                return;
            previous = result;
            setSnapshot({ viewport, preview: result });
        };
        const stopPreview = subscribeCanvasGraphicsViewportPreview(container, update);
        if (latest.current) update(latest.current);
        const stopGesture = observeCanvasGestureActive(
            container.ownerDocument,
            () => {
                if (container.dataset.canvasViewportInteracting) return;
                latest.current = null;
                covered = screenBounds(viewport, size, 0);
                previous = EMPTY;
                pendingNodes.clear();
                setSnapshot(null);
            },
            container,
        );
        return () => {
            stopPreview();
            stopGesture();
        };
    }, [containerRef, size, viewport]);
    const visibleConnectionsRef = useRef<CanvasDisplayConnection[]>([]);
    const visibleConnections = useMemo(() => {
        const next = filterConnections(preview.connections.length ? [...connections, ...preview.connections] : connections, hoveredNodeId, batchScrollById);
        const previous = visibleConnectionsRef.current;
        if (previous.length === next.length && next.every((entry, index) => entry === previous[index])) {
            return previous;
        }
        visibleConnectionsRef.current = next;
        return next;
    }, [batchScrollById, connections, filterConnections, hoveredNodeId, preview.connections]);
    return useMemo(() => children(preview.nodes, visibleConnections), [children, preview.nodes, visibleConnections]);
}
