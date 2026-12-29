import React, { useState } from "react";
import type { CSSProperties, MouseEvent as ReactMouseEvent } from "react";
import { Scissors } from "lucide-react";
import { useTranslation } from "react-i18next";

import { CANVAS_CONNECTION_STROKE_WIDTH, canvasThemes } from "@/lib/canvas-theme";
import { isMobileCanvasEnvironment } from "@/lib/canvas/canvas-device-profile";
import { CANVAS_SCREEN_CONTROL_SCALE } from "@/lib/canvas/canvas-live-viewport";
import { canvasCurvePoint, nearestCanvasCurveParameter, registerCanvasConnectionCurve } from "@/lib/canvas/canvas-connection-selection";
import { useActiveTheme } from "@/stores/canvas/use-canvas-theme-store";
import { STORYBOARD_HEADER_HEIGHT, STORYBOARD_ROW_HEIGHT, storyboardTableHeight } from "@/lib/canvas/canvas-storyboard-layout";
import { batchReferenceHandleY } from "@/lib/canvas/canvas-batch-table";
import { batchCellAnchor, parseBatchCellHandle, type BatchScroll } from "@/lib/canvas/canvas-batch-references";
import type { CanvasConnection, CanvasNodeData, ConnectionHandle, Position } from "@/types/canvas";
import { useCanvasVisualNode } from "./canvas-node-resize-motion";

