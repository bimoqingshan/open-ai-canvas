import { useCallback, useEffect, useRef, useState, type Dispatch, type MouseEvent as ReactMouseEvent, type PointerEvent as ReactPointerEvent, type RefObject, type SetStateAction } from "react";

import { applyCanvasNodeDragPreview, applyCanvasNodeSelectionPreview, applyCanvasSelectionPreview } from "@/lib/canvas/canvas-live-viewport";
import { snapCanvasNodeDragOffset } from "@/lib/canvas/canvas-grid-snap";
import { applyCanvasEdgeSelectionPreview } from "@/lib/canvas/canvas-connection-selection";
import { calculateNodeAlignment, createNodeAlignmentContext, sameStringSet, type NodeAlignmentContext } from "@/lib/canvas/canvas-project-domain";
import { applyFrameDrop, buildCanvasFrameDropIndex, findFrameDropTargetFromIndex, isFrameNode } from "@/lib/canvas/canvas-frame";
import { applyCanvasSelectionStrategy, createCanvasSelectionBounds, createCanvasSelectionSpatialIndexCache, resolveCanvasSelectionPreviewDelta, resolveCanvasSelectionStrategy } from "@/lib/canvas/canvas-selection";
import type { CanvasSpatialBounds } from "@/lib/canvas/canvas-spatial-index";
import type { CanvasNodeData, Position, SelectionBox, ViewportTransform } from "@/types/canvas";

import { useCanvasEdgePan, type CanvasEdgePanViewport } from "./use-canvas-edge-pan";

type UseCanvasSelectionControllerOptions = {
    edgePanViewport?: CanvasEdgePanViewport;
    containerRef: RefObject<HTMLDivElement | null>;
    nodesRef: { current: CanvasNodeData[] };
    viewportRef: { current: ViewportTransform };
    selectedNodeIdsRef: { current: Set<string> };
    historyPausedRef: { current: boolean };
    screenToCanvas: (clientX: number, clientY: number) => Position;
    setNodes: Dispatch<SetStateAction<CanvasNodeData[]>>;
    setSelectedNodeIds: Dispatch<SetStateAction<Set<string>>>;
    setSelectedConnectionId: Dispatch<SetStateAction<string | null>>;
    edgeSelection?: {
        selectedIds: ReadonlySet<string>;
        query: (bounds: CanvasSpatialBounds) => Set<string>;
        commit: (ids: Set<string>) => void;
    };
    cancelPendingConnectionCreate: () => void;
    onCanvasSelectionStart: () => void;
    onNodeInteractionStart: (selectionModifier: boolean) => void;
    onNodeBringToFront?: (nodeId: string) => void;
    onNodeClick: (node: CanvasNodeData) => void;
    onNodeDragEnd?: (nodeId: string) => void;
    onDragGestureEnd?: () => void;
    onBatchConnectionTarget?: (event: ReactMouseEvent | ReactPointerEvent, nodeId: string) => boolean;
    onLinkedFolderDrop?: (folder: CanvasNodeData, nodes: CanvasNodeData[]) => void;
    onDeselect: () => void;
    snapToGrid?: boolean;
    gridSize?: number;
};

type DragState = {
    source: CanvasNodeData[];
    protectedIds: Set<string>;
    isDraggingNode: boolean;
    hasMoved: boolean;
    historyWasPaused: boolean;
    openPanelOnClick: boolean;
    startX: number;
    startY: number;
    startWorld: Position;
    draggedNodeIds: string[];
    draggedRenderNodeIds: string[];
    draggedRenderNodeIdSet: Set<string>;
    initialSelectedNodes: Array<{ id: string; x: number; y: number }>;
};

type SelectionGestureState = { phase: "idle" } | { phase: "pending" | "selecting"; initialSelection: Set<string>; initialEdges?: ReadonlySet<string>; selection: SelectionBox };

type GesturePointer = {
    id: number | null;
    type: string;
    owner: Element;
    clientX: number;
    clientY: number;
};

function ownsPointer(pointer: GesturePointer, event: PointerEvent | MouseEvent) {
    if ("pointerId" in event) return pointer.id === null ? event.pointerType === "mouse" : event.pointerId === pointer.id;
    // 多键按下时 pointerup 只在最后一键松开时触发，左键先松开要用 mouseup 结算。
    return pointer.type === "mouse" && (pointer.id === null || (event.type === "mouseup" && event.buttons !== 0));
}

