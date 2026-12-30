import { useEffect, useRef, useState, type MouseEvent as ReactMouseEvent, type PointerEvent as ReactPointerEvent } from "react";

import { referenceReorderPreviewIds, referenceReorderScrollSpeed, referenceReorderTargetIndex } from "@/lib/canvas/canvas-reference-reorder";

type ReorderDrag = { sourceIndex: number; targetIndex: number; deltaX: number; deltaY: number; step: number };

export function useReferenceReorder(targetNodeId: string | undefined, nodeIds: string[], onReorder?: (orderedNodeIds: string[]) => void) {
    const trackRef = useRef<HTMLDivElement>(null);
    const cancelRef = useRef<(() => void) | null>(null);
    const suppressClick = useRef(false);
    const [drag, setDrag] = useState<ReorderDrag | null>(null);

    // 预览图异步加载不会中断手势，连线顺序或目标变化时则放弃旧落点。
    const orderKey = JSON.stringify([targetNodeId, ...nodeIds]);
    useEffect(() => () => cancelRef.current?.(), [orderKey]);

    const start = (event: ReactPointerEvent<HTMLElement>, sourceIndex: number) => {
        if (event.button !== 0 || cancelRef.current) return;
        suppressClick.current = false;
        const track = trackRef.current;
        if (!track || !onReorder || nodeIds.length < 2) return;
        const button = (event.target as Element).closest("button");
        if (!button || button.classList.contains("canvas-node-reference-remove")) return;
        if (event.pointerType === "touch" && !button.classList.contains("canvas-node-reference-drag-handle")) return;
        event.stopPropagation();

        // 保留原按钮的点击目标；在画布缩放下将屏幕位移换回滚动容器的 CSS 像素。
        const { pointerId, clientX: startX, clientY: startY } = event;
        button.setPointerCapture(pointerId);
        const bounds = track.getBoundingClientRect();
        const scale = bounds.width / track.offsetWidth;
        const [first, second] = track.querySelectorAll<HTMLElement>("[data-reference-chip]");
        const step = (second.getBoundingClientRect().left - first.getBoundingClientRect().left) / scale;
        const startScroll = track.scrollLeft;
        const controller = new AbortController();
        const { signal } = controller;
        let frame = 0;
        let x = startX;
        let y = startY;
        let targetIndex = sourceIndex;
        let dragging = false;

        const update = () => {
            const distance = (x - startX) / scale + track.scrollLeft - startScroll;
            const deltaX = Math.max(-sourceIndex * step, Math.min((nodeIds.length - sourceIndex - 1) * step, distance));
            const deltaY = Math.max(-10, Math.min(10, (y - startY) / scale));
            targetIndex = referenceReorderTargetIndex(sourceIndex, deltaX, step, nodeIds.length);
            setDrag({ sourceIndex, targetIndex, deltaX, deltaY, step });
        };
        const scroll = () => {
            frame = 0;
            const speed = referenceReorderScrollSpeed(x, bounds.left, bounds.right);
            if (!speed) return;
            const before = track.scrollLeft;
            track.scrollLeft += speed;
            if (track.scrollLeft === before) return;
            update();
            frame = requestAnimationFrame(scroll);
        };
        const move = (e: PointerEvent) => {
            if (e.pointerId !== pointerId) return;
            x = e.clientX;
            y = e.clientY;
            if (!dragging && Math.hypot(x - startX, y - startY) < 6) return;
            e.preventDefault();
            dragging = true;
            update();
            if (!frame) frame = requestAnimationFrame(scroll);
        };
        const finish = (commit: boolean) => {
            controller.abort();
            cancelRef.current = null;
            cancelAnimationFrame(frame);
            if (button.hasPointerCapture(pointerId)) button.releasePointerCapture(pointerId);
            if (!dragging) return;
            suppressClick.current = true;
            setDrag(null);
            if (commit && targetIndex !== sourceIndex) onReorder(referenceReorderPreviewIds(nodeIds, sourceIndex, targetIndex));
        };
        const end = (e: PointerEvent) => {
            if (e.pointerId === pointerId) finish(e.type === "pointerup");
        };
        const cancel = () => finish(false);
        cancelRef.current = cancel;
        window.addEventListener("pointermove", move, { signal });
        window.addEventListener("pointerup", end, { signal });
        window.addEventListener("pointercancel", end, { signal });
        button.addEventListener("lostpointercapture", end, { signal });
        window.addEventListener("blur", cancel, { signal });
        window.addEventListener(
            "keydown",
            (e) => {
                if (e.key !== "Escape") return;
                e.preventDefault();
                e.stopPropagation();
                cancel();
            },
            { capture: true, signal },
        );
    };

    const onClickCapture = (event: ReactMouseEvent) => {
        if (!suppressClick.current || !event.detail) return;
        event.preventDefault();
        event.stopPropagation();
        suppressClick.current = false;
    };

    return { trackRef, drag, start, onClickCapture };
}
