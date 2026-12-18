import { App, Input } from "antd";
import { CanvasAnchoredDropdown as Dropdown } from "./canvas-anchored-dropdown";
import { Clock3, Download, FolderKanban, Layers3, LoaderCircle, MoreHorizontal, Pencil, Shapes, Trash2 } from "lucide-react";
import { memo, useMemo, useRef, type KeyboardEvent } from "react";
import { useTranslation } from "react-i18next";

import { ProjectPreview } from "@/components/canvas/canvas-project-card";
import { useCanvasExport } from "./use-canvas-export";
import { formatAbsoluteDateTime, formatRelativeTime } from "@/lib/relative-time";
import { useCanvasStore } from "@/stores/canvas/use-canvas-store";
import type { CanvasLibrarySummary } from "@/services/api/user-data";
import { hasRemoteUserDataSyncSession, loadCanvasProjectForEditing, saveRemoteUserDataNow } from "@/services/user-data-sync";
import { useCanvasUiStore } from "@/stores/canvas/use-canvas-ui-store";
import { cn } from "@/lib/utils";

type CanvasFolderCardProps = {
    project: CanvasLibrarySummary;
    projectName?: string;
    onClick?: () => void;
    onOpen?: (projectId: string) => void;
    onPrefetch?: () => void;
    opening?: boolean;
};

/**
 * 画布库卡片：内嵌圆角封面（最多三张媒体拼图）+ 标题 + 归属/更新时间页脚。
 * 节点数作为封面角标；重命名铅笔紧跟标题行尾，多选框与更多菜单浮在封面顶部，仅 hover/focus 显示，触屏常显。
 */
