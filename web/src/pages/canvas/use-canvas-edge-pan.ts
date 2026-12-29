import { useCallback, useEffect, useRef } from "react";

import { CANVAS_EDGE_PAN_MAX_FRAME_SECONDS, canvasEdgePanVelocity, type CanvasEdgePanRect } from "@/lib/canvas/canvas-edge-pan";
import type { ViewportTransform } from "@/types/canvas";

export type CanvasEdgePanViewport = {
    viewportRef: { current: ViewportTransform };
    readContainerRect: () => CanvasEdgePanRect | null;
    preview: (next: ViewportTransform) => void;
    commit: (next: ViewportTransform) => void;
};

type EdgePanOptions<T> = {
    viewport?: CanvasEdgePanViewport;
    canPan: (event: T) => boolean;
    onMove: (event: T) => void;
};

/** 指针移动和边缘平移共用一条帧链，停在边缘时也用最新视口重算拖拽预览。 */
export function useCanvasEdgePan<T extends { clientX: number; clientY: number }>(options: EdgePanOptions<T>) {
    const optionsRef = useRef(options);
    optionsRef.current = options;
    const frameRef = useRef<number | null>(null);
    const pointerRef = useRef<T | null>(null);
    const pannedRef = useRef(false);

    const stop = useCallback(() => {
        if (frameRef.current !== null) cancelAnimationFrame(frameRef.current);
        frameRef.current = null;
        pointerRef.current = null;
    }, []);

    const scheduleMove = useCallback((event: T) => {
        pointerRef.current = event;
        if (frameRef.current !== null) return;
        let lastTick: number | null = null;
        let lastEvent: T | null = null;
        let remainingX = 0;
        let remainingY = 0;
        const tick = (now: number) => {
            frameRef.current = null;
            const pointer = pointerRef.current;
            if (!pointer) return;
            const { viewport, canPan, onMove } = optionsRef.current;
            // 首次预览先判定是否越过框选阈值，轻点边缘不应移动画布。
            if (!lastEvent) onMove(pointer);
            let changed = lastEvent !== null && pointer !== lastEvent;
            lastEvent = pointer;
            const rect = viewport && canPan(pointer) ? viewport.readContainerRect() : null;
            if (viewport && rect) {
                const velocity = canvasEdgePanVelocity({ x: pointer.clientX, y: pointer.clientY }, rect);
                if (velocity.x || velocity.y) {
                    const seconds = lastTick === null ? 0 : Math.max(0, Math.min((now - lastTick) / 1000, CANVAS_EDGE_PAN_MAX_FRAME_SECONDS));
                    lastTick = now;
                    remainingX += velocity.x * seconds;
                    remainingY += velocity.y * seconds;
                    const dx = Math.trunc(remainingX);
                    const dy = Math.trunc(remainingY);
                    remainingX -= dx;
                    remainingY -= dy;
                    if (dx || dy) {
                        const current = viewport.viewportRef.current;
                        viewport.preview({ x: current.x + dx, y: current.y + dy, k: current.k });
                        pannedRef.current = true;
                        changed = true;
                    }
                    frameRef.current = requestAnimationFrame(tick);
                }
            }
            if (changed) onMove(pointer);
        };
        frameRef.current = requestAnimationFrame(tick);
    }, []);

    const finishEdgePan = useCallback(() => {
        stop();
        const { viewport } = optionsRef.current;
        if (pannedRef.current && viewport) viewport.commit(viewport.viewportRef.current);
        pannedRef.current = false;
    }, [stop]);

    useEffect(() => stop, [stop]);

    return { scheduleMove, finishEdgePan };
}