const EMPTY_DRAG_STATE: DragState = {
    source: [],
    protectedIds: new Set(),
    isDraggingNode: false,
    hasMoved: false,
    historyWasPaused: false,
    openPanelOnClick: true,
    startX: 0,
    startY: 0,
    startWorld: { x: 0, y: 0 },
    draggedNodeIds: [],
    draggedRenderNodeIds: [],
    draggedRenderNodeIdSet: new Set(),
    initialSelectedNodes: [],
};

function sameDragGeometry(previous: CanvasNodeData, next: CanvasNodeData) {
    return (
        previous.type === next.type &&
        previous.position.x === next.position.x &&
        previous.position.y === next.position.y &&
        previous.width === next.width &&
        previous.height === next.height &&
        previous.parentId === next.parentId &&
        previous.metadata?.batchRootId === next.metadata?.batchRootId &&
        Boolean(previous.metadata?.frame?.collapsed) === Boolean(next.metadata?.frame?.collapsed) &&
        Boolean(previous.metadata?.folder) === Boolean(next.metadata?.folder) &&
        previous.metadata?.folder?.assetFolderId === next.metadata?.folder?.assetFolderId &&
        Boolean(previous.metadata?.imageBatchExpanded) === Boolean(next.metadata?.imageBatchExpanded)
    );
}

// 移动对象及其所属组的几何、锁定和成员关系不可变。其他节点只影响吸附和落组候选。
function checkDragChanges(drag: DragState, nodes: CanvasNodeData[]) {
    // 常见的任务进度更新不改变节点顺序，不为每次更新构建整图 Map 或重排吸附线。
    const reordered = nodes.length !== drag.source.length || nodes.some((node, index) => node.id !== drag.source[index].id);
    const previous = reordered ? new Map(drag.source.map((node) => [node.id, node])) : null;
    let refresh = reordered;
    for (let index = 0; index < nodes.length; index++) {
        const node = nodes[index];
        const old = previous ? previous.get(node.id) : drag.source[index];
        previous?.delete(node.id);
        if (old === node) continue;
        const geometryChanged = !old || !sameDragGeometry(old, node);
        if (drag.protectedIds.has(node.id)) {
            if (!old || geometryChanged || Boolean(old.metadata?.locked) !== Boolean(node.metadata?.locked)) return "cancel";
            const before = old.metadata?.batchChildIds ?? [];
            const after = node.metadata?.batchChildIds ?? [];
            if (before.length !== after.length || before.some((id, i) => after[i] !== id)) return "cancel";
        } else if ((node.parentId && drag.draggedRenderNodeIdSet.has(node.parentId)) || (node.metadata?.batchRootId && drag.draggedRenderNodeIdSet.has(node.metadata.batchRootId))) {
            return "cancel";
        }
        if (geometryChanged) refresh = true;
    }
    if (previous) for (const id of previous.keys()) if (drag.protectedIds.has(id)) return "cancel";
    return refresh ? "refresh" : "unchanged";
}

