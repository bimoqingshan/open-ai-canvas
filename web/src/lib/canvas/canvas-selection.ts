import { isFrameNode } from "@/lib/canvas/canvas-frame";
import { buildCanvasSpatialIndex, canvasNodeBounds, type CanvasSpatialBounds, type CanvasSpatialIndex } from "@/lib/canvas/canvas-spatial-index";
import type { CanvasNodeData, CanvasSelectionStrategy } from "@/types/canvas";

type SelectionModifiers = {
    altKey: boolean;
    ctrlKey: boolean;
    metaKey: boolean;
    shiftKey: boolean;
};

type CanvasPointerIntentInput = SelectionModifiers & {
    background: boolean;
    boxSelectEnabled: boolean;
    button: number;
    pointerType: string;
    spacePressed: boolean;
};

export type CanvasPointerIntent = "ignore" | "pan" | "select";

/**
 * Keeps desktop selection and navigation on separate event paths: mouse drag
 * selects by default, while touch, Space + drag and middle-button drag pan.
 * Trackpad gestures arrive as wheel events and never pass through this router.
 */
export function resolveCanvasPointerIntent(input: CanvasPointerIntentInput): CanvasPointerIntent {
    if (input.pointerType === "touch") return input.background ? "pan" : "ignore";
    if (input.button === 2) return input.background ? "pan" : "ignore";
    if (input.button === 1) return "pan";
    if (input.button !== 0) return "ignore";
    if (input.spacePressed) return "pan";
    if (!input.background) return "ignore";
    if (input.boxSelectEnabled || input.altKey || input.ctrlKey || input.metaKey || input.shiftKey) return "select";
    return "pan";
}

export type CanvasSelectionSpatialIndexCache = {
    get: (nodes: CanvasNodeData[]) => CanvasSpatialIndex<CanvasNodeData>;
};

// 仅在建索引时合并可见子项的包围盒，不改变分组实际尺寸或点选范围。
function selectionNodeBounds(node: CanvasNodeData, children: Map<string, CanvasNodeData[]>): CanvasSpatialBounds {
    const bounds = canvasNodeBounds(node);
    const members = children.get(node.id);
    if (!members) return bounds;
    for (const member of members) {
        const child = selectionNodeBounds(member, children);
        bounds.left = Math.min(bounds.left, child.left);
        bounds.top = Math.min(bounds.top, child.top);
        bounds.right = Math.max(bounds.right, child.right);
        bounds.bottom = Math.max(bounds.bottom, child.bottom);
    }
    return bounds;
}

/** Reuses the selectable-node index until the immutable node array changes. */
export function createCanvasSelectionSpatialIndexCache(): CanvasSelectionSpatialIndexCache {
    let source: CanvasNodeData[] | null = null;
    let index = buildCanvasSpatialIndex<CanvasNodeData>([]);

    return {
        get(nodes) {
            if (source === nodes) return index;
            const nodeById = new Map(nodes.map((node) => [node.id, node]));
            const roots: CanvasNodeData[] = [];
            const children = new Map<string, CanvasNodeData[]>();
            for (const node of nodes) {
                const batchRoot = node.metadata?.batchRootId ? nodeById.get(node.metadata.batchRootId) : undefined;
                if (batchRoot && !batchRoot.metadata?.imageBatchExpanded) continue;
                const parent = node.parentId ? nodeById.get(node.parentId) : undefined;
                if (!isFrameNode(parent)) {
                    roots.push(node);
                } else if (!parent.metadata?.frame?.collapsed) {
                    const members = children.get(parent.id);
                    if (members) members.push(node);
                    else children.set(parent.id, [node]);
                }
            }
            index = buildCanvasSpatialIndex(roots.map((node) => ({ id: node.id, bounds: selectionNodeBounds(node, children), value: node })));
            source = nodes;
            return index;
        },
    };
}

export function resolveCanvasSelectionStrategy(modifiers: SelectionModifiers): CanvasSelectionStrategy {
    if (modifiers.altKey) return "subtract";
    if (modifiers.ctrlKey || modifiers.metaKey) return "toggle";
    if (modifiers.shiftKey) return "add";
    return "replace";
}

export function createCanvasSelectionBounds(startWorldX: number, startWorldY: number, currentWorldX: number, currentWorldY: number): CanvasSpatialBounds {
    return {
        left: Math.min(startWorldX, currentWorldX),
        top: Math.min(startWorldY, currentWorldY),
        right: Math.max(startWorldX, currentWorldX),
        bottom: Math.max(startWorldY, currentWorldY),
    };
}

export function applyCanvasSelectionStrategy(initialSelection: Iterable<string>, hitNodeIds: Iterable<string>, strategy: CanvasSelectionStrategy): Set<string> {
    const hits = Array.from(hitNodeIds);
    if (strategy === "replace") return new Set(hits);

    const nextSelection = new Set(initialSelection);
    for (const nodeId of hits) {
        if (strategy === "add") nextSelection.add(nodeId);
        else if (strategy === "subtract") nextSelection.delete(nodeId);
        else if (nextSelection.has(nodeId)) nextSelection.delete(nodeId);
        else nextSelection.add(nodeId);
    }
    return nextSelection;
}

export function resolveCanvasSelectionPreviewDelta(initialSelection: ReadonlySet<string>, hitNodeIds: ReadonlySet<string>, strategy: CanvasSelectionStrategy) {
    const includeNodeIds = new Set<string>();
    const removeNodeIds = new Set<string>();

    if (strategy === "replace") {
        for (const nodeId of hitNodeIds) {
            if (!initialSelection.has(nodeId)) includeNodeIds.add(nodeId);
        }
        for (const nodeId of initialSelection) {
            if (!hitNodeIds.has(nodeId)) removeNodeIds.add(nodeId);
        }
        return { includeNodeIds, removeNodeIds };
    }

    for (const nodeId of hitNodeIds) {
        if (strategy === "add") {
            if (!initialSelection.has(nodeId)) includeNodeIds.add(nodeId);
        } else if (strategy === "subtract") {
            if (initialSelection.has(nodeId)) removeNodeIds.add(nodeId);
        } else if (initialSelection.has(nodeId)) removeNodeIds.add(nodeId);
        else includeNodeIds.add(nodeId);
    }
    return { includeNodeIds, removeNodeIds };
}

export type SelectedNodeBounds = {
    left: number;
    top: number;
    width: number;
    height: number;
    count: number;
};

export function selectedNodesWorldBounds(nodes: Array<{ id: string; position: { x: number; y: number }; width: number; height: number }>, preview?: { x: number; y: number; nodeIds: ReadonlySet<string> } | null): SelectedNodeBounds | null {
    if (nodes.length < 2) return null;
    const left = Math.min(...nodes.map((node) => node.position.x + (preview?.nodeIds.has(node.id) ? preview.x : 0)));
    const top = Math.min(...nodes.map((node) => node.position.y + (preview?.nodeIds.has(node.id) ? preview.y : 0)));
    const right = Math.max(...nodes.map((node) => node.position.x + (preview?.nodeIds.has(node.id) ? preview.x : 0) + node.width));
    const bottom = Math.max(...nodes.map((node) => node.position.y + (preview?.nodeIds.has(node.id) ? preview.y : 0) + node.height));
    return { left, top, width: right - left, height: bottom - top, count: nodes.length };
}

export function offsetSelectedNodeBounds(bounds: SelectedNodeBounds, preview: { x: number; y: number } | null | undefined): SelectedNodeBounds {
    if (!preview || (preview.x === 0 && preview.y === 0)) return bounds;
    return { ...bounds, left: bounds.left + preview.x, top: bounds.top + preview.y };
}
