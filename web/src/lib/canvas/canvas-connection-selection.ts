import type { CanvasDisplayConnection, CanvasNodeData, Position } from "@/types/canvas";
import type { BatchScroll } from "./canvas-batch-references";
import { canvasConnectionCurve, MIN_CONNECTION_CONTROL_OFFSET } from "./canvas-connection-geometry";
import type { CanvasIndexedConnection } from "./canvas-connection-index";
import type { CanvasInteractionChannel } from "./canvas-interaction-channel";
import type { CanvasSpatialBounds, CanvasSpatialIndex } from "./canvas-spatial-index";

type Curve = NonNullable<ReturnType<typeof canvasConnectionCurve>>;

export function canvasCurvePoint({ startX, startY, endX, endY, controlOffset }: Curve, t: number): Position {
    const u = 1 - t;
    return {
        x: u ** 3 * startX + 3 * u * u * t * (startX + controlOffset) + 3 * u * t * t * (endX - controlOffset) + t ** 3 * endX,
        y: startY + (endY - startY) * t * t * (3 - 2 * t),
    };
}

// 先粗采样再局部收窄。保存曲线参数，端口因表格滚动而移动时剪刀仍贴在线上。
export function nearestCanvasCurveParameter(curve: Curve, pointer: Position) {
    const distanceSq = (point: Position) => (point.x - pointer.x) ** 2 + (point.y - pointer.y) ** 2;
    const samples = 48;
    let bestT = 0;
    let bestDistance = Infinity;
    for (let index = 0; index <= samples; index++) {
        const t = index / samples;
        const distance = distanceSq(canvasCurvePoint(curve, t));
        if (distance < bestDistance) {
            bestDistance = distance;
            bestT = t;
        }
    }
    let low = Math.max(0, bestT - 1 / samples);
    let high = Math.min(1, bestT + 1 / samples);
    for (let iteration = 0; iteration < 40; iteration++) {
        const left = low + (high - low) / 3;
        const right = high - (high - low) / 3;
        if (distanceSq(canvasCurvePoint(curve, left)) < distanceSq(canvasCurvePoint(curve, right))) high = right;
        else low = left;
    }
    return (low + high) / 2;
}

export function canvasCurveHitsSelection(curve: Curve, rect: CanvasSpatialBounds) {
    const { startX, startY, endX, endY, controlOffset } = curve;
    const x1 = startX + controlOffset;
    const x2 = endX - controlOffset;
    if (Math.max(startY, endY) < rect.top || Math.min(startY, endY) > rect.bottom || Math.max(startX, endX, x1, x2) < rect.left || Math.min(startX, endX, x1, x2) > rect.right) return false;
    let ax = startX;
    let ay = startY;
    for (let i = 1; i <= 20; i++) {
        const { x: bx, y: by } = canvasCurvePoint(curve, i / 20);
        // 检查相邻采样点之间的线段，避免窄选区落在两个采样点中间。
        if (Math.max(ax, bx) >= rect.left && Math.min(ax, bx) <= rect.right && Math.max(ay, by) >= rect.top && Math.min(ay, by) <= rect.bottom) {
            if (ax === bx || ay === by) return true;
            const tx = (rect.left - ax) / (bx - ax);
            const tx2 = (rect.right - ax) / (bx - ax);
            const ty = (rect.top - ay) / (by - ay);
            const ty2 = (rect.bottom - ay) / (by - ay);
            if (Math.max(Math.min(tx, tx2), Math.min(ty, ty2)) <= Math.min(Math.max(tx, tx2), Math.max(ty, ty2))) return true;
        }
        ax = bx;
        ay = by;
    }
    return false;
}

type ConnectionScene = {
    index: CanvasSpatialIndex<CanvasIndexedConnection>;
    nodeById: ReadonlyMap<string, CanvasNodeData>;
    interactionChannel: CanvasInteractionChannel;
    filterConnections: (entries: CanvasDisplayConnection[], hoveredNodeId: string | null, batchScrollById: Record<string, BatchScroll>) => CanvasDisplayConnection[];
};

export function queryCanvasConnectionHits(bounds: CanvasSpatialBounds, { index, nodeById, interactionChannel, filterConnections }: ConnectionScene) {
    // 复用渲染索引的折叠端点，但不受视口和挂载预算限制。短线控制点可能超出端点范围。
    const candidates = index.query({ ...bounds, left: bounds.left - MIN_CONNECTION_CONTROL_OFFSET, right: bounds.right + MIN_CONNECTION_CONTROL_OFFSET });
    const entries: CanvasDisplayConnection[] = [];
    for (const { connection, fromId, toId } of candidates) {
        const from = nodeById.get(fromId);
        const to = nodeById.get(toId);
        if (from && to) entries.push({ connection, from, to });
    }
    const script = interactionChannel.getScriptScrollTopById();
    const batch = interactionChannel.getBatchScrollById();
    const hits = new Set<string>();
    for (const { connection, from, to } of filterConnections(entries, interactionChannel.getHoveredNodeId(), batch)) {
        const curve = canvasConnectionCurve(connection, from, to, script[from.id], script[to.id], batch[from.id], batch[to.id]);
        if (curve && canvasCurveHitsSelection(curve, bounds)) hits.add(connection.id);
    }
    return hits;
}

type EdgePreview = { paths: Map<string, SVGPathElement>; tails: Map<string, (selected: boolean) => void>; ids: ReadonlySet<string> };
const previews = new WeakMap<HTMLElement, EdgePreview>();

function edgePreview(host: HTMLElement) {
    let state = previews.get(host);
    if (!state) {
        state = { paths: new Map(), tails: new Map(), ids: new Set() };
        previews.set(host, state);
    }
    return state;
}

function paintSelection(path: SVGPathElement, selected: boolean) {
    path.style.stroke = selected ? "var(--workspace-accent)" : "";
    path.style.strokeWidth = selected ? "2" : "";
}

// 边缘平移会让 SVG 路径在框选中途挂载或卸载。路径只负责显示当前视口的预览。
export function registerCanvasConnectionPath(path: SVGPathElement | null) {
    const host = path?.closest<HTMLElement>("[data-canvas-viewport]");
    if (!host || !path) return;
    const id = path.dataset.connectionId!;
    const state = edgePreview(host);
    state.paths.set(id, path);
    if (state.ids.has(id)) paintSelection(path, true);
    return () => {
        if (state.paths.get(id) === path) state.paths.delete(id);
        if (state.ids.has(id)) paintSelection(path, false);
    };
}

// 表内终段单独绘制在节点上层。只通知命中变化的终段，平移中新挂载的终段立即同步。
export function observeBatchConnectionTail(host: HTMLElement, id: string, notify: (selected: boolean) => void) {
    const state = edgePreview(host);
    state.tails.set(id, notify);
    notify(state.ids.has(id));
    return () => {
        if (state.tails.get(id) === notify) state.tails.delete(id);
    };
}

export function applyCanvasEdgeSelectionPreview(host: HTMLElement | null, next: ReadonlySet<string> | null) {
    if (!host) return;
    const state = next ? edgePreview(host) : previews.get(host);
    if (!state) return;
    for (const id of state.ids) {
        if (next?.has(id)) continue;
        const path = state.paths.get(id);
        if (path) paintSelection(path, false);
        state.tails.get(id)?.(false);
    }
    if (next) {
        for (const id of next) {
            if (state.ids.has(id)) continue;
            const path = state.paths.get(id);
            if (path) paintSelection(path, true);
            state.tails.get(id)?.(true);
        }
    }
    state.ids = next ?? new Set();
}
