import { useEffect, useLayoutEffect, useMemo, useRef, useState, type RefObject } from "react";

import { observeCanvasGestureActive } from "@/lib/canvas/canvas-live-viewport";
import { canDeferMediaControls, type CanvasNodeRenderLOD } from "@/lib/canvas/canvas-node-lod";
import { canvasRenderPolicy } from "@/lib/canvas/canvas-render-motion";
import { canvasNodeBounds, type CanvasSpatialBounds } from "@/lib/canvas/canvas-spatial-index";
import type { CanvasNodeData } from "@/types/canvas";

/**
 * 屏内节点立即挂载；屏外缓冲节点按离视口距离分帧补齐。
 * 状态只存在于世界层，补齐进度不会重渲染画布页面和它的派生数据。
 */
export function useCanvasProgressiveNodeMount(candidateNodes: CanvasNodeData[], immediateNodeIds: ReadonlySet<string>, view: CanvasSpatialBounds, liveViewportRef?: RefObject<HTMLDivElement | null>) {
    const [mountedNodeIds, setMountedNodeIds] = useState<Set<string>>(() => new Set());
    const mounted = useRef(mountedNodeIds);
    const pending = useRef<{ started: number; done: (elapsed: number) => void } | null>(null);
    useLayoutEffect(() => {
        mounted.current = mountedNodeIds;
        const batch = pending.current;
        if (!batch) return;
        pending.current = null;
        batch.done(performance.now() - batch.started);
    }, [mountedNodeIds]);

    useEffect(() => {
        const viewport = liveViewportRef?.current;
        const candidateIds = new Set(candidateNodes.map((node) => node.id));
        setMountedNodeIds((current) => {
            const next = new Set<string>();
            current.forEach((id) => {
                if (candidateIds.has(id)) next.add(id);
            });
            immediateNodeIds.forEach((id) => next.add(id));
            return next.size === current.size && [...next].every((id) => current.has(id)) ? current : next;
        });
        const queue = candidateNodes
            .filter((node) => !immediateNodeIds.has(node.id) && !mounted.current.has(node.id))
            .map((node) => ({ id: node.id, distance: distanceToBounds(canvasNodeBounds(node), view) }))
            .sort((left, right) => left.distance - right.distance);
        if (!queue.length) return;
        let cursor = 0;
        let frame = 0;
        let timer = 0;
        let paused = false;
        let limit: number = canvasRenderPolicy(viewport).batch;
        const schedule = () => {
            frame = requestAnimationFrame(() => {
                const policy = canvasRenderPolicy(viewport);
                const additions = queue.slice(cursor, cursor + Math.min(policy.batch, limit));
                cursor += additions.length;
                // 从请求更新到 layout effect 才包含 React 排队及实际挂载开销。
                pending.current = {
                    started: performance.now(),
                    done(elapsed) {
                        if (elapsed > policy.sliceMs) limit = Math.max(1, Math.floor(additions.length / 2));
                        else if (elapsed < policy.sliceMs / 2) limit = Math.min(policy.batch, limit + 1);
                        if (cursor < queue.length && !paused) timer = window.setTimeout(schedule, policy.refineMs);
                    },
                };
                setMountedNodeIds((current) => {
                    const next = new Set(current);
                    additions.forEach(({ id }) => next.add(id));
                    return next;
                });
            });
        };
        const pause = () => {
            cancelAnimationFrame(frame);
            window.clearTimeout(timer);
        };
        const resume = () => {
            if (pending.current || cursor >= queue.length) return;
            const policy = canvasRenderPolicy(viewport);
            if (queue.length - cursor > policy.batch * 4) timer = window.setTimeout(schedule, policy.prefetchMs);
            else schedule();
        };
        const stopObserving =
            viewport &&
            observeCanvasGestureActive(
                viewport.ownerDocument,
                (active) => {
                    if (paused === active) return;
                    paused = active;
                    if (active) pause();
                    else resume();
                },
                viewport,
            );
        if (!paused) resume();
        return () => {
            pending.current = null;
            stopObserving?.();
            pause();
        };
    }, [candidateNodes, immediateNodeIds, view, liveViewportRef]);
    return useMemo(() => candidateNodes.filter((node) => immediateNodeIds.has(node.id) || mountedNodeIds.has(node.id)), [candidateNodes, immediateNodeIds, mountedNodeIds]);
}

type DetailLevels = ReadonlyMap<string, CanvasNodeRenderLOD>;

// 只延后已有预览的媒体控件。新节点、任务状态和正在操作的内容立即展示。
export function useCanvasProgressiveDetail(nodes: readonly CanvasNodeData[], target: DetailLevels, priority: ReadonlySet<string>, view: CanvasSpatialBounds, containerRef: RefObject<HTMLDivElement | null>, selecting: boolean) {
    const previous = useRef(target);
    const queue = useMemo(() => {
        if (previous.current === target) return null;
        const cx = (view.left + view.right) / 2;
        const cy = (view.top + view.bottom) / 2;
        const items: { id: string; distance: number }[] = [];
        for (const node of nodes) {
            if (target.get(node.id) !== "full" || priority.has(node.id)) continue;
            if (previous.current.get(node.id) !== "preview" || !canDeferMediaControls(node)) continue;
            const dx = node.position.x + node.width / 2 - cx;
            const dy = node.position.y + node.height / 2 - cy;
            items.push({ id: node.id, distance: dx * dx + dy * dy });
        }
        return items.length <= 8 ? null : items.sort((a, b) => a.distance - b.distance);
    }, [nodes, priority, target, view]);
    const [progress, setProgress] = useState<{ queue: typeof queue; count: number } | null>(null);
    const count = queue && progress?.queue === queue ? progress.count : 0;
    const result = useMemo(() => {
        if (!queue || count >= queue.length) return target;
        const next = new Map(target);
        for (let i = count; i < queue.length; i++) next.set(queue[i].id, "preview");
        return next;
    }, [queue, target, count]);
    useLayoutEffect(() => {
        previous.current = result;
    }, [result]);

    useEffect(() => {
        const container = containerRef.current;
        if (!container || selecting || !queue || count >= queue.length) return;
        let frame = 0;
        const stop = observeCanvasGestureActive(
            container.ownerDocument,
            (active) => {
                cancelAnimationFrame(frame);
                if (active) return;
                frame = requestAnimationFrame(() => {
                    if (!container.isConnected) return;
                    setProgress({ queue, count: count + canvasRenderPolicy(container).batch });
                });
            },
            container,
        );
        return () => {
            stop();
            cancelAnimationFrame(frame);
        };
    }, [containerRef, queue, count, selecting]);
    return result;
}

function distanceToBounds(node: CanvasSpatialBounds, bounds: CanvasSpatialBounds) {
    const dx = node.right < bounds.left ? bounds.left - node.right : node.left > bounds.right ? node.left - bounds.right : 0;
    const dy = node.bottom < bounds.top ? bounds.top - node.bottom : node.top > bounds.bottom ? node.top - bounds.bottom : 0;
    return Math.hypot(dx, dy);
}
