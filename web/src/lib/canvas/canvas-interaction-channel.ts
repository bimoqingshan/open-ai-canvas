import type { Dispatch, SetStateAction } from "react";
import type { BatchScroll } from "./canvas-batch-references";

export type CanvasInteractionChannel = {
    getHoveredNodeId: () => string | null;
    setHoveredNodeId: Dispatch<SetStateAction<string | null>>;
    subscribeHoveredNodeId: (listener: () => void) => () => void;
    getScriptScrollTopById: () => Record<string, number>;
    setScriptScrollTop: (nodeId: string, scrollTop: number) => void;
    getBatchScrollById: () => Record<string, BatchScroll>;
    setBatchScroll: (nodeId: string, scroll: BatchScroll) => void;
    subscribeBatchScroll: (listener: () => void) => () => void;
    deleteScrollNodes: (removedIds: ReadonlySet<string>) => void;
    getScrollVersion: () => number;
    subscribeScroll: (listener: (nodeId?: string) => void) => () => void;
};

/**
 * 隔离高频的悬停与节点内滚动状态，避免在 4,600+ 行的画布根组件上触发整页重渲染。
 * 只有真正关心连线过滤或连线锚点的子层订阅对应事件。
 */
export function createCanvasInteractionChannel(): CanvasInteractionChannel {
    let hoveredNodeId: string | null = null;
    let scriptScrollTopById: Record<string, number> = {};
    let batchScrollById: Record<string, BatchScroll> = {};
    let scrollVersion = 0;

    const hoverListeners = new Set<() => void>();
    const batchScrollListeners = new Set<() => void>();
    const scrollListeners = new Set<(nodeId?: string) => void>();

    const notifyScroll = (nodeId?: string) => {
        scrollVersion += 1;
        for (const listener of scrollListeners) listener(nodeId);
    };

    const setHoveredNodeId: Dispatch<SetStateAction<string | null>> = (next) => {
        const resolved = typeof next === "function" ? next(hoveredNodeId) : next;
        if (resolved === hoveredNodeId) return;
        hoveredNodeId = resolved;
        for (const listener of hoverListeners) listener();
    };

    const setScriptScrollTop = (nodeId: string, scrollTop: number) => {
        if ((scriptScrollTopById[nodeId] || 0) === scrollTop) return;
        scriptScrollTopById = { ...scriptScrollTopById, [nodeId]: scrollTop };
        notifyScroll(nodeId);
    };

    const setBatchScroll = (nodeId: string, scroll: BatchScroll) => {
        const current = batchScrollById[nodeId];
        if (current?.top === scroll.top && current?.left === scroll.left) return;
        batchScrollById = { ...batchScrollById, [nodeId]: scroll };
        for (const listener of batchScrollListeners) listener();
        notifyScroll(nodeId);
    };

    const deleteScrollNodes = (removedIds: ReadonlySet<string>) => {
        if (!removedIds.size) return;
        let scriptChanged = false;
        let batchChanged = false;
        for (const id of removedIds) {
            if (id in scriptScrollTopById) scriptChanged = true;
            if (id in batchScrollById) batchChanged = true;
        }
        if (scriptChanged) {
            scriptScrollTopById = Object.fromEntries(Object.entries(scriptScrollTopById).filter(([id]) => !removedIds.has(id)));
        }
        if (batchChanged) {
            batchScrollById = Object.fromEntries(Object.entries(batchScrollById).filter(([id]) => !removedIds.has(id)));
            for (const listener of batchScrollListeners) listener();
        }
        if (scriptChanged || batchChanged) notifyScroll();
    };

    return {
        getHoveredNodeId: () => hoveredNodeId,
        setHoveredNodeId,
        subscribeHoveredNodeId(listener) {
            hoverListeners.add(listener);
            return () => hoverListeners.delete(listener);
        },
        getScriptScrollTopById: () => scriptScrollTopById,
        setScriptScrollTop,
        getBatchScrollById: () => batchScrollById,
        setBatchScroll,
        subscribeBatchScroll(listener) {
            batchScrollListeners.add(listener);
            return () => batchScrollListeners.delete(listener);
        },
        deleteScrollNodes,
        getScrollVersion: () => scrollVersion,
        subscribeScroll(listener) {
            scrollListeners.add(listener);
            return () => scrollListeners.delete(listener);
        },
    };
}
