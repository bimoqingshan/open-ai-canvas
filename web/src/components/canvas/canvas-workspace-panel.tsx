import type { InsertAssetPayload } from "./asset-picker-modal";
import { lazy, Suspense, useDeferredValue, useMemo, useRef, useState, type CSSProperties, type KeyboardEvent, type PointerEvent, type ReactNode } from "react";
import { Button } from "antd";
import { PanelLeftClose, PanelLeftOpen, Layers3, Images, ListChecks, History, X } from "lucide-react";
import { searchCanvasNodes } from "@/lib/canvas/canvas-node-search";
import { useEffectiveConfig } from "@/stores/use-config-store";
import { canvasDockStyle } from "@/lib/canvas/canvas-aceternity-style";
import { canvasThemes } from "@/lib/canvas-theme";
import { useActiveTheme } from "@/stores/canvas/use-canvas-theme-store";
import type { CanvasNodeData } from "@/types/canvas";
import type { GenerationTask } from "@/services/api/task-center";
import { useCanvasWorkspaceTasks } from "@/pages/canvas/use-canvas-workspace-tasks";
import { CanvasWorkspaceResize } from "./canvas-workspace-resize";
import "./canvas-workspace-panel.css";

const CanvasWorkspaceAssetPanel = lazy(() => import("./canvas-workspace-asset-panel").then((m) => ({ default: m.CanvasWorkspaceAssetPanel })));
const CanvasWorkspaceHistoryPanel = lazy(() => import("./canvas-workspace-history-panel").then((m) => ({ default: m.CanvasWorkspaceHistoryPanel })));
const CanvasWorkspaceNodeListPanel = lazy(() => import("./canvas-workspace-node-list-panel").then((m) => ({ default: m.CanvasWorkspaceNodeListPanel })));
const CanvasWorkspaceTaskPanel = lazy(() => import("./canvas-workspace-task-panel").then((m) => ({ default: m.CanvasWorkspaceTaskPanel })));

