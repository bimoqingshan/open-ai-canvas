import { memo, useLayoutEffect, useMemo, useRef, useState } from "react";
import { useVirtualizer } from "@tanstack/react-virtual";
import { useTranslation } from "react-i18next";
import { AudioLines, Clock3, FileText, Image, Layers, Pencil, Search, X } from "lucide-react";

import { CanvasVideoPreviewImage } from "@/components/canvas/canvas-video-preview-image";
import { WorkspaceState } from "@/components/layout/workspace-state";
import { Select } from "@/components/ui/base/select";
import { canvasNodeMaterialSummary, canvasNodeSearchTimes } from "@/lib/canvas/canvas-node-search";
import { canvasNodeCreatedAt, canvasNodeUpdatedAt } from "@/lib/canvas/canvas-node-timestamps";
import type { AiConfig } from "@/stores/use-config-store";
import { getNodeListLabel } from "@/lib/canvas/node-registry";
import { CanvasNodeType, type CanvasNodeData } from "@/types/canvas";
import { currentLocale, translate } from "@/i18n";
import { Video as CanvasVideoIcon } from "lucide-react";

type NodeOrder = "updated" | "created" | "name" | "canvasOrder";

function nodeKind(node: CanvasNodeData) {
    return node.metadata?.workflowKind === "character" || node.metadata?.characterAssetId || node.metadata?.characterDefinition ? "character" : node.type;
}

function kindLabel(kind: ReturnType<typeof nodeKind>) {
    return kind === "character" ? translate("canvasC.workspaceAssets.character") : getNodeListLabel(kind);
}

