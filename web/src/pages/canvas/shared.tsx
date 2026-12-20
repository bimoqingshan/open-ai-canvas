import "@/styles/features/canvas-editor.css";
import { lazy, Suspense, useCallback, useEffect, useMemo, useRef, useState, type MouseEvent as ReactMouseEvent, type ReactNode } from "react";
import { App, Button } from "antd";
import { Clapperboard, Eye, FileText, Image as ImageIcon, LockKeyhole, LogIn, Send, Share2, Video } from "lucide-react";
import { Link, useParams, useSearchParams } from "react-router";
import { nanoid } from "nanoid";
import { useQueryClient } from "@tanstack/react-query";

import { AuthLoginLink } from "@/components/auth/auth-login-link";
import { ConnectionPath } from "@/components/canvas/canvas-connections";
import { CanvasNodeToolbar, CanvasNodeInfoModal } from "@/components/canvas/canvas-node-toolbar";
import { CanvasFrameNode } from "@/components/canvas/canvas-frame-node";
import { CanvasNode } from "@/components/canvas/canvas-node";
import { CanvasCharacterReferenceNodeContent } from "@/components/canvas/canvas-character-reference-node";
import { CanvasCharacterReferenceModal } from "@/components/canvas/canvas-character-reference-modal";
import { CanvasBatchTableNodeContent } from "@/components/canvas/canvas-batch-table-node";
const CanvasAssetView = lazy(() => import("@/components/canvas/canvas-asset-view").then((module) => ({ default: module.CanvasAssetView })));
import { CanvasNodeActionContext } from "@/components/canvas/canvas-node-action-context";
import { CanvasZoomControls } from "@/components/canvas/canvas-zoom-controls";
import { CanvasViewport } from "@/components/canvas/canvas-viewport";
import { FullScreenLoader } from "@/components/ui/aceternity/full-screen-loader";
import { WorkspaceState } from "@/components/layout/workspace-state";
import { NODE_DEFAULT_SIZE } from "@/constant/canvas";
import { canvasAppearanceBaseTheme, canvasAppearanceForTheme, DEFAULT_CANVAS_BACKGROUND_MODE, normalizeCanvasAppearance, resolveCanvasAppearance, type CanvasAppearance } from "@/lib/canvas/canvas-appearance";
import { canvasThemes } from "@/lib/canvas-theme";
import { FOLDER_COLLAPSED_HEIGHT, FOLDER_COLLAPSED_WIDTH, isCanvasFolderNode, isFrameNode } from "@/lib/canvas/canvas-frame";
import { ensureMediaNodeMinimumSize } from "@/lib/canvas/canvas-node-size";
import { buildCanvasConnectionIndex } from "@/lib/canvas/canvas-connection-index";
import { canvasNodeRenderBudget, canvasNodeRenderPadding } from "@/lib/canvas/canvas-render-budget";
import { buildCanvasSpatialIndex, canvasNodeBounds } from "@/lib/canvas/canvas-spatial-index";
import { canvasOverviewMode, resolveCanvasNodeLOD } from "@/lib/canvas/canvas-node-lod";
import { selectCanvasVisibleNodes, intersectsCanvasBounds } from "@/lib/canvas/canvas-node-visibility";
import { useCanvasProgressiveNodeMount } from "./use-canvas-progressive-node-mount";
import { getContextResourceNodes } from "@/lib/canvas/canvas-resource-references";
import { getPublicCanvasShare } from "@/services/api/canvas-share";
import { myCommunityActivityKey, recordCommunityProcessView } from "@/services/api/community";
import { useCanvasThemeStore, useCanvasThemeScope } from "@/stores/canvas/use-canvas-theme-store";
import { CanvasNodeType, type CanvasNodeData, type Position, type ViewportTransform } from "@/types/canvas";
import { nodeGenerationPrompt } from "@/lib/canvas/generation-contract";
import { useThemePack } from "@/themes/use-theme-pack";
import { useAppearanceStore } from "@/stores/use-appearance-store";
import { useUserStore } from "@/stores/use-user-store";
type ContextMenu = { x: number; y: number; world: Position; nodeId?: string };
type DragState = { primaryId: string; nodeIds: string[]; startX: number; startY: number; origins: Map<string, Position>; moved: boolean };