export function useCanvasSelectionController({
    containerRef,
    edgePanViewport,
    nodesRef,
    viewportRef,
    selectedNodeIdsRef,
    historyPausedRef,
    screenToCanvas,
    setNodes,
    setSelectedNodeIds,
    setSelectedConnectionId,
    edgeSelection,
    cancelPendingConnectionCreate,
    onCanvasSelectionStart,
    onNodeInteractionStart,
    onNodeBringToFront,
    onNodeClick,
    onNodeDragEnd,
    onDragGestureEnd,
    onBatchConnectionTarget,
    onLinkedFolderDrop,
    onDeselect,
    snapToGrid = false,
    gridSize = 24,
}: UseCanvasSelectionControllerOptions) {
    const alignmentContextRef = useRef<NodeAlignmentContext | null>(null);
    const lastFrameDropCheckRef = useRef(0);
    const selectionBoundsElementRef = useRef<HTMLDivElement>(null);
    const selectionSpatialIndexCacheRef = useRef(createCanvasSelectionSpatialIndexCache());
    const selectionGestureRef = useRef<SelectionGestureState>({ phase: "idle" });
    const selectedConnectionIds = edgeSelection?.selectedIds;
    const nodeDraggingRef = useRef(false);
    const dragRef = useRef<DragState>({ ...EMPTY_DRAG_STATE });
    const gesturePointerRef = useRef<GesturePointer | null>(null);
    const pendingPointerRef = useRef<PointerEvent | null>(null);
    const frameDropIndexRef = useRef(buildCanvasFrameDropIndex([]));
    const draggedNodesRef = useRef<CanvasNodeData[]>([]);
    const [selectionBox, setSelectionBox] = useState<SelectionBox | null>(null);
    const [frameDropTargetId, setFrameDropTargetId] = useState<string | null>(null);
    const [isNodeDragging, setIsNodeDragging] = useState(false);
    const [dragPreview, setDragPreview] = useState<{ x: number; y: number; nodeIds: Set<string> } | null>(null);

    const refreshDrag = useCallback(() => {
        const drag = dragRef.current;
        const nodes = nodesRef.current;
        if (drag.source === nodes) return true;
        const change = checkDragChanges(drag, nodes);
        if (change === "cancel") return false;
        drag.source = nodes;
        draggedNodesRef.current = nodes.filter((node) => drag.draggedRenderNodeIdSet.has(node.id));
        if (change === "refresh") {
            frameDropIndexRef.current = buildCanvasFrameDropIndex(nodes);
            alignmentContextRef.current = createNodeAlignmentContext(nodes, drag.initialSelectedNodes);
            lastFrameDropCheckRef.current = -Infinity;
        }
        return true;
    }, [nodesRef]);

    const { scheduleMove, finishEdgePan } = useCanvasEdgePan<MouseEvent | PointerEvent>({
        viewport: edgePanViewport,
        canPan: () => dragRef.current.hasMoved || selectionGestureRef.current.phase === "selecting",
        onMove: (sample) => {
            if (!dragRef.current.isDraggingNode) {
                updateSelectionPreview(screenToCanvas(sample.clientX, sample.clientY), false);
                return;
            }
            if (!refreshDrag()) {
                finishNodeDrag(undefined, undefined, true);
                return;
            }
            // 拖动中缩放不能重新缩放已走过的屏幕位移；抓取点始终以画布坐标为基准。
            const world = screenToCanvas(sample.clientX, sample.clientY);
            const offset = { x: world.x - dragRef.current.startWorld.x, y: world.y - dragRef.current.startWorld.y };
            const aligned = calculateNodeAlignment(alignmentContextRef.current, offset, 7 / viewportRef.current.k);
            const latest = snapCanvasNodeDragOffset(aligned.offset, dragRef.current.initialSelectedNodes[0], gridSize, snapToGrid);
            const now = performance.now();
            if (now - lastFrameDropCheckRef.current >= 100) {
                lastFrameDropCheckRef.current = now;
                const draggedNodeIds = new Set(dragRef.current.draggedNodeIds);
                setFrameDropTargetId(findFrameDropTargetFromIndex(frameDropIndexRef.current, draggedNodesRef.current, draggedNodeIds, latest));
            }
            // 网格吸附可能再次移动节点，只保留最终位置仍然命中的辅助线。
            const guides = {
                vertical: latest.x === aligned.offset.x ? aligned.guides.vertical : undefined,
                horizontal: latest.y === aligned.offset.y ? aligned.guides.horizontal : undefined,
            };
            applyCanvasNodeDragPreview(containerRef.current, { ...latest, nodeIds: dragRef.current.draggedRenderNodeIdSet, guides }, selectionBoundsElementRef.current);
        },
    });

    const releaseGesturePointer = useCallback(() => {
        const pointer = gesturePointerRef.current;
        // 先清除归属，主动释放触发的 lostpointercapture 不能再次结算。
        gesturePointerRef.current = null;
        if (pointer && pointer.id !== null && pointer.owner.hasPointerCapture(pointer.id)) pointer.owner.releasePointerCapture(pointer.id);
    }, []);

    const resetSelectionBox = useCallback(() => {
        if (selectionGestureRef.current.phase !== "idle") {
            releaseGesturePointer();
            finishEdgePan();
        }
        applyCanvasEdgeSelectionPreview(containerRef.current, null);
        selectionGestureRef.current = { phase: "idle" };
        applyCanvasNodeSelectionPreview(containerRef.current, null);
        setSelectionBox(null);
    }, [containerRef, finishEdgePan, releaseGesturePointer]);

    const cancelSelectionBox = useCallback(() => {
        const gesture = selectionGestureRef.current;
        const initialSelection = gesture.phase === "selecting" ? gesture.initialSelection : null;
        resetSelectionBox();
        if (!initialSelection) return;
        const restoredSelection = new Set(initialSelection);
        if (sameStringSet(restoredSelection, selectedNodeIdsRef.current)) return;
        selectedNodeIdsRef.current = restoredSelection;
        setSelectedNodeIds(restoredSelection);
    }, [resetSelectionBox, selectedNodeIdsRef, setSelectedNodeIds]);

    const deselectCanvas = useCallback(() => {
        cancelPendingConnectionCreate();
        cancelSelectionBox();
        const emptySelection = new Set<string>();
        selectedNodeIdsRef.current = emptySelection;
        setSelectedNodeIds(emptySelection);
        setSelectedConnectionId(null);
        onDeselect();
    }, [cancelPendingConnectionCreate, cancelSelectionBox, onDeselect, selectedNodeIdsRef, setSelectedConnectionId, setSelectedNodeIds]);

    const handleCanvasMouseDown = useCallback(
        (event: ReactPointerEvent<HTMLDivElement>) => {
            if (gesturePointerRef.current || event.button !== 0 || !event.isPrimary) return;
            pendingPointerRef.current = null;
            gesturePointerRef.current = { id: event.pointerId, type: event.pointerType, owner: event.currentTarget, clientX: event.clientX, clientY: event.clientY };
            cancelPendingConnectionCreate();
            onCanvasSelectionStart();
            // 视口阻止了按下时的默认聚焦。点回空白处后，Tab 等快捷键应交还画布。
            event.currentTarget.closest<HTMLElement>("main#canvas-main")?.focus({ preventScroll: true });
            const world = screenToCanvas(event.clientX, event.clientY);
            const strategy = resolveCanvasSelectionStrategy(event);
            const initialSelection = new Set(selectedNodeIdsRef.current);
            const nextSelectionBox: SelectionBox = {
                startWorldX: world.x,
                startWorldY: world.y,
                currentWorldX: world.x,
                currentWorldY: world.y,
                strategy,
                initialSelectedNodeIds: Array.from(initialSelection),
            };
            selectionGestureRef.current = { phase: "pending", initialSelection, initialEdges: selectedConnectionIds, selection: nextSelectionBox };
            selectionSpatialIndexCacheRef.current.get(nodesRef.current);
            if (!selectedConnectionIds) setSelectedConnectionId(null);
        },
        [cancelPendingConnectionCreate, nodesRef, onCanvasSelectionStart, screenToCanvas, selectedConnectionIds, selectedNodeIdsRef, setSelectedConnectionId],
    );

    const handleNodeMouseDown = useCallback(
        (event: ReactMouseEvent | ReactPointerEvent, nodeId: string) => {
            event.stopPropagation();
            if (gesturePointerRef.current || event.button !== 0) return;
            if ("isPrimary" in event && !event.isPrimary) return;
            // 下拉菜单、弹层等经 React Portal 渲染，事件沿组件树冒泡到节点外壳，但 DOM 不在节点内。
            // 不能把它当成节点拖动：拖动预览会改写样式并让锚定弹层提前关闭，菜单项点击随之失效。
            if (event.target instanceof Node && event.currentTarget instanceof Node && !event.currentTarget.contains(event.target)) return;
            // 子组件的 pointerdown 停止冒泡不会阻止随后独立派发的 mousedown。
            // 编辑、控件操作和表内滚动均不能启动节点选择/拖动，也不能暂停历史记录。
            if (event.target instanceof Element && event.target.closest('input, textarea, select, button, a[href], [contenteditable]:not([contenteditable="false"]), [role="textbox"], [data-canvas-no-drag]')) return;
            if (onBatchConnectionTarget?.(event, nodeId)) return;
            // Paint order is session-local UI state. Update it once at the start
            // of a real node interaction so dragging also survives deselection.
            onNodeBringToFront?.(nodeId);
            setSelectedConnectionId(null);
            const currentNodes = nodesRef.current;
            const nextSelected = new Set(selectedNodeIdsRef.current);
            const isSubtractClick = event.altKey;
            const isMultiSelectClick = !isSubtractClick && (event.shiftKey || event.metaKey || event.ctrlKey);
            const isSelectionModifier = isSubtractClick || isMultiSelectClick;
            onNodeInteractionStart(isSelectionModifier);

            if (isSubtractClick) nextSelected.delete(nodeId);
            else if (isMultiSelectClick) {
                if (nextSelected.has(nodeId)) nextSelected.delete(nodeId);
                else nextSelected.add(nodeId);
            } else if (!nextSelected.has(nodeId)) {
                nextSelected.clear();
                nextSelected.add(nodeId);
            }

            selectedNodeIdsRef.current = nextSelected;
            setSelectedNodeIds(nextSelected);
            if (isSelectionModifier && !nextSelected.has(nodeId)) {
                dragRef.current = { ...EMPTY_DRAG_STATE, openPanelOnClick: false };
                return;
            }

            const clickedNode = currentNodes.find((node) => node.id === nodeId);
            if (clickedNode?.metadata?.locked) {
                dragRef.current = { ...EMPTY_DRAG_STATE };
                onNodeClick(clickedNode);
                return;
            }

            const frameChildIdsByParent = new Map<string, string[]>();
            for (const node of currentNodes) {
                if (!node.parentId) continue;
                const list = frameChildIdsByParent.get(node.parentId);
                if (list) list.push(node.id);
                else frameChildIdsByParent.set(node.parentId, [node.id]);
            }
            const draggedNodeIds = currentNodes.filter((node) => nextSelected.has(node.id) && !node.metadata?.locked && !(node.parentId && nextSelected.has(node.parentId))).map((node) => node.id);
            const dragIds = new Set(nextSelected);
            currentNodes.forEach((node) => {
                if (nextSelected.has(node.id)) node.metadata?.batchChildIds?.forEach((childId) => dragIds.add(childId));
                if (nextSelected.has(node.id) && isFrameNode(node)) frameChildIdsByParent.get(node.id)?.forEach((childId) => dragIds.add(childId));
            });
            currentNodes.forEach((node) => {
                if (dragIds.has(node.id)) node.metadata?.batchChildIds?.forEach((childId) => dragIds.add(childId));
            });
            const initialSelectedNodes = currentNodes.filter((node) => dragIds.has(node.id) && !node.metadata?.locked).map((node) => ({ id: node.id, x: node.position.x, y: node.position.y }));
            if (!initialSelectedNodes.length) return;

            // 鼠标和笔通过节点的 mousedown 进入，取回同一次按下的 pointerId。
            const pointer = "pointerId" in event ? event : pendingPointerRef.current?.target === event.target ? pendingPointerRef.current : null;
            pendingPointerRef.current = null;
            gesturePointerRef.current = { id: pointer?.pointerId ?? null, type: pointer?.pointerType || "mouse", owner: event.currentTarget, clientX: event.clientX, clientY: event.clientY };
            if (pointer?.pointerType === "touch") {
                event.preventDefault();
                event.currentTarget.setPointerCapture(pointer.pointerId);
            }

            frameDropIndexRef.current = buildCanvasFrameDropIndex(currentNodes);
            draggedNodesRef.current = currentNodes.filter((node) => dragIds.has(node.id) && !node.metadata?.locked);
            const draggedRenderNodeIds = initialSelectedNodes.map((item) => item.id);
            const draggedRenderNodeIdSet = new Set(draggedRenderNodeIds);
            const protectedIds = new Set(dragIds);
            for (const node of draggedNodesRef.current) {
                if (node.parentId) protectedIds.add(node.parentId);
                if (node.metadata?.batchRootId) protectedIds.add(node.metadata.batchRootId);
            }
            dragRef.current = {
                source: currentNodes,
                protectedIds,
                isDraggingNode: true,
                hasMoved: false,
                historyWasPaused: historyPausedRef.current,
                openPanelOnClick: !isMultiSelectClick,
                startX: event.clientX,
                startY: event.clientY,
                startWorld: screenToCanvas(event.clientX, event.clientY),
                draggedNodeIds,
                draggedRenderNodeIds,
                draggedRenderNodeIdSet,
                initialSelectedNodes,
            };
            alignmentContextRef.current = null;
            lastFrameDropCheckRef.current = 0;
        },
        [historyPausedRef, nodesRef, onBatchConnectionTarget, onNodeBringToFront, onNodeClick, onNodeInteractionStart, screenToCanvas, selectedNodeIdsRef, setSelectedConnectionId, setSelectedNodeIds],
    );

    const finishNodeDrag = useCallback(
        (clientX?: number, clientY?: number, cancelled = false) => {
            if (!dragRef.current.isDraggingNode) return;
            cancelled = cancelled || !refreshDrag();
            releaseGesturePointer();
            finishEdgePan();
            const shouldOpenPanelOnClick = dragRef.current.openPanelOnClick;
            const hasMoved = dragRef.current.hasMoved;
            const wasClick = !cancelled && shouldOpenPanelOnClick && !hasMoved && dragRef.current.draggedNodeIds.length === 1;
            const clickedNodeId = dragRef.current.draggedNodeIds[0];
            const currentViewport = viewportRef.current;
            const world = clientX == null || clientY == null ? dragRef.current.startWorld : screenToCanvas(clientX, clientY);
            const rawOffset = { x: world.x - dragRef.current.startWorld.x, y: world.y - dragRef.current.startWorld.y };
            const initialPositions = dragRef.current.initialSelectedNodes;
            const initialById = new Map(initialPositions.map((item) => [item.id, item]));
            const alignedOffset = alignmentContextRef.current ? calculateNodeAlignment(alignmentContextRef.current, rawOffset, 7 / currentViewport.k).offset : rawOffset;
            const { x: dx, y: dy } = snapCanvasNodeDragOffset(alignedOffset, initialPositions[0], gridSize, snapToGrid);

            if (hasMoved) {
                historyPausedRef.current = dragRef.current.historyWasPaused;
                nodeDraggingRef.current = false;
                setIsNodeDragging(false);
                setDragPreview(null);
                applyCanvasNodeDragPreview(containerRef.current, null);
            }
            if (!cancelled && hasMoved) {
                const draggedNodeIds = new Set(dragRef.current.draggedNodeIds);
                const positioned =
                    clientX == null || clientY == null
                        ? nodesRef.current
                        : nodesRef.current.map((node) => {
                              const initial = initialById.get(node.id);
                              return initial ? { ...node, position: { x: initial.x + dx, y: initial.y + dy } } : node;
                          });
                const targetId = findFrameDropTargetFromIndex(frameDropIndexRef.current, draggedNodesRef.current, draggedNodeIds, { x: dx, y: dy });
                const target = targetId ? positioned.find((node) => node.id === targetId) : undefined;
                const linkedFolder = target?.metadata?.folder?.assetFolderId ? target : undefined;
                // 素材库文件夹只建立归档关系，不把画布节点变成其本地子节点。
                setNodes(linkedFolder ? positioned : applyFrameDrop(positioned, draggedNodeIds, targetId));
                if (linkedFolder)
                    onLinkedFolderDrop?.(
                        linkedFolder,
                        positioned.filter((node) => draggedNodeIds.has(node.id)),
                    );
                if (clickedNodeId) onNodeDragEnd?.(clickedNodeId);
            }
            setFrameDropTargetId(null);
            alignmentContextRef.current = null;
            draggedNodesRef.current = [];
            dragRef.current = { ...EMPTY_DRAG_STATE };
            onDragGestureEnd?.();
            if (wasClick && clickedNodeId) {
                const clickedNode = nodesRef.current.find((node) => node.id === clickedNodeId);
                if (clickedNode) onNodeClick(clickedNode);
            }
        },
        [finishEdgePan, gridSize, historyPausedRef, nodesRef, onDragGestureEnd, onLinkedFolderDrop, onNodeClick, onNodeDragEnd, refreshDrag, releaseGesturePointer, screenToCanvas, setNodes, snapToGrid, viewportRef],
    );

    const handleNodeDragMove = useCallback(
        (event: MouseEvent | PointerEvent, pointer: GesturePointer) => {
            if (!dragRef.current.hasMoved && (Math.abs(event.clientX - dragRef.current.startX) > 3 || Math.abs(event.clientY - dragRef.current.startY) > 3)) {
                const host = containerRef.current;
                if (host && pointer.type === "mouse" && pointer.id !== null) {
                    host.setPointerCapture(pointer.id);
                    pointer.owner = host;
                }
                dragRef.current.hasMoved = true;
                historyPausedRef.current = true;
                nodeDraggingRef.current = true;
                setIsNodeDragging(true);
                const preview = { x: 0, y: 0, nodeIds: dragRef.current.draggedRenderNodeIdSet };
                setDragPreview(preview);
                applyCanvasNodeDragPreview(containerRef.current, preview, selectionBoundsElementRef.current);
                alignmentContextRef.current = createNodeAlignmentContext(nodesRef.current, dragRef.current.initialSelectedNodes);
            }
            // 点击时指针常有 1~3px 抖动；未越过拖动阈值前不预览位移，否则对齐吸附会把节点
            // 临时拉偏最多 7px，松手判定为点击后又弹回原位，表现为“点一下左右抖动”。
            if (!dragRef.current.hasMoved) return;
            scheduleMove(event);
        },
        [containerRef, historyPausedRef, nodesRef, scheduleMove],
    );

    const updateSelectionPreview = useCallback(
        (world: Position, commit: boolean) => {
            const gesture = selectionGestureRef.current;
            if (gesture.phase === "idle") return false;
            const { startWorldX, startWorldY } = gesture.selection;
            if (gesture.phase === "pending") {
                const threshold = 4 / viewportRef.current.k;
                if (Math.hypot(world.x - startWorldX, world.y - startWorldY) < threshold) return false;
            }
            const selection = { ...gesture.selection, currentWorldX: world.x, currentWorldY: world.y };
            selectionGestureRef.current = { ...gesture, phase: "selecting", selection };
            // 仅在开始框选时触发 React 更新，移动时直接预览，松手再提交。
            if (gesture.phase === "pending") setSelectionBox(selection);
            applyCanvasSelectionPreview(containerRef.current, selection);
            const bounds = createCanvasSelectionBounds(startWorldX, startWorldY, world.x, world.y);
            const hits = selectionSpatialIndexCacheRef.current.get(nodesRef.current).query(bounds);
            const hitNodeIds = new Set(hits.map((node) => node.id));
            applyCanvasNodeSelectionPreview(containerRef.current, resolveCanvasSelectionPreviewDelta(gesture.initialSelection, hitNodeIds, selection.strategy));
            if (edgeSelection && gesture.initialEdges) {
                const selectingNodes = hitNodeIds.size || (selection.strategy !== "replace" && gesture.initialSelection.size);
                const edgeBounds = { ...bounds, right: Math.max(bounds.right, bounds.left + 0.01), bottom: Math.max(bounds.bottom, bounds.top + 0.01) };
                const edges = selectingNodes ? new Set<string>() : applyCanvasSelectionStrategy(gesture.initialEdges, edgeSelection.query(edgeBounds), selection.strategy);
                if (commit) edgeSelection.commit(edges);
                else applyCanvasEdgeSelectionPreview(containerRef.current, edges);
            }
            if (!commit) return true;
            const nextSelected = applyCanvasSelectionStrategy(gesture.initialSelection, hitNodeIds, selection.strategy);
            if (!sameStringSet(nextSelected, selectedNodeIdsRef.current)) {
                selectedNodeIdsRef.current = nextSelected;
                setSelectedNodeIds(nextSelected);
            }
            return true;
        },
        [containerRef, edgeSelection, nodesRef, selectedNodeIdsRef, setSelectedNodeIds, viewportRef],
    );

    const handlePointerMove = useCallback(
        (event: MouseEvent | PointerEvent, pointer: GesturePointer) => {
            pointer.clientX = event.clientX;
            pointer.clientY = event.clientY;
            if (dragRef.current.isDraggingNode) {
                handleNodeDragMove(event, pointer);
                return;
            }
            if (selectionGestureRef.current.phase !== "idle") scheduleMove(event);
        },
        [handleNodeDragMove, scheduleMove],
    );

    const finishSelection = useCallback(
        (clientX: number, clientY: number) => {
            const gesture = selectionGestureRef.current;
            const hadPendingSelection = gesture.phase !== "idle";
            const strategy = gesture.phase === "idle" ? null : gesture.selection.strategy;
            const wasSelection = hadPendingSelection && updateSelectionPreview(screenToCanvas(clientX, clientY), true);
            resetSelectionBox();
            if (hadPendingSelection && !wasSelection && strategy === "replace") deselectCanvas();
        },
        [deselectCanvas, resetSelectionBox, screenToCanvas, updateSelectionPreview],
    );

    // 重渲染只更新回调，不能拆掉进行中的手势监听并清除 iframe 保护层 / 待执行帧。
    const gestureHandlersRef = useRef({ finishNodeDrag, finishSelection, cancelSelectionBox, handlePointerMove });
    useEffect(() => {
        gestureHandlersRef.current = { finishNodeDrag, finishSelection, cancelSelectionBox, handlePointerMove };
    });

    const isSelectionGestureActive = useCallback(() => dragRef.current.isDraggingNode || selectionGestureRef.current.phase !== "idle", []);
    const cancelActiveGesture = useCallback(() => {
        if (!isSelectionGestureActive()) return false;
        gestureHandlersRef.current.finishNodeDrag(undefined, undefined, true);
        gestureHandlersRef.current.cancelSelectionBox();
        return true;
    }, [isSelectionGestureActive]);

    useEffect(() => {
        const finish = (point: { clientX: number; clientY: number }) => {
            const handlers = gestureHandlersRef.current;
            if (dragRef.current.isDraggingNode) handlers.finishNodeDrag(point.clientX, point.clientY);
            else handlers.finishSelection(point.clientX, point.clientY);
        };
        const cancel = () => {
            pendingPointerRef.current = null;
            cancelActiveGesture();
        };
        const onPointerDown = (event: PointerEvent) => {
            if (!(event.target instanceof Node) || !containerRef.current?.contains(event.target)) return;
            const pointer = gesturePointerRef.current;
            if (pointer) {
                // 第二根触指让位给视口捏合。其他设备不能同时启动平移并在抬起时清空选区。
                if (pointer.type === "touch" && event.pointerType === "touch" && !event.isPrimary) cancel();
                else if (!ownsPointer(pointer, event)) {
                    event.preventDefault();
                    event.stopPropagation();
                }
                return;
            }
            if (event.pointerType !== "touch" && event.button === 0 && event.isPrimary) pendingPointerRef.current = event;
        };
        const onPointerMove = (event: MouseEvent | PointerEvent) => {
            const pointer = gesturePointerRef.current;
            if (!pointer || !ownsPointer(pointer, event)) return;
            // 框选的 pointerdown 禁用了兼容 mouseup。多键按下时，左键先松开只派发 pointermove。
            if (pointer.type === "mouse" && event.button === 0 && event.buttons !== 0 && !(event.buttons & 1)) {
                finish(event);
                return;
            }
            gestureHandlersRef.current.handlePointerMove(event, pointer);
        };
        const onPointerUp = (event: MouseEvent | PointerEvent) => {
            if ("pointerId" in event && event.pointerId === pendingPointerRef.current?.pointerId) pendingPointerRef.current = null;
            const pointer = gesturePointerRef.current;
            if (pointer && event.button === 0 && ownsPointer(pointer, event)) finish(event);
        };
        const onPointerCancel = (event: PointerEvent) => {
            if (event.pointerId === pendingPointerRef.current?.pointerId) pendingPointerRef.current = null;
            const pointer = gesturePointerRef.current;
            if (pointer && ownsPointer(pointer, event)) cancel();
        };
        const onLostCapture = (event: PointerEvent) => {
            const pointer = gesturePointerRef.current;
            if (!pointer || event.target !== pointer.owner || !ownsPointer(pointer, event)) return;
            // 有些浏览器释放鼠标时先报告失捕，此事件坐标不可靠，只能用最后一次有效预览。
            const moved = dragRef.current.hasMoved || selectionGestureRef.current.phase === "selecting";
            if (moved && pointer.type === "mouse" && event.buttons === 0) finish(pointer);
            else cancel();
        };
        const onVisibilityChange = () => {
            if (document.hidden) cancel();
        };
        window.addEventListener("pointerdown", onPointerDown, true);
        window.addEventListener("pointermove", onPointerMove, true);
        window.addEventListener("mousemove", onPointerMove, true);
        window.addEventListener("pointerup", onPointerUp, true);
        window.addEventListener("mouseup", onPointerUp, true);
        window.addEventListener("pointercancel", onPointerCancel, true);
        window.addEventListener("lostpointercapture", onLostCapture, true);
        window.addEventListener("blur", cancel);
        window.addEventListener("pagehide", cancel);
        document.addEventListener("visibilitychange", onVisibilityChange);
        return () => {
            window.removeEventListener("pointerdown", onPointerDown, true);
            window.removeEventListener("pointermove", onPointerMove, true);
            window.removeEventListener("mousemove", onPointerMove, true);
            window.removeEventListener("pointerup", onPointerUp, true);
            window.removeEventListener("mouseup", onPointerUp, true);
            window.removeEventListener("pointercancel", onPointerCancel, true);
            window.removeEventListener("lostpointercapture", onLostCapture, true);
            window.removeEventListener("blur", cancel);
            window.removeEventListener("pagehide", cancel);
            document.removeEventListener("visibilitychange", onVisibilityChange);
            cancel();
        };
    }, [containerRef, cancelActiveGesture]);

    return {
        cancelActiveGesture,
        isSelectionGestureActive,
        cancelSelectionBox,
        deselectCanvas,
        dragPreview,
        frameDropTargetId,
        handleCanvasMouseDown,
        handleNodeMouseDown,
        isNodeDragging,
        nodeDraggingRef,
        selectionBoundsElementRef,
        selectionBox,
    };
}
