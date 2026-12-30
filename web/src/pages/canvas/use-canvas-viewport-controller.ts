import { useCallback, useEffect, useRef, useState, type Dispatch, type MouseEvent, type SetStateAction } from "react";

import { canvasContentFit, canvasNavigableNodes, type CanvasFitRegions } from "@/lib/canvas/canvas-content-fit";
import { applyCanvasLiveViewport, CANVAS_NAVIGATION_START_EVENT, setCanvasGestureActive } from "@/lib/canvas/canvas-live-viewport";
import { measureCanvasOverlayBounds } from "@/lib/canvas/canvas-overlay-layout";
import { getCanvasNodesBounds, viewportAtScale, viewportForBounds, viewportForCanvasImage, type CanvasViewportSize } from "@/lib/canvas/canvas-viewport";
import { CanvasNodeType, type CanvasNodeData, type ContextMenuState, type Position, type ViewportTransform } from "@/types/canvas";
import { useCanvasViewportTransition, type CanvasViewportTransitionOptions } from "./use-canvas-viewport-transition";
import { unobscuredCanvasArea, viewportForAgentNodes } from "@/lib/canvas/canvas-viewport";
import { agentFocusDuration, canvasNodesVisibleInArea, interpolateCameraViewport, type AgentCanvasFocus } from "@/lib/canvas/agent-canvas-focus";

/** 同一批 Agent 增量的合并窗口。 */
const AGENT_FOCUS_COALESCE_MS = 160;
/** 用户最近一次平移/缩放后的静默期，期间只轻闪不移动镜头。 */
const AGENT_FOCUS_USER_IDLE_MS = 2500;
const AGENT_FOCUS_PULSE_MS = 1400;
const AGENT_FOCUS_PULSE_LIMIT = 12;

// 用户正在画布里的输入框、富文本或节点提示词里打字时，移动镜头会把光标所在面板挪走。
function agentFocusEditingInside(container: HTMLElement) {
    const active = container.ownerDocument.activeElement;
    if (!(active instanceof HTMLElement) || !container.contains(active)) return false;
    return active.isContentEditable || active instanceof HTMLInputElement || active instanceof HTMLTextAreaElement || active instanceof HTMLSelectElement;
}

type UseCanvasViewportControllerOptions = {
    agentFocus: AgentCanvasFocus | null;
    /** false 时 Agent 改动只轻闪节点，不移动镜头（HUD 上的“镜头跟随 Agent”开关）。 */
    agentFollowCamera?: boolean;
    projectLoaded?: boolean;
    containerRef: { current: HTMLDivElement | null };
    size: CanvasViewportSize;
    viewportRef: { current: ViewportTransform };
    nodesRef: { current: CanvasNodeData[] };
    selectedNodeIdsRef: { current: Set<string> };
    setViewport: Dispatch<SetStateAction<ViewportTransform>>;
    setSelectedNodeIds: Dispatch<SetStateAction<Set<string>>>;
    setSelectedConnectionId: Dispatch<SetStateAction<string | null>>;
    setContextMenu: Dispatch<SetStateAction<ContextMenuState | null>>;
    setDialogNodeId: Dispatch<SetStateAction<string | null>>;
};

