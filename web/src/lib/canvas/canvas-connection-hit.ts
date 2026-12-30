import { CanvasNodeType, type CanvasNodeData, type ConnectionHandle, type Position } from "@/types/canvas";
import { batchReferenceHandleAtY } from "./canvas-batch-table";
import type { BatchScroll } from "./canvas-batch-references";
import { getConnectionTargetAnchor, storyboardHandleAtY } from "./canvas-project-domain";
import { isFrameNode } from "./canvas-frame";
import type { CanvasSpatialIndex } from "./canvas-spatial-index";

export type CanvasConnectionDropTarget = {
    nodeId: string | null;
    handleId?: string;
    anchorRatio?: number;
    snappedPoint?: Position;
    isNearNode: boolean;
    /** 命中了节点但连不上（类型不收、参考数已满、缺少分镜行端口）时是哪个节点，松手时据此提示原因。 */
    rejectedNodeId?: string;
};

function isHiddenNodeByMap(node: CanvasNodeData, nodeById: Map<string, CanvasNodeData>): boolean {
    const batchRootId = node.metadata?.batchRootId;
    if (batchRootId) {
        const root = nodeById.get(batchRootId);
        if (root && !root.metadata?.imageBatchExpanded) return true;
    }
    if (node.parentId) {
        const parent = nodeById.get(node.parentId);
        if (parent && isFrameNode(parent) && parent.metadata?.frame?.collapsed) return true;
    }
    return false;
}

export function resolveCanvasConnectionTarget({
    nodes,
    nodeById: providedNodeById,
    hiddenNodeIds,
    spatialIndex,
    current,
    point,
    radius,
    bodyNodeId,
    scriptScrollTopById,
    batchScrollById,
    canConnect,
}: {
    nodes: CanvasNodeData[];
    nodeById?: Map<string, CanvasNodeData>;
    hiddenNodeIds?: Set<string>;
    spatialIndex?: CanvasSpatialIndex<string>;
    current: ConnectionHandle;
    point: Position;
    radius: number;
    bodyNodeId: string | null;
    scriptScrollTopById: Record<string, number>;
    batchScrollById?: Record<string, BatchScroll>;
    canConnect: (node: CanvasNodeData) => boolean;
}): CanvasConnectionDropTarget {
    const nodeById = providedNodeById || new Map(nodes.map((node) => [node.id, node]));
    const isVisibleCandidate = (node: CanvasNodeData) => {
        if (isFrameNode(node)) return false;
        return hiddenNodeIds ? !hiddenNodeIds.has(node.id) : !isHiddenNodeByMap(node, nodeById);
    };
    const handleFor = (node: CanvasNodeData) =>
        node.type === CanvasNodeType.Script ? storyboardHandleAtY(node, point.y, scriptScrollTopById[node.id] || 0) : node.type === CanvasNodeType.BatchTable ? batchReferenceHandleAtY(node, point.y, radius) : undefined;
    const targetFor = (node: CanvasNodeData, handleId = handleFor(node)): CanvasConnectionDropTarget => {
        const missingHandle = (node.type === CanvasNodeType.Script || node.type === CanvasNodeType.BatchTable) && !handleId;
        const accepted = !missingHandle && canConnect(node);
        return accepted ? { nodeId: node.id, handleId, isNearNode: true } : { nodeId: null, handleId, isNearNode: true, rejectedNodeId: node.id };
    };
    // DOM 命中已经包含置顶、选中层级和卡片变换；不可连接的可见主体也阻止穿透。
    const body = bodyNodeId ? nodeById.get(bodyNodeId) : undefined;
    if (body && isVisibleCandidate(body)) return targetFor(body);

    let candidateList: CanvasNodeData[];
    if (spatialIndex) {
        const queryRadius = radius + 64;
        const nearbyIds = spatialIndex.query({ left: point.x - queryRadius, top: point.y - queryRadius, right: point.x + queryRadius, bottom: point.y + queryRadius });
        candidateList = [];
        for (const id of nearbyIds) {
            const node = nodeById.get(id);
            if (node && isVisibleCandidate(node)) candidateList.push(node);
        }
    } else {
        candidateList = nodes.filter(isVisibleCandidate);
    }

    // 连接策略还要检查整张图的引用与容量，只对吸附圈内的端口由近到远验证。
    // 空间索引按绘制顺序返回，逆序入列配合稳定排序让同距端口优先命中前景。
    const ports: Array<{ node: CanvasNodeData; handleId?: string; anchor: Position; distance: number }> = [];
    for (let index = candidateList.length - 1; index >= 0; index -= 1) {
        const node = candidateList[index];
        const scrollTop = scriptScrollTopById[node.id] || 0;
        const handleId = handleFor(node);
        const anchor = getConnectionTargetAnchor(node, current, handleId, scrollTop, batchScrollById?.[node.id]);
        const distance = Math.hypot(point.x - anchor.x, point.y - anchor.y);
        if (distance <= radius) ports.push({ node, handleId, anchor, distance });
    }
    ports.sort((a, b) => a.distance - b.distance);
    let rejected: CanvasConnectionDropTarget | undefined;
    for (const { node, handleId, anchor } of ports) {
        const target = targetFor(node, handleId);
        if (target.nodeId) return { ...target, snappedPoint: anchor };
        rejected ??= target;
    }
    return rejected ?? { nodeId: null, isNearNode: false };
}