export function CanvasWorkspaceNodeListPanel({
    nodes,
    config,
    results,
    query,
    deferredQuery,
    selectedNodeIds,
    onQueryChange,
    onFocus,
}: {
    nodes: CanvasNodeData[];
    config: AiConfig;
    results: CanvasNodeData[];
    query: string;
    deferredQuery: string;
    selectedNodeIds: Set<string>;
    onQueryChange: (value: string) => void;
    onFocus: (nodeId: string) => void;
}) {
    const { t } = useTranslation();
    const [kind, setKind] = useState<ReturnType<typeof nodeKind> | "all">("all");
    const [order, setOrder] = useState<NodeOrder>("updated");
    const kinds = useMemo(() => Array.from(new Set(nodes.map(nodeKind))), [nodes]);
    const filter = kind !== "all" && kinds.includes(kind) ? kind : "all";
    const keyword = deferredQuery.trim();
    const locale = currentLocale();
    const visible = useMemo(() => {
        let items = results;
        if (order === "canvasOrder" && keyword) {
            const matches = new Set(results.map((node) => node.id));
            items = nodes.filter((node) => matches.has(node.id));
        }
        if (filter !== "all") items = items.filter((node) => nodeKind(node) === filter);
        if (order === "canvasOrder" || (order === "updated" && keyword)) return items;
        if (order === "name") {
            const collator = new Intl.Collator(locale, { numeric: true });
            return items.toSorted((a, b) => collator.compare(a.title || kindLabel(nodeKind(a)), b.title || kindLabel(nodeKind(b))));
        }
        const time = order === "created" ? canvasNodeCreatedAt : canvasNodeUpdatedAt;
        return items
            .map((node) => ({ node, time: Date.parse(time(node) || "") || 0 }))
            .sort((a, b) => b.time - a.time)
            .map(({ node }) => node);
    }, [nodes, results, filter, order, keyword, locale]);
    const listContainerRef = useRef<HTMLDivElement>(null);
    const virtualizer = useVirtualizer({
        count: visible.length,
        getScrollElement: () => listContainerRef.current,
        estimateSize: () => 56,
        overscan: 8,
    });
    useLayoutEffect(() => {
        virtualizer.scrollToOffset(0);
    }, [virtualizer, filter, order, keyword]);
    return (
        <>
            <header className="flex h-12 shrink-0 items-center gap-2 border-b border-border px-2">
                <Layers className="size-3.5 shrink-0" />
                <span className="truncate text-xs font-semibold">{t("canvasC.nodeList.title")}</span>
                <span className="tabular-nums text-foreground/32">{nodes.length.toLocaleString(currentLocale())}</span>
            </header>
            <div className="shrink-0 border-b border-border/70 p-2">
                <label className="flex h-8 items-center gap-2 rounded-[var(--r-md)] bg-foreground/[.045] px-2 focus-within:ring-2 focus-within:ring-[var(--workspace-accent-soft)]">
                    <Search className="size-3.5 shrink-0 text-foreground/32" />
                    <input
                        value={query}
                        onChange={(event) => onQueryChange(event.target.value)}
                        className="min-w-0 flex-1 bg-transparent text-xs outline-none placeholder:text-foreground/28"
                        placeholder={t("canvasC.nodeList.searchPlaceholder")}
                        aria-label={t("canvasC.nodeList.searchLabel")}
                    />
                    {query ? (
                        <button type="button" onClick={() => onQueryChange("")} className="grid size-5 shrink-0 place-items-center rounded text-foreground/32 hover:bg-surface-hover hover:text-foreground" aria-label={t("canvasC.nodeList.clearSearch")}>
                            <X className="size-3" />
                        </button>
                    ) : null}
                </label>
                <div className="mt-2 grid grid-cols-2 gap-2">
                    <Select
                        size="small"
                        ariaLabel={t("canvasC.nodeList.filterType")}
                        value={filter}
                        onChange={setKind}
                        options={[{ value: "all", label: t("canvasC.nodeList.allTypes") }, ...kinds.map((type) => ({ value: type, label: kindLabel(type) }))]}
                    />
                    <Select size="small" ariaLabel={t("canvasC.nodeList.sortLabel")} value={order} onChange={setOrder} options={(["updated", "created", "name", "canvasOrder"] as const).map((value) => ({ value, label: t(`canvasC.nodeList.${value}`) }))} />
                </div>
                {keyword || filter !== "all" ? (
                    <div role="status" className="mt-1 px-0.5 text-[var(--fs-micro)] tabular-nums text-foreground/35">
                        {t("canvasC.nodeList.found", { count: visible.length.toLocaleString(locale) })}
                    </div>
                ) : null}
            </div>
            <div ref={listContainerRef} className="thin-scrollbar min-h-0 flex-1 overflow-y-auto overscroll-contain py-1" role="listbox" aria-label={t("canvasC.nodeList.listLabel")}>
                {visible.length ? (
                    <div className="relative w-full" style={{ height: `${virtualizer.getTotalSize()}px` }}>
                        {virtualizer.getVirtualItems().map((virtualRow) => {
                            const node = visible[virtualRow.index];
                            if (!node) return null;
                            return (
                                <div key={node.id} data-index={virtualRow.index} ref={virtualizer.measureElement} className="absolute left-0 top-0 w-full" style={{ transform: `translateY(${virtualRow.start}px)` }}>
                                    <CanvasNodeListItem node={node} config={config} active={selectedNodeIds.has(node.id)} onSelect={onFocus} />
                                </div>
                            );
                        })}
                    </div>
                ) : (
                    <WorkspaceState icon="canvas" compact title={t("canvasC.nodeList.emptyTitle")} description={t("canvasC.nodeList.emptyDescription")} />
                )}
            </div>
        </>
    );
}

