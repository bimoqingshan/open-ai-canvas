import { applyCanvasSelectionStrategy } from "./canvas-selection";
import type { CanvasSpatialBounds } from "./canvas-spatial-index";
import type { CanvasSelectionStrategy, Position } from "@/types/canvas";

type Curve = { startX: number; startY: number; endX: number; endY: number; controlOffset: number };

// 复用实际显示路径的控制点，避开已隐藏连线，也包含表格滚动、折叠和端口偏移。
const curves = new WeakMap<SVGPathElement, Curve>();

export function registerCanvasConnectionCurve(path: SVGPathElement, curve: Curve) {
    curves.set(path, curve);
}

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

export function createCanvasEdgeSelection(host: HTMLElement, initial: Set<string>, strategy: CanvasSelectionStrategy) {
    const paths = new Map<string, SVGPathElement>();
    host.querySelectorAll<SVGPathElement>("path[data-connection-id]").forEach((path) => {
        if (curves.has(path)) paths.set(path.dataset.connectionId!, path);
    });
    let preview = new Set<string>();
    const paint = (next: Set<string>) => {
        for (const id of preview) {
            if (next.has(id)) continue;
            const path = paths.get(id);
            if (!path) continue;
            path.style.removeProperty("stroke");
            path.style.removeProperty("stroke-width");
        }
        for (const id of next) {
            if (preview.has(id)) continue;
            const path = paths.get(id);
            if (!path) continue;
            path.style.stroke = "var(--workspace-accent)";
            path.style.strokeWidth = "2";
        }
        preview = next;
    };
    return {
        update(rect: CanvasSpatialBounds | null) {
            const hits = new Set<string>();
            if (rect) {
                for (const [id, path] of paths) {
                    if (path.isConnected && canvasCurveHitsSelection(curves.get(path)!, rect)) hits.add(id);
                }
            }
            const next = rect ? applyCanvasSelectionStrategy(initial, hits, strategy) : hits;
            paint(next);
            return next;
        },
        clear: () => paint(new Set()),
    };
}