export default function SharedCanvasPage() {
    useCanvasThemeScope();
    const { token = "" } = useParams();
    const [searchParams] = useSearchParams();
    const communityWorkId = searchParams.get("communityWork");
    const embed = searchParams.get("embed") === "1";
    const userId = useUserStore((state) => state.user?.id);
    const queryClient = useQueryClient();
    const { message } = App.useApp();
    const colorTheme = useCanvasThemeStore((state) => state.theme);
    const theme = canvasThemes[colorTheme];
    const containerRef = useRef<HTMLDivElement>(null);
    const viewportRef = useRef<ViewportTransform>({ x: 0, y: 0, k: 1 });
    const dragRef = useRef<DragState | null>(null);
    const [title, setTitle] = useState("共享画布");
    const [nodes, setNodes] = useState<CanvasNodeData[]>([]);
    const [connections, setConnections] = useState<Awaited<ReturnType<typeof getPublicCanvasShare>>["project"]["connections"]>([]);
    const [appearance, setAppearance] = useState<CanvasAppearance>(() => canvasAppearanceForTheme(colorTheme));
    const [backgroundMode, setBackgroundMode] = useState<"lines" | "dots" | "blank">("dots");
    const [viewport, setViewport] = useState<ViewportTransform>({ x: 0, y: 0, k: 1 });
    const [viewportSize, setViewportSize] = useState({ width: 1200, height: 720 });
    const [canvasView, setCanvasView] = useState<"canvas" | "assets">("canvas");
    const [activeVideoNodeId, setActiveVideoNodeId] = useState<string | null>(null);
    const [selectedNodeId, setSelectedNodeId] = useState<string | null>(null);
    const [infoNodeId, setInfoNodeId] = useState<string | null>(null);
    const [dragOffset, setDragOffset] = useState<Position | null>(null);
    const [contextMenu, setContextMenu] = useState<ContextMenu | null>(null);
    const [loading, setLoading] = useState(true);
    const [loadError, setLoadError] = useState("");
    const [loadedToken, setLoadedToken] = useState<string>();
    const pack = useThemePack();
    const brandName = useAppearanceStore((state) => state.appearance.brandName);
    const canvasNodeActions = useMemo(
        () => ({
            persistVideoPreview: false,
            updateMediaNode: (nodeId: string, update: (node: CanvasNodeData) => CanvasNodeData) => {
                setNodes((current) => current.map((node) => (node.id === nodeId ? update(node) : node)));
            },
        }),
        [],
    );

    const unauthorized = useCallback(() => message.warning("未授权：分享画布仅供查看，该操作不会执行。"), [message]);
    const infoNode = nodes.find((node) => node.id === infoNodeId) || null;
    const nodeById = useMemo(() => new Map(nodes.map((node) => [node.id, node])), [nodes]);
    const collapsedBatchChildIds = useMemo(() => {
        const result = new Set<string>();
        for (const node of nodes) {
            const rootId = node.metadata?.batchRootId;
            if (rootId && nodeById.get(rootId)?.metadata?.imageBatchExpanded !== true) result.add(node.id);
        }
        return result;
    }, [nodeById, nodes]);
    const hiddenNodeIds = useMemo(() => {
        const result = new Set(collapsedBatchChildIds);
        for (const node of nodes) {
            const parent = node.parentId ? nodeById.get(node.parentId) : undefined;
            if (parent?.metadata?.frame?.collapsed) result.add(node.id);
        }
        return result;
    }, [collapsedBatchChildIds, nodeById, nodes]);
    const nodeSpatialIndex = useMemo(() => buildCanvasSpatialIndex(nodes.map((node) => ({ id: node.id, bounds: canvasNodeBounds(node), value: node.id }))), [nodes]);
    const renderBounds = useMemo(() => {
        const viewLeft = -viewport.x / viewport.k;
        const viewTop = -viewport.y / viewport.k;
        const viewWidth = viewportSize.width / viewport.k;
        const viewHeight = viewportSize.height / viewport.k;
        const enterPadding = canvasNodeRenderPadding(false) / viewport.k;
        const retainPadding = canvasNodeRenderPadding(true) / viewport.k;
        const view = { left: viewLeft, top: viewTop, right: viewLeft + viewWidth, bottom: viewTop + viewHeight };
        return {
            view,
            enter: { left: view.left - enterPadding, top: view.top - enterPadding, right: view.right + enterPadding, bottom: view.bottom + enterPadding },
            retain: { left: view.left - retainPadding, top: view.top - retainPadding, right: view.right + retainPadding, bottom: view.bottom + retainPadding },
        };
    }, [viewport.k, viewport.x, viewport.y, viewportSize.height, viewportSize.width]);
    const connectionBounds = useMemo(
        () => ({
            left: renderBounds.retain.left,
            top: renderBounds.retain.top,
            width: Math.max(2, renderBounds.retain.right - renderBounds.retain.left),
            height: Math.max(2, renderBounds.retain.bottom - renderBounds.retain.top),
        }),
        [renderBounds.retain],
    );
    const renderedNodeIdsRef = useRef(new Set<string>());
    const forcedRenderNodeIds = useMemo(() => new Set([...(selectedNodeId ? [selectedNodeId] : []), ...(activeVideoNodeId ? [activeVideoNodeId] : [])]), [activeVideoNodeId, selectedNodeId]);
    const candidateNodes = useMemo(
        () =>
            selectCanvasVisibleNodes({
                index: nodeSpatialIndex,
                nodeById,
                ...renderBounds,
                hiddenIds: hiddenNodeIds,
                retainedIds: renderedNodeIdsRef.current,
                forcedIds: forcedRenderNodeIds,
                budget: canvasNodeRenderBudget(viewport.k),
            }),
        [forcedRenderNodeIds, hiddenNodeIds, nodeById, nodeSpatialIndex, renderBounds, viewport.k],
    );
    const immediateRenderNodeIds = useMemo(() => {
        const ids = new Set(forcedRenderNodeIds);
        candidateNodes.forEach((node) => {
            if (ids.has(node.id) || intersectsCanvasBounds(canvasNodeBounds(node), renderBounds.view)) ids.add(node.id);
        });
        return ids;
    }, [candidateNodes, forcedRenderNodeIds, renderBounds.view]);
    const renderNodes = useCanvasProgressiveNodeMount(candidateNodes, immediateRenderNodeIds, renderBounds.view);
    useEffect(() => {
        renderedNodeIdsRef.current = new Set(renderNodes.map((node) => node.id));
    }, [renderNodes]);
    const overviewRef = useRef(false);
    const overview = canvasOverviewMode(viewport.k, overviewRef.current);
    useEffect(() => {
        overviewRef.current = overview;
    }, [overview]);
    const nodeRenderLODById = useMemo(() => {
        const result = new Map<string, "shell" | "preview" | "full">();
        for (const node of renderNodes) {
            const bounds = canvasNodeBounds(node);
            const inView = intersectsCanvasBounds(bounds, renderBounds.view);
            const inEntry = intersectsCanvasBounds(bounds, renderBounds.enter);
            result.set(node.id, resolveCanvasNodeLOD(overview, inView, inEntry, selectedNodeId === node.id || activeVideoNodeId === node.id));
        }
        return result;
    }, [activeVideoNodeId, overview, renderBounds.enter, renderBounds.view, renderNodes, selectedNodeId]);
    const connectionIndex = useMemo(() => buildCanvasConnectionIndex(nodes, connections), [connections, nodes]);
    const visibleConnections = useMemo(() => {
        return connectionIndex.index.query(renderBounds.retain, 5000).flatMap(({ connection, fromId, toId }) => {
            if (collapsedBatchChildIds.has(connection.fromNodeId) || collapsedBatchChildIds.has(connection.toNodeId)) return [];
            const from = nodeById.get(fromId);
            const to = nodeById.get(toId);
            return from && to ? [{ connection, from, to }] : [];
        });
    }, [collapsedBatchChildIds, connectionIndex, nodeById, renderBounds.retain]);
    const frameChildrenById = useMemo(() => {
        const result = new Map<string, CanvasNodeData[]>();
        for (const node of nodes) {
            if (!node.parentId) continue;
            const children = result.get(node.parentId) || [];
            children.push(node);
            result.set(node.parentId, children);
        }
        return result;
    }, [nodes]);

    useEffect(() => {
        const onMessage = (event: MessageEvent) => {
            if (event.origin !== window.location.origin || event.source !== window.parent) return;
            if (!event.data || typeof event.data !== "object" || event.data.type !== "community-canvas-view") return;
            if (event.data.view === "canvas" || event.data.view === "assets") setCanvasView(event.data.view);
        };
        window.addEventListener("message", onMessage);
        return () => window.removeEventListener("message", onMessage);
    }, []);

    useEffect(() => {
        const container = containerRef.current;
        if (!container) return;
        const measure = () => {
            const rect = container.getBoundingClientRect();
            setViewportSize((current) => (current.width === rect.width && current.height === rect.height ? current : { width: rect.width, height: rect.height }));
        };
        measure();
        const observer = new ResizeObserver(measure);
        observer.observe(container);
        return () => observer.disconnect();
    }, [loading]);

    useEffect(() => {
        if (activeVideoNodeId && !nodeById.has(activeVideoNodeId)) setActiveVideoNodeId(null);
    }, [activeVideoNodeId, nodeById]);

    useEffect(() => {
        let active = true;
        const controller = new AbortController();
        const themeBeforeShare = useCanvasThemeStore.getState().theme;
        let appliedShareTheme: typeof themeBeforeShare | null = null;
        let themeChangedAfterApply = false;
        const unsubscribeTheme = useCanvasThemeStore.subscribe((state, previous) => {
            if (appliedShareTheme && state.theme !== previous.theme && state.theme !== appliedShareTheme) themeChangedAfterApply = true;
        });
        setLoading(true);
        setLoadError("");
        setLoadedToken(undefined);
        getPublicCanvasShare(token, { signal: controller.signal })
            .then(({ project }) => {
                if (!active || controller.signal.aborted) return;
                setTitle(project.title || "共享画布");
                setNodes((project.nodes || []).map(ensureMediaNodeMinimumSize));
                setConnections(project.connections || []);
                const nextAppearance = project.appearance ? normalizeCanvasAppearance(project.appearance, themeBeforeShare) : canvasAppearanceForTheme(themeBeforeShare);
                setAppearance(nextAppearance);
                appliedShareTheme = canvasAppearanceBaseTheme(nextAppearance, themeBeforeShare);
                useCanvasThemeStore.getState().setTheme(appliedShareTheme);
                setBackgroundMode(project.backgroundMode || DEFAULT_CANVAS_BACKGROUND_MODE);
                const initial = project.viewport || { x: 0, y: 0, k: 1 };
                viewportRef.current = initial;
                setViewport(initial);
                setLoadedToken(token);
            })
            .catch((error) => {
                if (active && !controller.signal.aborted) setLoadError(error instanceof Error ? error.message : "分享链接无效或已失效");
            })
            .finally(() => {
                if (active && !controller.signal.aborted) setLoading(false);
            });
        return () => {
            active = false;
            controller.abort();
            unsubscribeTheme();
            if (appliedShareTheme && !themeChangedAfterApply && useCanvasThemeStore.getState().theme === appliedShareTheme) {
                useCanvasThemeStore.getState().setTheme(themeBeforeShare);
            }
        };
    }, [token]);

    useEffect(() => {
        if (!userId || !communityWorkId || !loadedToken || loadedToken !== token) return;
        void recordCommunityProcessView(communityWorkId, token)
            .then(() => queryClient.invalidateQueries({ queryKey: myCommunityActivityKey(userId, "history") }))
            .catch((error: unknown) => {
                if (!(error instanceof DOMException && error.name === "AbortError")) message.warning("创作过程已打开，浏览记录保存失败");
            });
    }, [communityWorkId, loadedToken, message, queryClient, token, userId]);

    useEffect(() => {
        let rafId = 0;
        let pendingOffset: { x: number; y: number } | null = null;
        const flushOffset = () => {
            rafId = 0;
            if (pendingOffset && dragRef.current) {
                setDragOffset(pendingOffset);
                pendingOffset = null;
            }
        };
        const cancelFrame = () => {
            if (rafId) {
                window.cancelAnimationFrame(rafId);
                rafId = 0;
            }
            pendingOffset = null;
        };
        const onMove = (event: PointerEvent) => {
            const drag = dragRef.current;
            if (!drag) return;
            const next = { x: (event.clientX - drag.startX) / viewportRef.current.k, y: (event.clientY - drag.startY) / viewportRef.current.k };
            if (Math.abs(event.clientX - drag.startX) > 3 || Math.abs(event.clientY - drag.startY) > 3) drag.moved = true;
            pendingOffset = next;
            if (!rafId) rafId = window.requestAnimationFrame(flushOffset);
        };
        const onUp = (event: PointerEvent) => {
            const drag = dragRef.current;
            if (!drag) return;
            cancelFrame();
            const offset = { x: (event.clientX - drag.startX) / viewportRef.current.k, y: (event.clientY - drag.startY) / viewportRef.current.k };
            if (drag.moved)
                setNodes((current) =>
                    current.map((node) => {
                        const origin = drag.origins.get(node.id);
                        return origin ? { ...node, position: { x: origin.x + offset.x, y: origin.y + offset.y } } : node;
                    }),
                );
            else setInfoNodeId(drag.primaryId);
            dragRef.current = null;
            setDragOffset(null);
            document.body.style.cursor = "default";
        };
        const onCancel = () => {
            if (!dragRef.current) return;
            cancelFrame();
            dragRef.current = null;
            setDragOffset(null);
            document.body.style.cursor = "default";
        };
        window.addEventListener("pointermove", onMove);
        window.addEventListener("pointerup", onUp);
        window.addEventListener("pointercancel", onCancel);
        return () => {
            cancelFrame();
            window.removeEventListener("pointermove", onMove);
            window.removeEventListener("pointerup", onUp);
            window.removeEventListener("pointercancel", onCancel);
            document.body.style.cursor = "default";
        };
    }, []);

    useEffect(() => {
        const onKeyDown = (event: KeyboardEvent) => {
            if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "s") {
                event.preventDefault();
                unauthorized();
            }
            if (event.key === "Escape") setContextMenu(null);
        };
        window.addEventListener("keydown", onKeyDown);
        return () => window.removeEventListener("keydown", onKeyDown);
    }, [unauthorized]);

    const onViewportChange = useCallback((next: ViewportTransform) => {
        viewportRef.current = next;
        setViewport(next);
        setContextMenu(null);
    }, []);
    const setZoom = (scale: number) => {
        const container = containerRef.current;
        if (!container) return;
        const rect = container.getBoundingClientRect();
        const current = viewportRef.current;
        onViewportChange({
            x: rect.width / 2 - ((rect.width / 2 - current.x) / current.k) * scale,
            y: rect.height / 2 - ((rect.height / 2 - current.y) / current.k) * scale,
            k: scale,
        });
    };
    const resetViewport = () => {
        const container = containerRef.current;
        if (!container || !nodes.length) return onViewportChange({ x: 0, y: 0, k: 1 });
        const rect = container.getBoundingClientRect();
        const left = Math.min(...nodes.map((node) => node.position.x));
        const top = Math.min(...nodes.map((node) => node.position.y));
        const right = Math.max(...nodes.map((node) => node.position.x + node.width));
        const bottom = Math.max(...nodes.map((node) => node.position.y + node.height));
        const scale = Math.min(1, Math.max(0.05, Math.min((rect.width - 120) / Math.max(right - left, 1), (rect.height - 140) / Math.max(bottom - top, 1))));
        onViewportChange({ x: rect.width / 2 - ((left + right) / 2) * scale, y: rect.height / 2 - ((top + bottom) / 2) * scale, k: scale });
    };
    const locateSharedAsset = (nodeId: string) => {
        setCanvasView("canvas");
        const node = nodeById.get(nodeId);
        const container = containerRef.current;
        if (!node || !container) return;
        const rect = container.getBoundingClientRect();
        const parent = node.parentId ? nodeById.get(node.parentId) : undefined;
        if (parent?.metadata?.frame?.collapsed) toggleFrame(parent.id);
        setSelectedNodeId(nodeId);
        onViewportChange({
            x: rect.width / 2 - (node.position.x + node.width / 2) * viewportRef.current.k,
            y: rect.height / 2 - (node.position.y + node.height / 2) * viewportRef.current.k,
            k: viewportRef.current.k,
        });
    };
    const downloadSharedAsset = (node: CanvasNodeData) => {
        const url = node.metadata?.content;
        if (!url) return;
        const link = document.createElement("a");
        link.href = url;
        link.download = node.title || "asset";
        link.click();
    };
    const openContextMenu = (event: ReactMouseEvent, nodeId?: string) => {
        event.preventDefault();
        event.stopPropagation();
        const rect = containerRef.current?.getBoundingClientRect();
        if (!rect) return;
        const current = viewportRef.current;
        setContextMenu({
            x: event.clientX - rect.left,
            y: event.clientY - rect.top,
            world: { x: (event.clientX - rect.left - current.x) / current.k, y: (event.clientY - rect.top - current.y) / current.k },
            nodeId,
        });
    };
    const addNode = (type: CanvasNodeType) => {
        if (!contextMenu) return;
        const size = NODE_DEFAULT_SIZE[type];
        setNodes((current) => [
            ...current,
            {
                id: `shared-${nanoid()}`,
                type,
                title: type === CanvasNodeType.Text ? "临时文本" : type === CanvasNodeType.Image ? "临时图片" : type === CanvasNodeType.Video ? "临时视频" : "临时分镜",
                position: contextMenu.world,
                width: size.width,
                height: size.height,
                metadata: type === CanvasNodeType.Text ? { content: "此节点只存在于当前浏览器页面，刷新后消失。" } : {},
            },
        ]);
        setContextMenu(null);
        message.info("已添加临时节点，刷新页面后会消失");
    };
    const toggleFrame = (nodeId: string) =>
        setNodes((current) =>
            current.map((node) => {
                if (node.id !== nodeId || !isFrameNode(node)) return node;
                const collapsed = !node.metadata?.frame?.collapsed;
                const frame = node.metadata?.frame;
                return {
                    ...node,
                    width: collapsed ? (isCanvasFolderNode(node) ? FOLDER_COLLAPSED_WIDTH : 240) : frame?.expandedWidth || node.width,
                    height: collapsed ? (isCanvasFolderNode(node) ? FOLDER_COLLAPSED_HEIGHT : 144) : frame?.expandedHeight || node.height,
                    metadata: { ...node.metadata, frame: { collapsed, expandedWidth: collapsed ? node.width : frame?.expandedWidth || node.width, expandedHeight: collapsed ? node.height : frame?.expandedHeight || node.height } },
                };
            }),
        );
    const renderSharedNode = useCallback(
        (node: CanvasNodeData): ReactNode => {
            if (node.metadata?.sharedCharacter)
                return (
                    <div
                        className="h-full w-full"
                        onDoubleClickCapture={(event) => {
                            event.stopPropagation();
                            setInfoNodeId(node.id);
                        }}
                    >
                        <CanvasCharacterReferenceNodeContent node={node} />
                    </div>
                );
            if (node.type === CanvasNodeType.Script) return <SharedScriptNode node={node} onUnauthorized={unauthorized} />;
            if (node.type === CanvasNodeType.BatchTable)
                return (
                    <CanvasBatchTableNodeContent
                        node={node}
                        nodes={nodes}
                        connections={connections}
                        batch={node.metadata?.generationBatches?.at(-1)}
                        theme={theme}
                        readOnly
                        onPatchTable={() => {}}
                        onAddRow={() => {}}
                        onRemoveRow={() => {}}
                        onUpdateRow={() => {}}
                        onFillRows={() => {}}
                        onGenerate={() => {}}
                        onRetryItem={() => {}}
                        onAddReferenceColumn={() => {}}
                        onReorderReferenceColumns={() => {}}
                        onMoveReferenceCell={() => {}}
                        onUploadReference={() => {}}
                        onConnectStart={() => {}}
                    />
                );
            return <SharedConfigNode node={node} onUnauthorized={unauthorized} />;
        },
        [connections, nodes, theme, unauthorized],
    );
    const toolbarNodeKey = selectedNodeId;
    const toolbarNode = toolbarNodeKey ? nodeById.get(toolbarNodeKey) || null : null;

    if (loading) return <FullScreenLoader label="正在打开共享画布" detail="读取节点、连线和视图状态" />;
    if (loadError)
        return (
            <div className="grid h-screen place-items-center px-5" style={{ background: theme.canvas.background }}>
                <WorkspaceState
                    icon="error"
                    title="分享链接不可用"
                    description={loadError}
                    action={
                        <Link to="/">
                            <Button>返回首页</Button>
                        </Link>
                    }
                />
            </div>
        );

    return (
        <main data-canvas-viewport className="relative h-screen overflow-hidden" style={{ background: resolveCanvasAppearance(appearance, colorTheme).background, color: theme.node.text }}>
            {!embed ? (
                <header className="pointer-events-none absolute inset-x-0 top-0 z-[var(--z-panel-floating)] flex h-16 items-center justify-between px-5">
                    <div className="pointer-events-auto flex min-w-0 items-center gap-3">
                        <Share2 className="size-4" style={{ color: theme.node.muted }} />
                        <span className="max-w-[45vw] truncate text-base font-semibold">{title}</span>
                        <span className="inline-flex items-center gap-1 text-xs" style={{ color: theme.node.muted }}>
                            <Eye className="size-3.5" />
                            只读分享
                        </span>
                    </div>
                    <AuthLoginLink className="pointer-events-auto">
                        <Button type="text" icon={<LogIn className="size-4" />}>
                            登录
                        </Button>
                    </AuthLoginLink>
                </header>
            ) : null}

            <CanvasNodeActionContext.Provider value={canvasNodeActions}>
                <CanvasViewport
                    containerRef={containerRef}
                    viewport={viewport}
                    appearance={appearance}
                    backgroundMode={backgroundMode}
                    onViewportChange={onViewportChange}
                    onViewportPreviewChange={(next) => {
                        viewportRef.current = next;
                    }}
                    onCanvasDeselect={() => {
                        setSelectedNodeId(null);
                        setContextMenu(null);
                    }}
                    onContextMenu={(event) => openContextMenu(event)}
                    onDrop={(event) => {
                        event.preventDefault();
                        unauthorized();
                    }}
                >
                    <svg
                        className="absolute overflow-visible"
                        viewBox={`${connectionBounds.left} ${connectionBounds.top} ${connectionBounds.width} ${connectionBounds.height}`}
                        style={{ left: connectionBounds.left, top: connectionBounds.top, width: connectionBounds.width, height: connectionBounds.height, pointerEvents: "none", zIndex: 0 }}
                    >
                        {visibleConnections.map(({ connection, from, to }) => (
                            <ConnectionPath key={connection.id} connection={connection} from={from} to={to} active={false} onSelect={() => setInfoNodeId(to.id)} />
                        ))}
                    </svg>
                    {renderNodes.map((node) =>
                        isFrameNode(node) ? (
                            <CanvasFrameNode
                                key={node.id}
                                data={node}
                                renderLOD={nodeRenderLODById.get(node.id) || "full"}
                                dragOffset={dragRef.current?.nodeIds.includes(node.id) && dragOffset ? dragOffset : undefined}
                                childNodes={frameChildrenById.get(node.id) || []}
                                scale={viewport.k}
                                isSelected={selectedNodeId === node.id}
                                isDropTarget={false}
                                readOnly
                                onMouseDown={(event, nodeId) => {
                                    event.stopPropagation();
                                    if (event.button !== 0) return;
                                    setSelectedNodeId(nodeId);
                                    setContextMenu(null);
                                    const dragged = [node, ...(frameChildrenById.get(nodeId) || [])];
                                    dragRef.current = { primaryId: nodeId, nodeIds: dragged.map((item) => item.id), startX: event.clientX, startY: event.clientY, origins: new Map(dragged.map((item) => [item.id, item.position])), moved: false };
                                    document.body.style.cursor = "grabbing";
                                }}
                                onResize={() => undefined}
                                onToggleCollapsed={toggleFrame}
                                onFolderStyleChange={() => undefined}
                                onTitleChange={unauthorized}
                                onContextMenu={(event, nodeId) => openContextMenu(event, nodeId)}
                            />
                        ) : (
                            <CanvasNode
                                key={node.id}
                                data={node}
                                renderLOD={nodeRenderLODById.get(node.id) || "full"}
                                dragOffset={dragRef.current?.nodeIds.includes(node.id) && dragOffset ? dragOffset : undefined}
                                scale={viewport.k}
                                isSelected={selectedNodeId === node.id}
                                mediaActive={activeVideoNodeId === node.id}
                                isRelated={false}
                                isFocusRelated={false}
                                isConnectionTarget={false}
                                showImageInfo={false}
                                readOnly
                                renderNodeContent={renderSharedNode}
                                onMouseDown={(event, nodeId) => {
                                    event.stopPropagation();
                                    if (event.button !== 0) return;
                                    const target = nodes.find((item) => item.id === nodeId);
                                    if (!target) return;
                                    setSelectedNodeId(nodeId);
                                    setContextMenu(null);
                                    dragRef.current = { primaryId: nodeId, nodeIds: [nodeId], startX: event.clientX, startY: event.clientY, origins: new Map([[nodeId, target.position]]), moved: false };
                                    document.body.style.cursor = "grabbing";
                                }}
                                onHoverStart={() => undefined}
                                onHoverEnd={() => undefined}
                                onConnectStart={unauthorized}
                                onResize={() => undefined}
                                onMediaPlayRequest={(nodeId) => setActiveVideoNodeId(nodeId)}
                                onContentChange={unauthorized}
                                onRetry={unauthorized}
                                onOpenTaskDetails={unauthorized}
                                onViewImage={(target) => setInfoNodeId(target.id)}
                                onContextMenu={(event, nodeId) => openContextMenu(event, nodeId)}
                            />
                        ),
                    )}
                </CanvasViewport>

                {canvasView === "assets" ? (
                    <div className={`canvas-asset-view-layer absolute bottom-0 left-0 right-0 ${embed ? "top-0" : "top-16"} z-[var(--z-panel-floating)] flex min-h-0`}>
                        <Suspense fallback={null}>
                            <CanvasAssetView nodes={nodes} readOnly onLocate={locateSharedAsset} onRename={() => undefined} onPromoteVersion={() => undefined} onDownloadMedia={downloadSharedAsset} onUpload={() => undefined} />
                        </Suspense>
                    </div>
                ) : null}

                <CanvasNodeToolbar
                    node={!embed && !dragRef.current ? toolbarNode : null}
                    viewport={viewport}
                    containerRef={containerRef}
                    onKeep={() => undefined}
                    onLeave={() => undefined}
                    onInfo={(node) => setInfoNodeId(node.id)}
                    onEditText={unauthorized}
                    onDecreaseFont={unauthorized}
                    onIncreaseFont={unauthorized}
                    onToggleDialog={unauthorized}
                    onAnnotate={unauthorized}
                    onAnnotationEdit={unauthorized}
                    onTextEdit={unauthorized}
                    onGenerateImage={unauthorized}
                    onUpload={unauthorized}
                    onDownload={unauthorized}
                    onSaveAsset={unauthorized}
                    onRegionEdit={unauthorized}
                    onRemoveBackground={unauthorized}
                    onLayerDecomposition={unauthorized}
                    onEmotion={unauthorized}
                    onPortraitTexture={unauthorized}
                    onCrop={unauthorized}
                    onSplit={unauthorized}
                    onUpscale={unauthorized}
                    onSuperResolve={unauthorized}
                    onAngle={unauthorized}
                    onLighting={unauthorized}
                    onPanorama={unauthorized}
                    onPrevis={unauthorized}
                    onViewImage={unauthorized}
                    onExtractVideoFrames={unauthorized}
                    onExtractAudioFromVideo={unauthorized}
                    onTrimVideoSegments={unauthorized}
                    extractingVideoFrames={false}
                    extractingAudio={false}
                    trimmingVideo={false}
                    onReversePrompt={unauthorized}
                    onRetry={unauthorized}
                    onToggleFreeResize={unauthorized}
                    onToggleLocked={unauthorized}
                    onDelete={unauthorized}
                    onNineGrid={unauthorized}
                />

                <div className="absolute bottom-5 left-5 z-[var(--z-panel-floating)]">
                    <CanvasZoomControls scale={viewport.k} containerRef={containerRef} onScaleChange={setZoom} onFitContent={resetViewport} isMiniMapOpen={false} onToggleMiniMap={unauthorized} onOpenShortcuts={unauthorized} />
                </div>
                <div className="pointer-events-none absolute bottom-5 right-5 z-[var(--z-panel-floating)] max-w-[340px] text-right text-xs leading-5" style={{ color: theme.node.muted }}>
                    访客操作仅在当前页面临时生效
                    {pack?.copy?.sealGlyph ? (
                        <span className="shared-canvas-signature">
                            <i aria-hidden="true">{pack.copy.sealGlyph}</i>
                            {brandName}
                        </span>
                    ) : null}
                </div>

                {contextMenu ? (
                    <SharedContextMenu
                        menu={contextMenu}
                        onAdd={addNode}
                        onInfo={() => {
                            if (contextMenu.nodeId) setInfoNodeId(contextMenu.nodeId);
                            setContextMenu(null);
                        }}
                        onUnauthorized={() => {
                            setContextMenu(null);
                            unauthorized();
                        }}
                    />
                ) : null}
                {infoNode?.metadata?.sharedCharacter ? (
                    <CanvasCharacterReferenceModal node={infoNode} open onClose={() => setInfoNodeId(null)} />
                ) : (
                    <CanvasNodeInfoModal node={infoNode} open={Boolean(infoNode)} onClose={() => setInfoNodeId(null)} readOnly onUnauthorized={unauthorized} />
                )}
            </CanvasNodeActionContext.Provider>
        </main>
    );
}