const CanvasNodeListItem = memo(function CanvasNodeListItem({ node, config, active, onSelect }: { node: CanvasNodeData; config: AiConfig; active: boolean; onSelect: (nodeId: string) => void }) {
    const times = canvasNodeSearchTimes(node);
    const materialSummary = canvasNodeMaterialSummary(node, config);
    return (
        <button
            type="button"
            role="option"
            aria-selected={active}
            className="grid w-full grid-cols-[44px_minmax(0,1fr)] items-center gap-2 rounded-[var(--r-md)] px-2 py-2 text-left transition-[background-color,box-shadow] hover:bg-[var(--surface-hover)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary/35"
            style={{
                background: active ? "var(--surface-active)" : undefined,
                boxShadow: active ? "inset 0 0 0 1px color-mix(in srgb, var(--foreground) 10%, transparent)" : undefined,
            }}
            onClick={() => onSelect(node.id)}
        >
            <CanvasNodeListThumbnail node={node} />
            <span className="min-w-0 self-center">
                <span className="flex min-w-0 items-center gap-2">
                    <span className="min-w-0 truncate text-xs font-medium leading-4 text-foreground" title={node.title}>
                        {node.title || kindLabel(nodeKind(node))}
                    </span>
                </span>
                <span className="mt-0.5 block truncate text-[var(--fs-label)] leading-3 text-foreground/45" title={materialSummary}>
                    {materialSummary}
                </span>
                <span className="mt-0.5 flex min-w-0 items-center gap-1 text-[var(--fs-label)] leading-3 text-foreground/40">
                    <Clock3 className="size-2.5 shrink-0" />
                    <span className="mt-0.5 block text-[var(--fs-label)] tabular-nums text-foreground/35" title={fullTime(times.updatedAt)}>
                        {times.updatedLabel}
                    </span>
                </span>
            </span>
        </button>
    );
});

function CanvasNodeListThumbnail({ node }: { node: CanvasNodeData }) {
    const [failed, setFailed] = useState(false);
    const mediaSource =
        node.metadata?.drawingPreviewUrl ||
        node.metadata?.characterCoverUrl ||
        node.metadata?.folder?.themeCover ||
        (node.type === CanvasNodeType.Image || node.type === CanvasNodeType.Panorama || node.type === CanvasNodeType.ColorGrade ? node.metadata?.content : undefined);
    const commonClass = "h-9 w-11 rounded-[var(--r-sm)] border object-cover";
    const commonStyle = { borderColor: "color-mix(in srgb, var(--foreground) 9%, transparent)", background: "color-mix(in srgb, var(--foreground) 5%, transparent)" };

    if (node.type === CanvasNodeType.Video) {
        const fallback = (
            <span aria-hidden="true" className="grid h-9 w-11 place-items-center rounded-[var(--r-sm)] border text-foreground/48" style={commonStyle}>
                <CanvasVideoIcon className="size-3.5" />
            </span>
        );
        return <CanvasVideoPreviewImage node={node} alt="" width={44} height={36} loading="lazy" decoding="async" className={commonClass} style={commonStyle} fallback={fallback} />;
    }

    if (mediaSource && !failed) {
        return <img src={mediaSource} alt="" width={44} height={36} loading="lazy" decoding="async" className={commonClass} style={commonStyle} onError={() => setFailed(true)} />;
    }

    const textPreview = node.metadata?.previewContent || node.metadata?.composerContent || node.metadata?.prompt || node.metadata?.content;
    if (textPreview && (node.type === CanvasNodeType.Text || node.type === CanvasNodeType.Script)) {
        return (
            <span aria-hidden="true" className="line-clamp-3 h-9 w-11 overflow-hidden rounded-[var(--r-sm)] border px-1 py-0.5 text-[7px] leading-[10px] text-foreground/55" style={commonStyle}>
                {textPreview}
            </span>
        );
    }

    return (
        <span aria-hidden="true" className="grid h-9 w-11 place-items-center rounded-[var(--r-sm)] border text-foreground/48" style={commonStyle}>
            {node.type === CanvasNodeType.Image || node.type === CanvasNodeType.Panorama ? (
                <Image className="size-3.5" />
            ) : node.type === CanvasNodeType.Video ? (
                <CanvasVideoIcon className="size-3.5" />
            ) : node.type === CanvasNodeType.Audio ? (
                <AudioLines className="size-3.5" />
            ) : node.type === CanvasNodeType.Drawing ? (
                <Pencil className="size-3.5" />
            ) : (
                <FileText className="size-3.5" />
            )}
        </span>
    );
}

function fullTime(value?: string) {
    if (!value) return translate("canvasC.nodeList.timeUnknown");
    return new Date(value).toLocaleString(currentLocale(), { hour12: false });
}
