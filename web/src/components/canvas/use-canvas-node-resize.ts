import { useEffect, useRef, type PointerEvent } from "react";
import type { CanvasNodeData, Position } from "@/types/canvas";
import { getNodeResizeMinSize, shouldKeepAspectRatio } from "@/lib/canvas/node-registry";
import { solveNodeResize, type NodeResizeCorner } from "@/lib/canvas/node-resize-geometry";

type ResizeCallback = (id: string, width: number, height: number, position?: Position) => void;

type ResizeLifecycle = {
    onResizeStart?: () => void;
    onResizeEnd?: () => void;
};

export function useCanvasNodeResize(node: CanvasNodeData, scale: number, minimumHeight: number | null, onResize: ResizeCallback, readOnly = false, lifecycle?: ResizeLifecycle) {
    const dispose = useRef<(() => void) | null>(null);
    const latest = useRef(onResize);
    latest.current = onResize;
    const latestLifecycle = useRef(lifecycle);
    latestLifecycle.current = lifecycle;
    const disabled = readOnly || Boolean(node.metadata?.locked);
    useEffect(() => {
        if (disabled) dispose.current?.();
        return () => dispose.current?.();
    }, [node.id, disabled]);

    return (event: PointerEvent<HTMLElement>, corner: NodeResizeCorner) => {
        event.stopPropagation();
        const target: HTMLElement = event.currentTarget;
        // 未选中节点在缩放期间跳过 React 重渲染时，从视口容器写入的 --canvas-live-scale 读取实时缩放比，避免悬停拖拽缩放漂移。
        const liveScaleVar = typeof window !== "undefined" ? Number.parseFloat(window.getComputedStyle(target).getPropertyValue("--canvas-live-scale")) : Number.NaN;
        const effectiveScale = Number.isFinite(liveScaleVar) && liveScaleVar > 0 ? liveScaleVar : scale;
        if (disabled || dispose.current || event.button !== 0 || !(effectiveScale > 0) || !Number.isFinite(effectiveScale)) return;
        event.preventDefault();
        const pointer = event.pointerId;
        const origin = { x: event.clientX, y: event.clientY };
        let previous = origin;
        const minimum = getNodeResizeMinSize(node);
        const snapshot = {
            position: { ...node.position },
            width: node.width,
            height: node.height,
            corner,
            minimumWidth: minimum.width,
            minimumHeight: minimumHeight ?? minimum.height,
            ratio: shouldKeepAspectRatio(node) ? (node.metadata?.naturalWidth || node.width) / (node.metadata?.naturalHeight || node.height || 1) : undefined,
        };
        const listeners = new AbortController();
        let pendingSize: { width: number; height: number; position?: Position } | null = null;
        let rafId: number | null = null;
        const flushPending = () => {
            if (rafId !== null) {
                cancelAnimationFrame(rafId);
                rafId = null;
            }
            if (!pendingSize) return;
            const next = pendingSize;
            pendingSize = null;
            latest.current(node.id, next.width, next.height, next.position);
        };
        let stopped = false;
        const stop = () => {
            if (stopped) return;
            stopped = true;
            if (rafId !== null) {
                cancelAnimationFrame(rafId);
                rafId = null;
            }
            pendingSize = null;
            listeners.abort();
            try {
                if (target.hasPointerCapture(pointer)) target.releasePointerCapture(pointer);
            } catch {
                // ignore detached synthetic pointer
            }
            dispose.current = null;
            latestLifecycle.current?.onResizeEnd?.();
        };
        const move = (next: globalThis.PointerEvent) => {
            if (next.pointerId !== pointer || (previous.x === next.clientX && previous.y === next.clientY)) return;
            previous = { x: next.clientX, y: next.clientY };
            pendingSize = solveNodeResize(snapshot, { x: (next.clientX - origin.x) / effectiveScale, y: (next.clientY - origin.y) / effectiveScale });
            if (rafId === null) {
                rafId = requestAnimationFrame(flushPending);
            }
        };
        latestLifecycle.current?.onResizeStart?.();
        try {
            target.setPointerCapture(pointer);
        } catch {
            // ignore synthetic pointer without active capture
        }
        target.addEventListener("pointermove", move, { signal: listeners.signal });
        target.addEventListener(
            "pointerup",
            (next) => {
                if (next.pointerId !== pointer) return;
                try {
                    move(next);
                    flushPending();
                } finally {
                    stop();
                }
            },
            { signal: listeners.signal },
        );
        target.addEventListener(
            "pointercancel",
            (next) => {
                if (next.pointerId === pointer) stop();
            },
            { signal: listeners.signal },
        );
        target.addEventListener(
            "lostpointercapture",
            (next) => {
                if (next.pointerId === pointer) stop();
            },
            { signal: listeners.signal },
        );
        window.addEventListener("blur", stop, { signal: listeners.signal });
        dispose.current = stop;
    };
}