function SharedContextMenu({ menu, onAdd, onInfo, onUnauthorized }: { menu: ContextMenu; onAdd: (type: CanvasNodeType) => void; onInfo: () => void; onUnauthorized: () => void }) {
    const theme = canvasThemes[useCanvasThemeStore((state) => state.theme)];
    return (
        <div
            data-canvas-no-zoom
            className="absolute z-[var(--z-modal)] min-w-48 rounded-lg border p-2 shadow-xl"
            style={{ left: menu.x, top: menu.y, background: theme.toolbar.panel, borderColor: theme.toolbar.border, color: theme.node.text }}
            onMouseDown={(event) => event.stopPropagation()}
        >
            {menu.nodeId ? (
                <>
                    <MenuButton icon={<Eye />} label="查看节点信息" onClick={onInfo} />
                    <MenuButton icon={<LockKeyhole />} label="编辑或生成" onClick={onUnauthorized} />
                </>
            ) : (
                <>
                    <div className="px-2 py-2 text-[var(--fs-label)]" style={{ color: theme.node.muted }}>
                        添加临时节点
                    </div>
                    <MenuButton icon={<FileText />} label="文本节点" onClick={() => onAdd(CanvasNodeType.Text)} />
                    <MenuButton icon={<ImageIcon />} label="图片节点" onClick={() => onAdd(CanvasNodeType.Image)} />
                    <MenuButton icon={<Video />} label="视频节点" onClick={() => onAdd(CanvasNodeType.Video)} />
                    <MenuButton icon={<Clapperboard />} label="分镜脚本" onClick={() => onAdd(CanvasNodeType.Script)} />
                </>
            )}
        </div>
    );
}