export const ConnectionPath = React.memo(
    function ConnectionPath({
        connection,
        from: sourceFrom,
        to: sourceTo,
        fromScrollTop = 0,
        toScrollTop = 0,
        fromBatchScroll,
        toBatchScroll,
        active,
        selected = false,
        onCut,
        visualMode = "full",
        hideVisual = false,
        onSelect,
        onContextMenu,
    }: {
        connection: CanvasConnection;
        from: CanvasNodeData;
        to: CanvasNodeData;
        fromScrollTop?: number;
        toScrollTop?: number;
        fromBatchScroll?: BatchScroll;
        toBatchScroll?: BatchScroll;
        active: boolean;
        selected?: boolean;
        onCut?: (connectionId: string) => void;
        visualMode?: "full" | "hover-only" | "bulk";
        hideVisual?: boolean;
        onSelect: () => void;
        onContextMenu?: (event: ReactMouseEvent<SVGPathElement>) => void;
    }) {
        const { t } = useTranslation();
        const theme = canvasThemes[useActiveTheme()];
        const from = useCanvasVisualNode(sourceFrom);
        const to = useCanvasVisualNode(sourceTo);
        const [hovered, setHovered] = useState(false);
        const [cutParameter, setCutParameter] = useState<number | null>(null);
        const curve = canvasConnectionPath(connection, from, to, fromScrollTop, toScrollTop, fromBatchScroll, toBatchScroll);
        const { pathD, startX, startY, endX, endY } = curve;
        const targetCell = batchCellAnchor(to, connection.toHandleId, toBatchScroll);
        const emphasized = active || hovered;
        const showVisual = !hideVisual && (visualMode === "full" || hovered);
        const showEmphasis = !hideVisual && emphasized && (visualMode !== "bulk" || hovered);
        if (!pathD) return null;

        const trackPointer = (event: ReactMouseEvent<SVGGraphicsElement>) => {
            const matrix = event.currentTarget.getScreenCTM();
            if (!matrix) return;
            // 部分浏览器的 getScreenCTM 返回 SVGMatrix，仅支持二维矩阵分量。
            const { a, b, c, d, e, f } = matrix.inverse();
            const pointer = { x: a * event.clientX + c * event.clientY + e, y: b * event.clientX + d * event.clientY + f };
            setCutParameter(nearestCanvasCurveParameter(curve, pointer));
        };
        const scissors = selected && onCut && !hideVisual && cutParameter !== null ? canvasCurvePoint(curve, cutParameter) : null;
        return (
            <g
                onPointerMove={selected && onCut && !hideVisual ? trackPointer : undefined}
                onMouseEnter={() => setHovered(true)}
                onMouseLeave={() => {
                    setHovered(false);
                    setCutParameter(null);
                }}
            >
                {targetCell ? <title>{targetCell.clipped ? t("canvasA.connections.clippedHint", { label: targetCell.label }) : targetCell.label}</title> : null}
                {targetCell?.clipped && !hideVisual && emphasized ? (
                    <text x={endX + 8} y={endY - 8} fill={theme.node.text} fontSize={12} style={{ pointerEvents: "none" }}>
                        {t("canvasA.connections.scrollToView", { label: targetCell.label })}
                    </text>
                ) : null}
                <path
                    ref={(path) => {
                        if (path) registerCanvasConnectionCurve(path, curve);
                    }}
                    data-connection-id={connection.id}
                    d={pathD}
                    stroke="transparent"
                    strokeWidth="16"
                    vectorEffect="non-scaling-stroke"
                    fill="none"
                    style={{ cursor: "pointer", pointerEvents: "stroke" }}
                    onClick={(event) => {
                        event.stopPropagation();
                        if (onCut && !hideVisual) trackPointer(event);
                        onSelect();
                    }}
                    onContextMenu={(event) => {
                        event.preventDefault();
                        event.stopPropagation();
                        onContextMenu?.(event);
                    }}
                />
                {showVisual ? (
                    <path
                        d={pathD}
                        stroke={theme.connection.stroke}
                        strokeWidth={CANVAS_CONNECTION_STROKE_WIDTH}
                        vectorEffect="non-scaling-stroke"
                        strokeOpacity={0.8}
                        fill="none"
                        strokeLinecap="round"
                        strokeLinejoin="round"
                        style={{ pointerEvents: "none" }}
                    />
                ) : null}
                {showVisual ? (
                    <>
                        <circle cx={startX} cy={startY} r={2.5} fill={emphasized ? theme.connection.beam : theme.connection.stroke} fillOpacity={0.8} vectorEffect="non-scaling-stroke" style={{ pointerEvents: "none" }} />
                        <circle cx={endX} cy={endY} r={2.5} fill={emphasized ? theme.connection.beam : theme.connection.stroke} fillOpacity={0.8} vectorEffect="non-scaling-stroke" style={{ pointerEvents: "none" }} />
                    </>
                ) : null}
                {!hideVisual && visualMode === "bulk" && active && !hovered ? <path d={pathD} stroke={theme.connection.beam} strokeWidth={2} vectorEffect="non-scaling-stroke" fill="none" pointerEvents="none" /> : null}
                {showEmphasis ? <CanvasConnectionBeam pathD={pathD} color={theme.connection.beam} /> : null}
                {scissors && onCut ? (
                    <g
                        data-connection-scissors={connection.id}
                        role="button"
                        tabIndex={0}
                        aria-label={t("canvasA.connections.cut")}
                        style={{
                            cursor: "pointer",
                            pointerEvents: "all",
                            transform: `translate(${scissors.x}px, ${scissors.y}px) ${CANVAS_SCREEN_CONTROL_SCALE}`,
                            transformOrigin: "0 0",
                        }}
                        onPointerDown={(event) => event.stopPropagation()}
                        onMouseDown={(event) => event.stopPropagation()}
                        onClick={(event) => {
                            event.stopPropagation();
                            onCut(connection.id);
                        }}
                        onKeyDown={(event) => {
                            if (event.key !== "Enter" && event.key !== " ") return;
                            event.stopPropagation();
                            event.preventDefault();
                            onCut(connection.id);
                        }}
                    >
                        <title>{t("canvasA.connections.cut")}</title>
                        <circle r={12} fill={theme.node.panel} stroke={theme.connection.beam} strokeWidth={1.2} />
                        <Scissors x={-7} y={-7} size={14} color={theme.node.text} pointerEvents="none" />
                    </g>
                ) : null}
            </g>
        );
    },
    (previous, next) =>
        previous.connection === next.connection &&
        previous.from === next.from &&
        previous.to === next.to &&
        previous.active === next.active &&
        previous.selected === next.selected &&
        previous.onCut === next.onCut &&
        previous.visualMode === next.visualMode &&
        previous.hideVisual === next.hideVisual &&
        previous.fromScrollTop === next.fromScrollTop &&
        previous.toScrollTop === next.toScrollTop &&
        previous.fromBatchScroll?.top === next.fromBatchScroll?.top &&
        previous.fromBatchScroll?.left === next.fromBatchScroll?.left &&
        previous.toBatchScroll?.top === next.toBatchScroll?.top &&
        previous.toBatchScroll?.left === next.toBatchScroll?.left,
);

