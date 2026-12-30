import type { CanvasConnection, CanvasNodeData } from "@/types/canvas";
import { batchCellAnchor, parseBatchCellHandle, type BatchScroll } from "./canvas-batch-references";
import { batchReferenceHandleY } from "./canvas-batch-table";
import { STORYBOARD_HEADER_HEIGHT, STORYBOARD_ROW_HEIGHT, storyboardTableHeight } from "./canvas-storyboard-layout";

export const MIN_CONNECTION_CONTROL_OFFSET = 50;

export function canvasConnectionCurve(connection: CanvasConnection, from: CanvasNodeData, to: CanvasNodeData, fromScrollTop = 0, toScrollTop = 0, fromBatchScroll?: BatchScroll, toBatchScroll?: BatchScroll) {
    const fromCell = batchCellAnchor(from, connection.fromHandleId, fromBatchScroll);
    const toCell = batchCellAnchor(to, connection.toHandleId, toBatchScroll);
    if ((parseBatchCellHandle(connection.fromHandleId) && !fromCell) || (parseBatchCellHandle(connection.toHandleId) && !toCell)) return null;
    const startX = fromCell?.x ?? from.position.x + from.width;
    const startY = fromCell?.y ?? connectionHandleY(from, connection.fromHandleId, fromScrollTop);
    const endX = toCell?.x ?? to.position.x;
    const endY = toCell?.y ?? connectionHandleY(to, connection.toHandleId, toScrollTop);
    const controlOffset = connectionCurveControlOffset(startX, endX);
    return { startX, startY, endX, endY, controlOffset };
}

export function connectionCurveControlOffset(startX: number, endX: number) {
    const distance = Math.abs(endX - startX);
    const direction = endX < startX ? -1 : 1;
    return direction * Math.max(distance * 0.5, MIN_CONNECTION_CONTROL_OFFSET);
}

/**
 * 连线在节点上的接入 Y。
 *
 * 单端口的一侧（左右各一个出入口，除分镜脚本外都是）**永远取边的正中**：
 * 之前按鼠标落点比例取 Y，多条线接同一个端口就会沿着边散开，视觉上像节点有很多端口。
 * 真正的多端口只存在于分镜脚本的 `row:` 句柄；普通节点始终连接到边缘
 * 垂直中心，避免同一个节点因鼠标落点产生漂移的“伪端口”。
 */
export function connectionHandleY(node: CanvasNodeData, handleId?: string, scrollTop = 0) {
    const batchY = batchReferenceHandleY(node, handleId);
    if (batchY !== undefined) return batchY;
    if (handleId === "storyboard:context") return node.position.y + node.height - (node.metadata?.storyboardComposerHeight || 104) / 2;
    if (!handleId?.startsWith("row:")) return node.position.y + node.height / 2;
    const rowId = handleId.slice(4);
    const index = (node.metadata?.storyboard?.rows || []).findIndex((row) => row.id === rowId);
    if (index < 0) return node.position.y + node.height / 2;
    const tableHeight = storyboardTableHeight(node.height, node.metadata?.storyboardComposerHeight);
    const localY = Math.min(Math.max(index * STORYBOARD_ROW_HEIGHT + STORYBOARD_ROW_HEIGHT / 2 - scrollTop, 4), tableHeight - 4);
    return node.position.y + STORYBOARD_HEADER_HEIGHT + localY;
}