function MenuButton({ icon, label, onClick }: { icon: ReactNode; label: string; onClick: () => void }) {
    return (
        <button type="button" className="flex h-9 w-full items-center gap-2 rounded-md px-2 text-left text-sm transition hover:bg-black/5 dark:hover:bg-white/10" onClick={onClick}>
            <span className="grid size-4 place-items-center [&>svg]:size-4">{icon}</span>
            {label}
        </button>
    );
}

function SharedConfigNode({ node, onUnauthorized }: { node: CanvasNodeData; onUnauthorized: () => void }) {
    const theme = canvasThemes[useCanvasThemeStore((state) => state.theme)];
    return (
        <div className="flex h-full w-full flex-col overflow-hidden rounded-[var(--panel-radius)]">
            <div className="flex h-10 shrink-0 items-center gap-2 border-b px-4" style={{ background: theme.node.panel, borderColor: theme.node.stroke }}>
                <ImageIcon className="size-4" />
                <span className="min-w-0 flex-1 truncate text-sm font-semibold">{node.title}</span>
            </div>
            <div className="min-h-0 flex-1 whitespace-pre-wrap break-words p-4 text-sm leading-6" style={{ color: theme.node.muted }}>
                {nodeGenerationPrompt(node) || "未填写提示词"}
            </div>
            <div className="flex h-12 shrink-0 items-center justify-end border-t px-3" style={{ borderColor: theme.node.stroke }}>
                <Button
                    size="small"
                    icon={<Send className="size-3.5" />}
                    onMouseDown={(event) => event.stopPropagation()}
                    onClick={(event) => {
                        event.stopPropagation();
                        onUnauthorized();
                    }}
                >
                    生成
                </Button>
            </div>
        </div>
    );
}