export function useCanvasViewportController({
    agentFocus,
    agentFollowCamera = true,
    projectLoaded = true,
    containerRef,
    size,
    viewportRef,
    nodesRef,
    selectedNodeIdsRef,
    setViewport,
    setSelectedNodeIds,
    setSelectedConnectionId,
    setContextMenu,
    setDialogNodeId,
}: UseCanvasViewportControllerOptions) {
    const [fitRegions, setFitRegions] = useState<CanvasFitRegions | null>(null);
    const dismissFitRegions = useCallback(() => setFitRegions(null), []);
    const commitTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
    const cancelPendingCommit = useCallback(() => {
        if (commitTimerRef.current === null) return;
        clearTimeout(commitTimerRef.current);
        commitTimerRef.current = null;
    }, []);

    const previewViewport = useCallback(
        (next: ViewportTransform) => {
            viewportRef.current = next;
            setCanvasGestureActive(containerRef.current, "canvasViewportInteracting", true);
            applyCanvasLiveViewport(containerRef.current, next);
        },
        [containerRef, viewportRef],
    );

    const commitViewport = useCallback(
        (next: ViewportTransform) => {
            cancelPendingCommit();
            viewportRef.current = next;
            setCanvasGestureActive(containerRef.current, "canvasViewportInteracting", false);
            setViewport((current) => (current.x === next.x && current.y === next.y && current.k === next.k ? current : next));
        },
        [cancelPendingCommit, containerRef, setViewport, viewportRef],
    );

    useEffect(
        () => () => {
            cancelPendingCommit();
            setCanvasGestureActive(containerRef.current, "canvasViewportInteracting", false);
        },
        [cancelPendingCommit, containerRef],
    );

    const { cancelViewportTransition, transitionViewportTo } = useCanvasViewportTransition(viewportRef, previewViewport, commitViewport);

    // Agent 镜头跟随：Agent 新建或操作节点后，平滑飞到这些节点并轻闪提示。
    // 同一批 SSE 增量会连续到达，先短暂合并再移动一次；用户刚操作过视口或正在拖拽/输入时不抢镜头。
    const lastUserViewportInputRef = useRef(-Infinity);
    const beginNavigation = useCallback(() => {
        lastUserViewportInputRef.current = performance.now();
        cancelPendingCommit();
        cancelViewportTransition();
        containerRef.current?.dispatchEvent(new Event(CANVAS_NAVIGATION_START_EVENT));
    }, [cancelPendingCommit, cancelViewportTransition, containerRef]);
    const navigateViewport = useCallback(
        (next: ViewportTransform, options?: CanvasViewportTransitionOptions) => {
            beginNavigation();
            setFitRegions(null);
            return transitionViewportTo(next, options);
        },
        [beginNavigation, transitionViewportTo],
    );
    const handledAgentFocusRef = useRef<AgentCanvasFocus | null>(null);
    const pendingAgentFocusRef = useRef<{ nodeIds: Set<string>; created: boolean } | null>(null);
    const agentFollowCameraRef = useRef(agentFollowCamera);
    agentFollowCameraRef.current = agentFollowCamera;
    const agentFocusTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
    const pulseTimersRef = useRef(new Map<HTMLElement, ReturnType<typeof setTimeout>>());

    const pulseCanvasNodes = useCallback(
        (nodes: CanvasNodeData[]) => {
            const container = containerRef.current;
            if (!container) return;
            const targets: HTMLElement[] = [];
            const ids = new Set(nodes.map((node) => node.id));
            for (const element of container.querySelectorAll<HTMLElement>("[data-node-id]")) {
                if (!ids.has(element.dataset.nodeId!)) continue;
                const previous = pulseTimersRef.current.get(element);
                if (previous) clearTimeout(previous);
                delete element.dataset.agentFocusPulse;
                targets.push(element);
            }
            if (!targets.length) return;
            // 批量移除、统一触发一次重排，再批量加上动画属性，避免逐节点强制同步布局。
            void container.offsetWidth;
            for (const element of targets) {
                element.dataset.agentFocusPulse = "true";
                pulseTimersRef.current.set(
                    element,
                    setTimeout(() => {
                        delete element.dataset.agentFocusPulse;
                        pulseTimersRef.current.delete(element);
                    }, AGENT_FOCUS_PULSE_MS),
                );
            }
        },
        [containerRef],
    );

    const pulsePastedNodes = useCallback(
        (nodes: CanvasNodeData[]) => {
            // 粘贴时新节点还未挂载，等画布提交下一帧再标记。
            requestAnimationFrame(() => pulseCanvasNodes(nodes));
        },
        [pulseCanvasNodes],
    );

    const runAgentFocusRef = useRef<() => void>(() => {});
    runAgentFocusRef.current = () => {
        agentFocusTimerRef.current = null;
        const pending = pendingAgentFocusRef.current;
        pendingAgentFocusRef.current = null;
        const container = containerRef.current;
        if (!pending || !container || size.width <= 0 || size.height <= 0) return;
        const targets = canvasNavigableNodes(nodesRef.current).filter((node) => pending.nodeIds.has(node.id));
        if (!targets.length) return;
        const pulseAgentNodes = () => pulseCanvasNodes(targets.slice(0, AGENT_FOCUS_PULSE_LIMIT));
        const userBusy =
            fitRegions || container.dataset.canvasViewportInteracting === "true" || container.dataset.canvasNodeDragging === "true" || performance.now() - lastUserViewportInputRef.current < AGENT_FOCUS_USER_IDLE_MS || agentFocusEditingInside(container);
        if (userBusy || !agentFollowCameraRef.current) {
            pulseAgentNodes();
            return;
        }
        const rect = container.getBoundingClientRect();
        const panel = container.ownerDocument.querySelector(".canvas-agent-panel")?.getBoundingClientRect();
        const area = unobscuredCanvasArea(size, panel ? { left: panel.left - rect.left, top: panel.top - rect.top, right: panel.right - rect.left, bottom: panel.bottom - rect.top } : undefined);
        const current = viewportRef.current;
        // 仅更新的节点已在视野内时只轻闪，不移动镜头。
        if (!pending.created && canvasNodesVisibleInArea(targets, current, area)) {
            pulseAgentNodes();
            return;
        }
        const target = viewportForAgentNodes(targets, current, area);
        if (!target) return;
        if (pending.created) {
            setSelectedNodeIds(new Set(targets.map((node) => node.id)));
            setSelectedConnectionId(null);
            setContextMenu(null);
            setDialogNodeId(null);
        }
        const anchor = { x: (area.left + area.right) / 2, y: (area.top + area.bottom) / 2 };
        transitionViewportTo(target, {
            duration: agentFocusDuration(current, target, size),
            interpolate: (from, to, progress) => interpolateCameraViewport(from, to, progress, anchor, size),
            onComplete: pulseAgentNodes,
        });
    };

    useEffect(() => {
        if (!agentFocus || handledAgentFocusRef.current === agentFocus) return;
        handledAgentFocusRef.current = agentFocus;
        const pending = pendingAgentFocusRef.current;
        // 合并窗口内新建优先：已有新建批次时，后续纯更新不再扩大取景范围。
        if (!pending || (agentFocus.created && !pending.created)) {
            pendingAgentFocusRef.current = { nodeIds: new Set(agentFocus.nodes.map((node) => node.id)), created: agentFocus.created };
        } else if (agentFocus.created || !pending.created) {
            for (const node of agentFocus.nodes) pending.nodeIds.add(node.id);
        }
        if (agentFocusTimerRef.current) clearTimeout(agentFocusTimerRef.current);
        agentFocusTimerRef.current = setTimeout(() => runAgentFocusRef.current(), AGENT_FOCUS_COALESCE_MS);
    }, [agentFocus]);

    useEffect(() => {
        const pulseTimers = pulseTimersRef.current;
        return () => {
            if (agentFocusTimerRef.current) clearTimeout(agentFocusTimerRef.current);
            for (const [element, timer] of pulseTimers) {
                clearTimeout(timer);
                delete element.dataset.agentFocusPulse;
            }
            pulseTimers.clear();
        };
    }, []);

    const containerRectRef = useRef<{ left: number; top: number; width: number; height: number } | null>(null);

    const readContainerRect = useCallback(() => {
        if (containerRectRef.current) return containerRectRef.current;
        const rect = containerRef.current?.getBoundingClientRect();
        if (!rect) return null;
        const snapshot = { left: rect.left, top: rect.top, width: rect.width, height: rect.height };
        containerRectRef.current = snapshot;
        return snapshot;
    }, [containerRef]);

    useEffect(() => {
        const element = containerRef.current;
        const invalidate = () => {
            containerRectRef.current = null;
        };
        const onScroll = (event: Event) => {
            // applyCanvasLiveViewport 每 32ms 在容器自身派发合成 scroll（不冒泡）；捕获阶段不能因此清空缓存矩形。
            if (event.target === containerRef.current) return;
            invalidate();
        };
        invalidate();
        let observer: ResizeObserver | undefined;
        if (element && typeof ResizeObserver !== "undefined") {
            observer = new ResizeObserver(invalidate);
            observer.observe(element);
        }
        window.addEventListener("resize", invalidate, { passive: true });
        window.addEventListener("scroll", onScroll, { passive: true, capture: true });
        return () => {
            observer?.disconnect();
            window.removeEventListener("resize", invalidate);
            window.removeEventListener("scroll", onScroll, true);
        };
    }, [containerRef, projectLoaded, size.width, size.height]);

    const screenToCanvas = useCallback(
        (clientX: number, clientY: number): Position => {
            const rect = readContainerRect();
            const viewport = viewportRef.current;
            const localX = clientX - (rect?.left || 0);
            const localY = clientY - (rect?.top || 0);
            return { x: (localX - viewport.x) / viewport.k, y: (localY - viewport.y) / viewport.k };
        },
        [readContainerRect, viewportRef],
    );

    const canvasPointerRef = useRef<Position | null>(null);
    useEffect(() => {
        const container = containerRef.current;
        if (!container || !projectLoaded) return;
        const onMove = (event: PointerEvent) => {
            canvasPointerRef.current = { x: event.clientX, y: event.clientY };
        };
        const reset = () => {
            canvasPointerRef.current = null;
        };
        container.addEventListener("pointermove", onMove, true);
        container.addEventListener("pointerleave", reset);
        window.addEventListener("blur", reset);
        return () => {
            reset();
            container.removeEventListener("pointermove", onMove, true);
            container.removeEventListener("pointerleave", reset);
            window.removeEventListener("blur", reset);
        };
    }, [containerRef, projectLoaded]);

    const getPasteAnchor = useCallback(() => {
        const pointer = canvasPointerRef.current;
        return pointer && screenToCanvas(pointer.x, pointer.y);
    }, [screenToCanvas]);

    const getScreenCenter = useCallback(() => {
        const rect = readContainerRect();
        return { x: (rect?.left || 0) + (rect?.width || size.width) / 2, y: (rect?.top || 0) + (rect?.height || size.height) / 2 };
    }, [readContainerRect, size.height, size.width]);

    const getCanvasCenter = useCallback(() => {
        const { x, y } = getScreenCenter();
        return screenToCanvas(x, y);
    }, [getScreenCenter, screenToCanvas]);

    const focusNodesInView = useCallback(
        (targetNodes: CanvasNodeData[], maxScale = 1) => {
            const bounds = getCanvasNodesBounds(targetNodes);
            if (!bounds) return false;
            navigateViewport(viewportForBounds(bounds, size, { padding: 88, maxScale }));
            setContextMenu(null);
            return true;
        },
        [navigateViewport, setContextMenu, size],
    );

    const focusArrangedNodes = useCallback(
        (nodes: CanvasNodeData[], selection?: ReadonlySet<string>) => {
            const visible = canvasNavigableNodes(nodes);
            const bounds = getCanvasNodesBounds(selection ? visible.filter((node) => selection.has(node.id)) : visible);
            if (!bounds) return;
            navigateViewport(viewportForBounds(bounds, size, { padding: 88, maxScale: selection ? 1.25 : 1 }), { duration: 300, interruptOnInput: true });
        },
        [navigateViewport, size],
    );

    const showRegion = useCallback(
        (index?: number) => {
            const fit = canvasContentFit(canvasNavigableNodes(nodesRef.current), size, index === undefined && selectedNodeIdsRef.current.size > 0);
            if (!fit) {
                setFitRegions(null);
                return false;
            }
            const active = index !== undefined && fit.regions[index] ? index : fit.active;
            beginNavigation();
            setFitRegions(fit.regions.length > 1 ? { ...fit, active } : null);
            transitionViewportTo(fit.regions[active].viewport);
            setContextMenu(null);
            return true;
        },
        [beginNavigation, nodesRef, selectedNodeIdsRef, setContextMenu, size, transitionViewportTo],
    );

    const fitCanvasContent = useCallback(() => showRegion(), [showRegion]);

    const fitCanvasSelection = useCallback(() => {
        const selected = canvasNavigableNodes(nodesRef.current).filter((node) => selectedNodeIdsRef.current.has(node.id));
        return focusNodesInView(selected, 1.25);
    }, [focusNodesInView, nodesRef, selectedNodeIdsRef]);

    const openCreateMenu = useCallback(
        ({ x, y }: Position = canvasPointerRef.current ?? getScreenCenter()) => {
            setSelectedNodeIds(new Set());
            setSelectedConnectionId(null);
            setDialogNodeId(null);
            setContextMenu({ type: "canvas", x, y, position: screenToCanvas(x, y), createOpen: true });
        },
        [getScreenCenter, screenToCanvas, setContextMenu, setDialogNodeId, setSelectedConnectionId, setSelectedNodeIds],
    );

    const handleCanvasDoubleClick = useCallback(
        (event: MouseEvent<HTMLDivElement>) => {
            event.preventDefault();
            event.stopPropagation();
            openCreateMenu({ x: event.clientX, y: event.clientY });
        },
        [openCreateMenu],
    );

    const selectFocusedNode = useCallback(
        (nodeId: string) => {
            const selection = new Set([nodeId]);
            selectedNodeIdsRef.current = selection;
            setSelectedNodeIds(selection);
            setSelectedConnectionId(null);
            setContextMenu(null);
        },
        [selectedNodeIdsRef, setContextMenu, setSelectedConnectionId, setSelectedNodeIds],
    );

    const returnToCanvasNode = useCallback(
        (nodeId: string) => {
            const node = nodesRef.current.find((item) => item.id === nodeId);
            if (!node) return;
            selectFocusedNode(node.id);
            setDialogNodeId(null);
            focusNodesInView([node], 1.25);
        },
        [focusNodesInView, nodesRef, selectFocusedNode, setDialogNodeId],
    );

    const focusCanvasImageNode = useCallback(
        (nodeId: string) => {
            const node = nodesRef.current.find((item) => item.id === nodeId && item.type === CanvasNodeType.Image);
            const container = containerRef.current;
            if (!node || !container) return;
            const body = container.querySelector<HTMLElement>(`[data-node-id="${CSS.escape(node.id)}"] .canvas-node-shell`)?.getBoundingClientRect();
            const toolbar = (container.closest("main") ?? container).querySelector<HTMLElement>(".canvas-node-toolbar-dock");
            const scale = viewportRef.current.k;
            navigateViewport(
                viewportForCanvasImage(node, measureCanvasOverlayBounds(container), {
                    width: body && body.width / scale,
                    height: body && body.height / scale,
                    toolbarHeight: toolbar?.offsetHeight,
                }),
            );
            selectFocusedNode(node.id);
            setDialogNodeId(null);
        },
        [containerRef, navigateViewport, nodesRef, selectFocusedNode, setDialogNodeId, viewportRef],
    );

    const focusCanvasNode = useCallback(
        (nodeId: string, { preserveScale = false }: { preserveScale?: boolean } = {}) => {
            const node = nodesRef.current.find((item) => item.id === nodeId);
            if (!node) return;
            const currentScale = viewportRef.current.k;
            const scale = preserveScale ? currentScale : Math.min(1.18, Math.max(currentScale, 0.72));
            navigateViewport({ x: size.width / 2 - (node.position.x + node.width / 2) * scale, y: size.height / 2 - (node.position.y + node.height / 2) * scale, k: scale });
            selectFocusedNode(node.id);
            setDialogNodeId(node.type === CanvasNodeType.Drawing || node.type === CanvasNodeType.Script ? null : node.id);
        },
        [navigateViewport, nodesRef, selectFocusedNode, setDialogNodeId, size.height, size.width, viewportRef],
    );

    const closeUnanchoredMenu = useCallback(() => {
        setContextMenu((menu) => (menu?.type === "canvas" ? menu : null));
    }, [setContextMenu]);

    const setZoomScale = useCallback(
        (scale: number) => {
            beginNavigation();
            setFitRegions(null);
            const next = viewportAtScale(viewportRef.current, size, scale);
            previewViewport(next);
            commitTimerRef.current = setTimeout(() => commitViewport(viewportRef.current), 120);
            closeUnanchoredMenu();
        },
        [beginNavigation, closeUnanchoredMenu, commitViewport, previewViewport, size, viewportRef],
    );

    const zoomCanvasIn = useCallback(() => setZoomScale(viewportRef.current.k + 0.1), [setZoomScale, viewportRef]);
    const zoomCanvasOut = useCallback(() => setZoomScale(viewportRef.current.k - 0.1), [setZoomScale, viewportRef]);

    const zoomToActualSize = useCallback(() => {
        navigateViewport(viewportAtScale(viewportRef.current, size, 1));
        closeUnanchoredMenu();
    }, [closeUnanchoredMenu, navigateViewport, size, viewportRef]);

    // 这两个入口只由用户的滚轮、拖拽和小地图触发；记录时间供 Agent 镜头跟随避让。
    const handleViewportChange = useCallback(
        (next: ViewportTransform) => {
            lastUserViewportInputRef.current = performance.now();
            setFitRegions(null);
            cancelViewportTransition();
            commitViewport(next);
            closeUnanchoredMenu();
        },
        [cancelViewportTransition, closeUnanchoredMenu, commitViewport],
    );

    const handleViewportPreviewChange = useCallback(
        (next: ViewportTransform) => {
            lastUserViewportInputRef.current = performance.now();
            setFitRegions(null);
            cancelViewportTransition();
            cancelPendingCommit();
            viewportRef.current = next;
        },
        [cancelPendingCommit, cancelViewportTransition, viewportRef],
    );

    const navigateFromMinimap = useCallback(
        (next: ViewportTransform) => {
            setContextMenu(null);
            return navigateViewport(next, { duration: 300 });
        },
        [navigateViewport, setContextMenu],
    );

    const cancelMinimapPreview = useCallback(
        (initial: ViewportTransform) => {
            viewportRef.current = initial;
            setCanvasGestureActive(containerRef.current, "canvasViewportInteracting", false);
            applyCanvasLiveViewport(containerRef.current, initial);
        },
        [containerRef, viewportRef],
    );

    return {
        fitCanvasContent,
        fitRegions,
        dismissFitRegions,
        showRegion,
        fitCanvasSelection,
        focusArrangedNodes,
        focusCanvasImageNode,
        focusCanvasNode,
        getCanvasCenter,
        getPasteAnchor,
        returnToCanvasNode,
        edgePanViewport: {
            viewportRef,
            readContainerRect,
            preview: (next: ViewportTransform) => {
                handleViewportPreviewChange(next);
                previewViewport(next);
            },
            commit: handleViewportChange,
        },
        handleCanvasDoubleClick,
        openCreateMenu,
        pulsePastedNodes,
        handleViewportChange,
        handleViewportPreviewChange,
        navigateFromMinimap,
        cancelMinimapPreview,
        screenToCanvas,
        setZoomScale,
        zoomCanvasIn,
        zoomCanvasOut,
        zoomToActualSize,
    };
}