const BEAM_LAYERS = [0.35, 0.6, 0.9, 1.2, CANVAS_CONNECTION_STROKE_WIDTH, 1.65, 1.9, 2.1].map((width, index) => ({
    length: 36 - index * 4,
    offset: -index * 4,
    width,
    opacity: 0.14 + index * 0.07,
}));

export function CanvasConnectionBeam({ pathD, color }: { pathD: string; color: string }) {
    if (isMobileCanvasEnvironment()) return null;
    // 前缘对齐，靠近头部的短层逐渐加宽、加深，形成圆头细尾的水滴轮廓。
    // 各层都沿原曲线行进，转弯时尾部自然贴线，底线宽度不受影响。
    // 统一周期为路径的三分之一，循环无跳帧；动画由 CSS 驱动，不逐帧更新 React。
    return (
        <g data-connection-beam aria-hidden="true" style={{ pointerEvents: "none" }}>
            {BEAM_LAYERS.map(({ length, offset, width, opacity }) => (
                <path
                    key={length}
                    className="canvas-connection-comet"
                    d={pathD}
                    pathLength={300}
                    stroke={color}
                    strokeWidth={width}
                    strokeOpacity={opacity}
                    strokeDasharray={`${length} ${100 - length}`}
                    strokeDashoffset={offset}
                    strokeLinecap="round"
                    fill="none"
                    style={{ "--canvas-beam-offset": `${offset}px`, strokeWidth: `calc(${width}px / var(--canvas-committed-scale, 1))` } as CSSProperties}
                />
            ))}
        </g>
    );
}

export function canvasConnectionPath(connection: CanvasConnection, from: CanvasNodeData, to: CanvasNodeData, fromScrollTop = 0, toScrollTop = 0, fromBatchScroll?: BatchScroll, toBatchScroll?: BatchScroll) {
    const fromCell = batchCellAnchor(from, connection.fromHandleId, fromBatchScroll);
    const toCell = batchCellAnchor(to, connection.toHandleId, toBatchScroll);
    if ((parseBatchCellHandle(connection.fromHandleId) && !fromCell) || (parseBatchCellHandle(connection.toHandleId) && !toCell)) return { pathD: "", startX: 0, startY: 0, endX: 0, endY: 0, controlOffset: 0 };
    const startX = fromCell?.x ?? from.position.x + from.width;
    const startY = fromCell?.y ?? connectionHandleY(from, connection.fromHandleId, fromScrollTop);
    const endX = toCell?.x ?? to.position.x;
    const endY = toCell?.y ?? connectionHandleY(to, connection.toHandleId, toScrollTop);
    const controlOffset = connectionCurveControlOffset(startX, endX);
    return { pathD: `M ${startX} ${startY} C ${startX + controlOffset} ${startY}, ${endX - controlOffset} ${endY}, ${endX} ${endY}`, startX, startY, endX, endY, controlOffset };
}

function connectionCurveControlOffset(startX: number, endX: number) {
    const distance = Math.abs(endX - startX);
    const direction = endX < startX ? -1 : 1;
    return direction * Math.max(distance * 0.5, 50);
}

export function activeConnectionPath(node: CanvasNodeData | undefined, handle: ConnectionHandle, mouseWorld: Position, nodeScrollTop = 0, nodeBatchScroll?: BatchScroll) {
    if (!node) return "";
    const nodeCell = batchCellAnchor(node, handle.handleId, nodeBatchScroll);
    if (parseBatchCellHandle(handle.handleId) && !nodeCell) return "";
    const startX = handle.handleType === "source" ? node.position.x + node.width : mouseWorld.x;
    const startY = handle.handleType === "source" ? connectionHandleY(node, handle.handleId, nodeScrollTop) : mouseWorld.y;
    const endX = handle.handleType === "source" ? mouseWorld.x : (nodeCell?.x ?? node.position.x);
    const endY = handle.handleType === "source" ? mouseWorld.y : (nodeCell?.y ?? connectionHandleY(node, handle.handleId, nodeScrollTop));
    // 悬停目标由卡片反馈；松手前的自由端始终跟随指针。
    const controlOffset = connectionCurveControlOffset(startX, endX);
    return `M ${startX} ${startY} C ${startX + controlOffset} ${startY}, ${endX - controlOffset} ${endY}, ${endX} ${endY}`;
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