function SharedScriptNode({ node, onUnauthorized }: { node: CanvasNodeData; onUnauthorized: () => void }) {
    const theme = canvasThemes[useCanvasThemeStore((state) => state.theme)];
    const rows = node.metadata?.storyboard?.rows || [];
    return (
        <div className="flex h-full w-full flex-col overflow-hidden rounded-[var(--panel-radius)]">
            <div className="flex h-10 shrink-0 items-center gap-2 border-b px-4" style={{ background: theme.node.panel, borderColor: theme.node.stroke }}>
                <Clapperboard className="size-4" />
                <span className="min-w-0 flex-1 truncate text-sm font-semibold">{node.title}</span>
                <span className="text-xs" style={{ color: theme.node.muted }}>
                    {rows.length} 镜
                </span>
                <button
                    type="button"
                    className="grid size-7 place-items-center rounded hover:bg-black/5 dark:hover:bg-white/10"
                    onMouseDown={(event) => event.stopPropagation()}
                    onClick={(event) => {
                        event.stopPropagation();
                        onUnauthorized();
                    }}
                    aria-label="一键创建视频节点"
                >
                    <Video className="size-3.5" />
                </button>
            </div>
            <div data-canvas-wheel-scroll className="min-h-0 flex-1 overflow-y-auto" onWheel={(event) => event.stopPropagation()}>
                {rows.length ? (
                    rows.map((row) => (
                        <div key={row.id} className="grid grid-cols-[52px_72px_minmax(180px,1fr)_minmax(150px,.8fr)] border-b text-xs leading-5" style={{ minHeight: 48, borderColor: theme.node.stroke }}>
                            <span className="grid place-items-center border-r" style={{ borderColor: theme.node.stroke, color: theme.node.muted }}>
                                #{row.shotNumber}
                            </span>
                            <span className="grid place-items-center border-r" style={{ borderColor: theme.node.stroke }}>
                                {row.durationSeconds}s
                            </span>
                            <span className="border-r px-3 py-2" style={{ borderColor: theme.node.stroke }}>
                                {row.plotDescription || "-"}
                            </span>
                            <span className="px-3 py-2" style={{ color: theme.node.muted }}>
                                {row.dialogue || "-"}
                            </span>
                        </div>
                    ))
                ) : (
                    <div className="grid h-full place-items-center text-sm" style={{ color: theme.node.muted }}>
                        暂无分镜
                    </div>
                )}
            </div>
            {nodeGenerationPrompt(node) ? (
                <div className="max-h-24 shrink-0 overflow-y-auto border-t px-3 py-2 text-xs leading-5" style={{ borderColor: theme.node.stroke, color: theme.node.muted }}>
                    {nodeGenerationPrompt(node)}
                </div>
            ) : null}
        </div>
    );
}