export function CanvasWorkspacePanel({
    heading,
    projectId,
    nodes,
    selectedNodeIds,
    onClose,
    open,
    tab,
    onTabChange,
    hideCollapsedRail = false,
    onOpen,
    onInsertAssets,
    onFocus,
    onAssets,
    onProjectAssets,
    onCancelTask,
}: {
    heading: ReactNode;
    projectId: string;
    nodes: CanvasNodeData[];
    selectedNodeIds: Set<string>;
    onClose: () => void;
    open: boolean;
    tab?: "nodes" | "assets" | "tasks" | "history";
    onTabChange?: (tab: "nodes" | "assets" | "tasks" | "history") => void;
    hideCollapsedRail?: boolean;
    onOpen: () => void;
    onInsertAssets: (payloads: InsertAssetPayload[]) => Promise<unknown>;
    onFocus: (id: string) => void;
    onAssets: () => void;
    onProjectAssets?: () => void;
    onCancelTask?: (task: GenerationTask) => void;
}) {
    const [localTab, setLocalTab] = useState<"nodes" | "assets" | "tasks" | "history">("nodes");
    const activeTab = tab ?? localTab;
    const selectTab = (nextTab: "nodes" | "assets" | "tasks" | "history") => {
        setLocalTab(nextTab);
        onTabChange?.(nextTab);
    };
    const theme = canvasThemes[useActiveTheme()];
    const [query, setQuery] = useState("");
    const history = activeTab === "history";
    const deferredQuery = useDeferredValue(query);
    const config = useEffectiveConfig();
    const results = useMemo(() => {
        if (!open || activeTab !== "nodes") return [];
        // 通用搜索空关键词时只取最近 40 条，侧栏需要在全画布上筛选。
        return deferredQuery.trim() ? searchCanvasNodes(nodes, deferredQuery, nodes.length, config) : nodes;
    }, [open, activeTab, nodes, deferredQuery, config]);
    const toggleRef = useRef<HTMLButtonElement>(null);
    const closePanel = () => {
        onClose();
        toggleRef.current?.focus();
    };
    const markPointer = (event: PointerEvent<HTMLElement>) => {
        event.currentTarget.dataset.inputModality = "pointer";
    };
    const markKeyboard = (event: KeyboardEvent<HTMLElement>) => {
        if (event.key === "Tab" || event.key === "Enter" || event.key === " ") event.currentTarget.dataset.inputModality = "keyboard";
    };
    const tasks = useCanvasWorkspaceTasks(projectId, open && (activeTab === "tasks" || history));
    const content = (
        <div className="canvas-workspace-panel relative flex h-full min-h-0 flex-col text-foreground" data-canvas-wheel-scroll>
            <button className="canvas-workspace-close" type="button" aria-label="关闭工作区" onClick={closePanel}>
                <X className="size-4" />
            </button>
            {activeTab === "nodes" && (
                <Suspense fallback={null}>
                    <CanvasWorkspaceNodeListPanel nodes={nodes} config={config} results={results} query={query} deferredQuery={deferredQuery} selectedNodeIds={selectedNodeIds} onQueryChange={setQuery} onFocus={onFocus} />
                </Suspense>
            )}
            {activeTab === "assets" && (
                <Suspense fallback={null}>
                    <CanvasWorkspaceAssetPanel onInsert={onInsertAssets} onManage={onAssets} onProjectAssets={onProjectAssets} />
                </Suspense>
            )}
            {(activeTab === "tasks" || history) && (
                <>
                    {tasks.error ? (
                        <div role="alert" className="p-4">
                            任务加载失败。<Button onClick={() => void tasks.refetch()}>重试</Button>
                        </div>
                    ) : tasks.loading ? (
                        <p className="p-4">正在加载任务…</p>
                    ) : history ? (
                        <Suspense fallback={null}>
                            <CanvasWorkspaceHistoryPanel tasks={tasks.allTasks} refreshing={tasks.refreshing} onRefresh={() => void tasks.refetch()} onCancelTask={onCancelTask} />
                        </Suspense>
                    ) : (
                        <Suspense fallback={null}>
                            <CanvasWorkspaceTaskPanel
                                tasks={history ? tasks.allTasks : tasks.tasks.filter((t) => t.status === "queued" || t.status === "running")}
                                refreshing={tasks.refreshing}
                                onRefresh={() => void tasks.refetch()}
                                onCancelTask={onCancelTask}
                            />
                        </Suspense>
                    )}
                </>
            )}
        </div>
    );
    const entries = [
        { id: "nodes", label: "节点", icon: Layers3 },
        { id: "assets", label: "素材库", icon: Images },
        { id: "tasks", label: "任务", icon: ListChecks },
        { id: "history", label: "历史", icon: History },
    ];
    return (
        <div
            className={`canvas-workspace-corner${open ? " is-expanded" : ""}`}
            style={{ ...canvasDockStyle(theme), background: undefined, boxShadow: undefined, "--canvas-workspace-base": theme.node.panel, "--canvas-workspace-outline": theme.toolbar.border } as CSSProperties}
            data-canvas-no-zoom
            onWheel={(event) => event.stopPropagation()}
            onPointerDown={(event) => event.stopPropagation()}
        >
            {heading}
            {open || !hideCollapsedRail ? (
                <div
                    className="canvas-workspace-shell"
                    onKeyDown={(event) => {
                        if (open && event.key === "Escape" && !event.defaultPrevented) {
                            event.stopPropagation();
                            closePanel();
                        }
                    }}
                >
                    {!hideCollapsedRail || open ? (
                        <nav className="canvas-workspace-rail" aria-label="画布左侧菜单" data-canvas-wheel-scroll>
                            <div className="canvas-workspace-rail-items">
                                {entries.map(({ id, label, icon: Icon }) => (
                                    <button
                                        key={id}
                                        type="button"
                                        className="canvas-workspace-rail-button"
                                        title={open && activeTab === id ? `收起${label}` : `打开${label}`}
                                        aria-pressed={open && activeTab === id}
                                        onPointerDown={markPointer}
                                        onKeyDown={markKeyboard}
                                        onClick={() => {
                                            if (open && activeTab === id) onClose();
                                            else {
                                                selectTab(id as "nodes" | "assets" | "tasks" | "history");
                                                onOpen();
                                            }
                                        }}
                                    >
                                        <Icon />
                                        <span>{label}</span>
                                    </button>
                                ))}
                            </div>
                            <span className="canvas-workspace-rail-divider" aria-hidden />
                            <button
                                ref={toggleRef}
                                className="canvas-workspace-rail-button canvas-workspace-rail-toggle"
                                type="button"
                                onClick={open ? onClose : onOpen}
                                onPointerDown={markPointer}
                                onKeyDown={markKeyboard}
                                aria-expanded={open}
                                aria-controls={open ? "canvas-workspace-details" : undefined}
                                aria-label={open ? "折叠面板" : "展开面板"}
                                title={open ? "收起面板，扩大画布" : "展开工作区面板"}
                            >
                                {open ? <PanelLeftClose /> : <PanelLeftOpen />}
                                <span>{open ? "收起" : "展开"}</span>
                            </button>
                        </nav>
                    ) : null}
                    {open ? (
                        <aside id="canvas-workspace-details" className="min-h-0 min-w-0 flex-1" aria-label="画布工作区">
                            {content}
                        </aside>
                    ) : null}
                </div>
            ) : null}
            {open ? <CanvasWorkspaceResize /> : null}
        </div>
    );
}