export const CanvasFolderCard = memo(function CanvasFolderCard({ project, projectName, onClick, onOpen, onPrefetch, opening = false }: CanvasFolderCardProps) {
    const { message } = App.useApp();
    const { t } = useTranslation();
    const { exporting, exportProjects, canTransfer, transferHint } = useCanvasExport();
    const renameProject = useCanvasStore((state) => state.renameProject);
    const editing = useCanvasUiStore((state) => state.editingProjectId === project.id);
    const editingTitle = useCanvasUiStore((state) => (state.editingProjectId === project.id ? state.editingProjectTitle : ""));
    const selected = useCanvasUiStore((state) => state.selectedProjectIds.includes(project.id));
    const startEditing = useCanvasUiStore((state) => state.startEditingProject);
    const setEditingTitle = useCanvasUiStore((state) => state.setEditingProjectTitle);
    const stopEditing = useCanvasUiStore((state) => state.stopEditingProject);
    const toggleSelected = useCanvasUiStore((state) => state.toggleSelectedProjectId);
    const setDeleteIds = useCanvasUiStore((state) => state.setDeleteProjectIds);
    const savingTitleRef = useRef(false);
    const cancelledEditRef = useRef(false);
    const previewProject = useMemo(() => ({ id: project.id, nodes: project.previewNodes }), [project.id, project.previewNodes]);
    const updatedTitle = t("canvasB.folderCard.updatedTitle", { updated: formatAbsoluteDateTime(project.updatedAt), created: formatAbsoluteDateTime(project.createdAt) });
    const triggerOpen = () => {
        if (onOpen) onOpen(project.id);
        else onClick?.();
    };

    const saveTitle = async () => {
        if (cancelledEditRef.current) {
            cancelledEditRef.current = false;
            return;
        }
        if (savingTitleRef.current) return;
        const uiState = useCanvasUiStore.getState();
        if (uiState.editingProjectId !== project.id) return;
        const nextTitle = uiState.editingProjectTitle;
        savingTitleRef.current = true;
        stopEditing();
        try {
            const trimmed = nextTitle.trim();
            if (!trimmed || trimmed === project.title) return;
            if (!hasRemoteUserDataSyncSession()) {
                renameProject(project.id, nextTitle);
                return;
            }
            await loadCanvasProjectForEditing(project.id);
            renameProject(project.id, nextTitle);
            await saveRemoteUserDataNow(project.id);
        } catch (error) {
            message.error(error instanceof Error ? error.message : t("canvasB.common.renameFailed"));
        } finally {
            savingTitleRef.current = false;
        }
    };
    const exportProject = async () => {
        await exportProjects(
            async () => {
                const fullProject = await loadCanvasProjectForEditing(project.id);
                if (!fullProject) throw new Error(t("canvasB.folderCard.notFound"));
                return [fullProject];
            },
            project.title || t("canvasB.common.canvas"),
        );
    };

    const handleOpenKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
        if (event.target !== event.currentTarget) return;
        if (event.key === "Enter" || event.key === " ") {
            event.preventDefault();
            if (!editing && !opening) triggerOpen();
        }
    };

    return (
        <article className={cn("product-collection-card canvas-collection-card", selected && "is-selected", editing && "is-editing", opening && "is-opening")} onPointerEnter={onPrefetch} onPointerDown={onPrefetch} onFocusCapture={onPrefetch}>
            <div
                className="canvas-collection-open"
                role="button"
                tabIndex={0}
                aria-label={t("canvasB.folderCard.openCanvas", { title: project.title })}
                aria-busy={opening}
                onClick={() => !editing && !opening && triggerOpen()}
                onKeyDown={handleOpenKeyDown}
            >
                <div className="canvas-collection-preview">
                    <div className="canvas-collection-preview-media" aria-hidden="true">
                        <ProjectPreview project={previewProject} preferLatestImage quiet mosaic />
                    </div>
                    <span className="canvas-collection-badge" title={t("canvasB.folderCard.nodeCount", { count: project.nodeCount })}>
                        <Layers3 aria-hidden="true" />
                        <span>{project.nodeCount}</span>
                        <span className="sr-only">{t("canvasB.folderCard.nodesSuffix")}</span>
                    </span>
                    {opening ? (
                        <div className="canvas-collection-opening">
                            <LoaderCircle className="size-5 animate-spin" aria-hidden="true" />
                            <span>正在打开</span>
                        </div>
                    ) : null}
                </div>
                <div className="canvas-collection-body">
                    <div className="canvas-collection-heading-row">
                        {editing ? (
                            <Input
                                className="canvas-collection-title-input"
                                size="small"
                                value={editingTitle}
                                aria-label={t("canvasB.folderCard.canvasName")}
                                onChange={(event) => setEditingTitle(event.target.value)}
                                onClick={(event) => event.stopPropagation()}
                                onBlur={() => void saveTitle()}
                                onKeyDown={(event) => {
                                    if (event.key === "Enter") {
                                        event.preventDefault();
                                        void saveTitle();
                                    }
                                    if (event.key === "Escape") {
                                        cancelledEditRef.current = true;
                                        stopEditing();
                                    }
                                }}
                                autoFocus
                            />
                        ) : (
                            <span className="canvas-collection-title" title={project.title}>
                                {project.title}
                            </span>
                        )}
                    </div>
                    <div className="canvas-collection-footer">
                        <span className={cn("canvas-collection-project", !projectName && "is-free")} title={projectName ? t("canvasB.folderCard.belongsToProject", { name: projectName }) : t("canvasB.folderCard.freeCanvasHint")}>
                            {projectName ? <FolderKanban aria-hidden="true" /> : <Shapes aria-hidden="true" />}
                            <span>{projectName || t("canvasB.folderCard.freeCanvas")}</span>
                        </span>
                        <time className="canvas-collection-updated" dateTime={project.updatedAt} title={updatedTitle}>
                            <Clock3 aria-hidden="true" />
                            {formatRelativeTime(project.updatedAt)}
                        </time>
                    </div>
                </div>
            </div>

            {!editing ? (
                <button
                    type="button"
                    className="product-icon-button canvas-collection-rename"
                    aria-label={t("canvasB.folderCard.renameTitle", { title: project.title })}
                    title={t("canvasB.common.rename")}
                    onClick={(event) => {
                        event.stopPropagation();
                        cancelledEditRef.current = false;
                        startEditing(project.id, project.title);
                    }}
                >
                    <Pencil />
                </button>
            ) : null}

            <span className={cn("canvas-collection-select", selected && "is-visible")} onClick={(event) => event.stopPropagation()}>
                <input type="checkbox" checked={selected} onChange={(event) => toggleSelected(project.id, event.target.checked)} aria-label={t("canvasB.folderCard.selectTitle", { title: project.title })} />
            </span>

            <div className="canvas-collection-actions" onClick={(event) => event.stopPropagation()}>
                <Dropdown
                    trigger={["click"]}
                    placement="bottomRight"
                    menu={{
                        onClick: ({ domEvent }) => domEvent.stopPropagation(),
                        items: [
                            {
                                key: "rename",
                                icon: <Pencil className="size-3.5" />,
                                label: t("canvasB.common.rename"),
                                onClick: () => {
                                    cancelledEditRef.current = false;
                                    startEditing(project.id, project.title);
                                },
                            },
                            { key: "export", icon: <Download className="size-3.5" />, label: <span title={transferHint}>{t("canvasB.folderCard.exportCanvas")}</span>, disabled: exporting || !canTransfer, onClick: () => void exportProject() },
                            { type: "divider" },
                            { key: "delete", danger: true, icon: <Trash2 className="size-3.5" />, label: t("common.delete"), onClick: () => setDeleteIds([project.id]) },
                        ],
                    }}
                >
                    <button
                        type="button"
                        className="product-icon-button canvas-collection-more"
                        aria-label={t("canvasB.folderCard.canvasActions", { title: project.title })}
                        title={t("canvasB.common.moreActions")}
                        onClick={(event) => event.stopPropagation()}
                    >
                        <MoreHorizontal />
                    </button>
                </Dropdown>
            </div>
        </article>
    );
});
