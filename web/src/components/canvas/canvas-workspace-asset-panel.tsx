import { lazy, Suspense, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { useTranslation } from "react-i18next";
import { useVirtualizer } from "@tanstack/react-virtual";
import { App, Button, Modal } from "antd";
import { onlineManager, skipToken, useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { AudioLines, FileText, Images, Plus, RefreshCw, RotateCcw } from "lucide-react";
import { CachedResourceImage } from "@/components/cached-resource-image";
import { WorkspaceNoResultsState, WorkspaceState } from "@/components/layout/workspace-state";
import { ARK_ASSET_CATEGORY, ASSET_CATEGORIES, ASSET_CATEGORY_LABELS, defaultAssetCategoryForKind, type AssetCategory } from "@/lib/asset-category";
import { assertCurrentUserSession, captureUserSession, isUserSessionInvalidated } from "@/lib/user-scope";
import { workspaceTeamId } from "@/lib/workspace-routes";
import { ApiError } from "@/services/api/request";
import { resourceStorageLabel } from "@/lib/canvas/resource-storage-status";
import { loadAssetLibraryPage } from "@/services/user-data-sync";
import { fetchOfficialAssetReference, fetchOfficialAssets, type OfficialAsset } from "@/services/api/official-assets";
import { resolveMediaUrl } from "@/services/file-storage";
import { resourceFileUrl } from "@/services/api/resources";
import { CanvasNodeType, type CanvasNodeData } from "@/types/canvas";
const CanvasCharacterReferenceModal = lazy(() => import("./canvas-character-reference-modal").then((m) => ({ default: m.CanvasCharacterReferenceModal })));
import { useUserStore } from "@/stores/use-user-store";
import { useAssetStore, type Asset, type AssetKind } from "@/stores/use-asset-store";
import { assetPickerSelectionToInsertPayloads, officialAssetToInsertPayload, type InsertAssetPayload } from "@/lib/canvas/asset-insert-payloads";
import { Select } from "@/components/ui/base/select";
import { CanvasWorkspacePersonalAssetPreview, personalAssetIcon } from "./canvas-workspace-personal-asset-preview";
import { CanvasWorkspaceVideoThumbnail } from "./canvas-workspace-video-thumbnail";

const categories: AssetCategory[] = ["material", ...ASSET_CATEGORIES.filter((id) => id !== "material" && (id !== ARK_ASSET_CATEGORY || !workspaceTeamId))];

function OfficialAssetPreview({ asset, scope, onClose }: { asset: OfficialAsset; scope: string; onClose: () => void }) {
    const reference = useQuery({
        queryKey: ["canvas-official-asset-preview", scope, asset.id],
        queryFn: ({ signal }) => fetchOfficialAssetReference(asset.id, signal),
        retry: false,
    });
    const loaded = reference.isSuccess ? reference.data : undefined;
    const media = useQuery({
        queryKey: ["canvas-official-asset-preview-media", scope, asset.id, loaded?.storageKey],
        queryFn: () => resolveMediaUrl(loaded!.storageKey, ""),
        enabled: Boolean(loaded?.storageKey && (asset.mediaType === "video" || asset.mediaType === "audio")),
        retry: false,
    });
    const playable = asset.mediaType === "video" || asset.mediaType === "audio";
    const loading = reference.isLoading || (playable && Boolean(loaded?.storageKey) && media.isLoading);
    const character = loaded?.character;
    const images = character?.representations || [];
    const cover =
        images.find((item) => item.role === "turnaround_sheet" && item.resourceId) ||
        images.find((item) => item.role === "primary" && item.resourceId) ||
        images.find((item) => item.role === "front" && item.resourceId) ||
        images.find((item) => item.resourceId);
    const characterNode: CanvasNodeData | null =
        asset.mediaType === "entity" && character
            ? {
                  id: `official-preview-${asset.id}`,
                  type: CanvasNodeType.Text,
                  title: loaded?.title || asset.title,
                  position: { x: 0, y: 0 },
                  width: 0,
                  height: 0,
                  metadata: {
                      officialAssetId: asset.id,
                      characterName: reference.data?.title || asset.title,
                      characterDefinition: character.definition,
                      characterCoverUrl: cover?.resourceId ? resourceFileUrl(cover.resourceId) : asset.coverStorageKey,
                      characterVoiceName: character.voice?.profile?.name,
                      characterVoiceSampleResourceId: character.voice?.profile?.sampleResourceId,
                  },
              }
            : null;
    if (characterNode) {
        return (
            <Suspense fallback={null}>
                <CanvasCharacterReferenceModal node={characterNode} open onClose={onClose} />
            </Suspense>
        );
    }
    return (
        <Modal open title={asset.title || "素材预览"} footer={null} onCancel={onClose} destroyOnHidden>
            {loading ? <p role="status">正在加载素材…</p> : null}
            {reference.isError || media.isError || (playable && media.isSuccess && !media.data) ? <p role="alert">无法加载素材，请检查文件是否可访问。</p> : null}
            {loaded && asset.mediaType === "entity" && !character ? <p role="alert">角色卡资料不完整，无法预览详情。</p> : null}
            {loaded && asset.mediaType === "image" ? (
                <div className="flex min-h-32 justify-center">
                    <CachedResourceImage
                        src={loaded.storageKey || asset.coverStorageKey}
                        storageKey={loaded.storageKey || asset.coverStorageKey}
                        alt={asset.title}
                        eager
                        className="max-h-[65vh] max-w-full object-contain"
                        fallback={<p role="alert">图片资源不可用</p>}
                    />
                </div>
            ) : null}
            {loaded && media.isSuccess && media.data && asset.mediaType === "video" ? <video aria-label={asset.title} controls playsInline preload="metadata" src={media.data} className="max-h-[65vh] max-w-full" /> : null}
            {loaded && media.isSuccess && media.data && asset.mediaType === "audio" ? <audio aria-label={asset.title} controls preload="metadata" src={media.data} className="w-full" /> : null}
            {loaded && !loading && !loaded.storageKey && asset.mediaType !== "entity" ? <p role="alert">素材资源不可用</p> : null}
        </Modal>
    );
}

type PanelProps = { onInsert: (payloads: InsertAssetPayload[]) => Promise<unknown>; onManage: () => void; onProjectAssets?: () => void };

function accessDenied(error: unknown) {
    return error instanceof ApiError && (error.status === 401 || error.status === 403 || error.code === 401 || error.code === 403 || error.reason === "forbidden" || error.reason === "unauthorized");
}

export function CanvasWorkspaceAssetPanel(props: PanelProps) {
    const userId = useUserStore((state) => state.user?.id);
    const hydrated = useUserStore((state) => state.hydrated);
    const session = captureUserSession(true);
    if (!hydrated || isUserSessionInvalidated() || (userId && session.userId !== userId))
        return (
            <p role="status" className="p-3 text-sm">
                正在加载资产…
            </p>
        );
    if (!userId) return <p className="p-3 text-sm">登录后查看资产。</p>;
    return <AssetGallery key={session.scope} {...props} scope={session.scope} userId={userId} />;
}

function AssetGallery({ onInsert, onManage, onProjectAssets, scope, userId }: PanelProps & { scope: string; userId: string }) {
    const { t } = useTranslation();
    const { message } = App.useApp();
    const [category, setCategory] = useState<AssetCategory>("material");
    const [source, setSource] = useState<"personal" | "official">("personal");
    const [kind, setKind] = useState<"all" | Exclude<AssetKind, "model">>("all");
    const [input, setInput] = useState("");
    const [search, setSearch] = useState("");
    const [composing, setComposing] = useState(false);
    const searchRef = useRef<HTMLInputElement>(null);
    const [previewId, setPreviewId] = useState<string | null>(null);
    const [inserting, setInserting] = useState<string | null>(null);
    const personal = source === "personal";
    // 切换分类、关键词或关闭侧栏会换掉列表查询。拒绝访问后，在同一空间成功重读前不能通过换筛选回读个人缓存。
    const client = useQueryClient();
    const blockedKey = ["canvas-workspace-assets-blocked", scope];
    const { data: blocked } = useQuery<boolean>({ queryKey: blockedKey, queryFn: skipToken, gcTime: Infinity });
    useEffect(() => {
        if (composing || input.trim() === search) return;
        const timer = window.setTimeout(() => setSearch(input.trim()), 250);
        return () => window.clearTimeout(timer);
    }, [input, search, composing]);
    const query = useInfiniteQuery({
        queryKey: ["canvas-workspace-assets", scope, category, kind, search],
        initialPageParam: 1,
        queryFn: async ({ signal, pageParam }) => {
            try {
                const result = await loadAssetLibraryPage({ page: pageParam, pageSize: 40, category, kind: kind === "all" ? undefined : kind, status: "active", query: search, signal });
                if (client.getQueryData(blockedKey)) client.setQueryData(blockedKey, false);
                return result;
            } catch (error) {
                if (accessDenied(error)) client.setQueryData(blockedKey, true);
                throw error;
            }
        },
        getNextPageParam: (page, pages) => (pages.reduce((count, item) => count + item.assets.length, 0) < page.total ? pages.length + 1 : undefined),
        enabled: personal,
        retry: false,
    });
    const officialQuery = useInfiniteQuery({
        queryKey: ["canvas-workspace-official-assets", scope, category, kind, search],
        initialPageParam: 1,
        queryFn: ({ signal, pageParam }) =>
            fetchOfficialAssets(
                {
                    page: pageParam,
                    pageSize: 40,
                    q: search || undefined,
                    mediaType: kind === "text" ? "all" : kind,
                    category,
                },
                signal,
            ),
        getNextPageParam: (page) => (page.hasMore ? page.page + 1 : undefined),
        enabled: !personal,
        retry: false,
    });
    const active = personal ? query : officialQuery;
    const error = active.error;
    const denied = accessDenied(error) || (personal && blocked === true);
    useEffect(() => {
        if (denied) setPreviewId(null);
    }, [denied]);
    const online = useSyncExternalStore(
        onlineManager.subscribe,
        () => onlineManager.isOnline() && navigator.onLine !== false,
        () => true,
    );
    const disconnected = !denied && (!online || active.isPaused || (error instanceof ApiError && error.status === undefined && error.code === undefined && error.retryable));
    // 分页数据不会写入素材 store。只有个人空间断网时才合并本账号已恢复的本地记录。
    const showCache = disconnected && personal && !workspaceTeamId && scope === userId;
    const local = useAssetStore((state) => (showCache && state.hydrated ? state.assets : undefined));
    const assets = useMemo(() => {
        if (!personal || denied || (disconnected && !showCache)) return [];
        const loaded = query.data?.pages.flatMap((page) => page.assets) ?? [];
        if (!local) return loaded;
        const cached = new Map(loaded.map((asset) => [asset.id, asset]));
        for (const asset of local) cached.set(asset.id, asset);
        const term = search.toLocaleLowerCase();
        return [...cached.values()].filter((asset) => {
            if (asset.status === "archived" || (asset.category || defaultAssetCategoryForKind(asset.kind)) !== category || (kind !== "all" && asset.kind !== kind)) return false;
            return !term || [asset.title, ...asset.tags].some((text) => text.toLocaleLowerCase().includes(term));
        });
    }, [personal, denied, disconnected, showCache, query.data, local, category, kind, search]);
    const officialAssets = !personal && !denied && !disconnected ? (officialQuery.data?.pages.flatMap((page) => page.items) ?? []) : [];
    const listScrollRef = useRef<HTMLDivElement>(null);
    const activeItems = personal ? assets : officialAssets;
    const preview = previewId && activeItems.find((item) => item.id === previewId);
    const virtualizer = useVirtualizer({
        count: activeItems.length,
        getScrollElement: () => listScrollRef.current,
        estimateSize: () => 60,
        overscan: 6,
    });
    const insert = async (asset: Asset | OfficialAsset) => {
        if (inserting || denied) return;
        setInserting(asset.id);
        try {
            const session = captureUserSession();
            if (session.scope !== scope) return;
            const payloads =
                "mediaType" in asset
                    ? [await officialAssetToInsertPayload(asset)]
                    : await assetPickerSelectionToInsertPayloads([asset.id], [{ id: asset.id, title: asset.title, category: asset.category || defaultAssetCategoryForKind(asset.kind), kindLabel: asset.kind, asset }]);
            assertCurrentUserSession(session);
            if (!useUserStore.getState().hydrated || useUserStore.getState().user?.id !== userId) return;
            await onInsert(payloads);
            if ("mediaType" in asset) message.success("官方素材已直接引用到画布");
        } catch (error) {
            message.error(error instanceof Error ? error.message : "插入素材失败");
        } finally {
            setInserting(null);
        }
    };
    const displayedTotal = denied || disconnected ? activeItems.length : (active.data?.pages[0]?.total ?? 0);
    const filtered = Boolean(search) || kind !== "all";
    const canReset = filtered || Boolean(input);
    const clearFilters = () => {
        setInput("");
        setSearch("");
        setKind("all");
        searchRef.current?.focus({ preventScroll: true });
    };
    return (
        <>
            <header className="flex h-12 shrink-0 items-center gap-2 border-b border-border px-3">
                <Images className="size-4" />
                <strong className="text-sm">资产</strong>
                <span className="text-muted-foreground">{displayedTotal}</span>
            </header>
            <div className="sidebar-subtabs border-b border-border p-2" role="tablist" aria-label="资产来源">
                <button type="button" className={source === "personal" ? "active" : ""} aria-selected={source === "personal"} role="tab" onClick={() => setSource("personal")}>
                    个人资产
                </button>
                {category !== ARK_ASSET_CATEGORY ? (
                    <button
                        type="button"
                        className={source === "official" ? "active" : ""}
                        aria-selected={source === "official"}
                        role="tab"
                        onClick={() => {
                            if (kind === "text") setKind("all");
                            setSource("official");
                        }}
                    >
                        官方素材
                    </button>
                ) : null}
            </div>
            <div className="sidebar-subtabs shrink-0 border-b border-border p-2" role="group" aria-label={t("library.assets.page.filters")}>
                {categories.map((id) => (
                    <button
                        key={id}
                        type="button"
                        className={category === id ? "active whitespace-nowrap" : "whitespace-nowrap"}
                        aria-pressed={category === id}
                        onClick={() => {
                            setCategory(id);
                            if (id === ARK_ASSET_CATEGORY) setSource("personal");
                        }}
                    >
                        {ASSET_CATEGORY_LABELS[id]}
                    </button>
                ))}
            </div>
            <div
                className="space-y-2 border-b border-border p-3"
                onKeyDown={(event) => {
                    if (event.key !== "Escape" || event.defaultPrevented) return;
                    if (composing || event.nativeEvent.isComposing || event.keyCode === 229 || event.repeat || (event.target as HTMLElement).getAttribute("aria-expanded") === "true") {
                        event.stopPropagation();
                        return;
                    }
                    if (!canReset) return;
                    event.preventDefault();
                    event.stopPropagation();
                    clearFilters();
                }}
            >
                <div className="flex items-center justify-between gap-2">
                    <Select
                        ariaLabel="素材类型"
                        value={kind}
                        onChange={setKind}
                        options={[
                            { value: "all", label: "全部" },
                            { value: "image", label: "图片" },
                            { value: "video", label: "视频" },
                            { value: "audio", label: "音频" },
                            { value: "entity", label: t("canvasC.workspaceAssets.character") },
                            ...(personal ? [{ value: "text", label: "文本" }] : []),
                        ]}
                    />
                    <div className="flex shrink-0 items-center">
                        {canReset ? <Button type="text" aria-label={t("account.layout.state.clearFilters")} title={t("account.layout.state.clearFilters")} icon={<RotateCcw className="size-4" />} onClick={clearFilters} /> : null}
                        <Button type="text" aria-label="刷新资产" loading={active.isFetching} icon={<RefreshCw className="size-4" />} onClick={() => void active.refetch()} />
                    </div>
                </div>
                <input
                    ref={searchRef}
                    className="w-full rounded-md border border-border bg-transparent px-2 py-2 text-sm"
                    aria-label="搜索资产名称或标签"
                    placeholder="搜索名称/标签"
                    value={input}
                    onChange={(event) => setInput(event.target.value)}
                    onCompositionStart={() => setComposing(true)}
                    onCompositionEnd={() => setComposing(false)}
                />
            </div>
            <div ref={listScrollRef} className="thin-scrollbar min-h-0 flex-1 overflow-y-auto overscroll-contain p-2">
                {denied || disconnected || active.isError ? (
                    <div role="alert" className="p-3 text-sm">
                        {denied ? t("canvasC.workspaceAssets.denied") : showCache ? t(assets.length ? "canvasC.workspaceAssets.cached" : "canvasC.workspaceAssets.noCache") : disconnected ? t("canvasC.workspaceAssets.disconnected") : error?.message}
                        <Button onClick={() => void active.refetch()}>重试</Button>
                    </div>
                ) : active.isPending ? (
                    <p role="status" className="p-3 text-sm">
                        正在加载资产…
                    </p>
                ) : null}
                {activeItems.length ? (
                    <div className="relative w-full" style={{ height: `${virtualizer.getTotalSize()}px` }}>
                        {virtualizer.getVirtualItems().map((virtualRow) => {
                            if (source === "official") {
                                const asset = officialAssets[virtualRow.index];
                                if (!asset) return null;
                                return (
                                    <div key={asset.id} data-index={virtualRow.index} ref={virtualizer.measureElement} className="absolute left-0 top-0 w-full" style={{ transform: `translateY(${virtualRow.start}px)` }}>
                                        <div className="group flex items-center gap-2 rounded-md p-2 hover:bg-surface-hover">
                                            <button type="button" className="flex min-w-0 flex-1 items-center gap-2 text-left" aria-label={`预览素材：${asset.title}`} onClick={() => setPreviewId(asset.id)}>
                                                <span className="grid h-11 w-14 shrink-0 place-items-center overflow-hidden rounded-md border border-border">
                                                    {asset.mediaType === "audio" ? (
                                                        <AudioLines className="size-4 text-muted-foreground" />
                                                    ) : asset.mediaType === "video" ? (
                                                        <CanvasWorkspaceVideoThumbnail coverStorageKey={asset.coverStorageKey} videoStorageKey={asset.coverStorageKey} />
                                                    ) : (
                                                        <CachedResourceImage
                                                            src={asset.coverStorageKey}
                                                            storageKey={asset.coverStorageKey}
                                                            variant="thumbnail"
                                                            alt=""
                                                            className="h-full w-full object-cover"
                                                            fallback={<FileText className="size-4 text-muted-foreground" />}
                                                        />
                                                    )}
                                                </span>
                                                <span className="min-w-0 flex-1">
                                                    <span className="block truncate text-sm" title={asset.title}>
                                                        {asset.title}
                                                    </span>
                                                    <span className="block truncate text-xs text-muted-foreground">{{ video: "视频", audio: "音频", entity: "角色卡", image: "图片" }[asset.mediaType]} · 官方素材</span>
                                                </span>
                                            </button>
                                            <Button
                                                type="text"
                                                size="small"
                                                aria-label={`插入画布：${asset.title}`}
                                                title="插入画布"
                                                disabled={Boolean(inserting)}
                                                loading={inserting === asset.id}
                                                icon={<Plus className="size-4" />}
                                                onClick={() => void insert(asset)}
                                            />
                                        </div>
                                    </div>
                                );
                            }
                            const asset = assets[virtualRow.index];
                            if (!asset) return null;
                            const insertable = asset.kind !== "model" && (asset.kind !== "entity" || (!workspaceTeamId && !disconnected));
                            const KindIcon = personalAssetIcon(asset.kind);
                            const coverStorageKey = asset.kind === "entity" ? asset.data.coverStorageKey : asset.kind === "image" ? asset.data.storageKey : undefined;
                            const cover = asset.coverUrl || (asset.kind === "image" ? asset.data.dataUrl : "") || coverStorageKey || "";
                            return (
                                <div key={asset.id} data-index={virtualRow.index} ref={virtualizer.measureElement} className="absolute left-0 top-0 w-full" style={{ transform: `translateY(${virtualRow.start}px)` }}>
                                    <div className="group flex items-center gap-2 rounded-md p-2 hover:bg-surface-hover">
                                        <button type="button" className="flex min-w-0 flex-1 items-center gap-2 text-left" aria-label={`预览素材：${asset.title}`} onClick={() => setPreviewId(asset.id)}>
                                            <span className="grid h-11 w-14 shrink-0 place-items-center overflow-hidden rounded-md border border-border">
                                                {asset.kind === "video" ? (
                                                    <CanvasWorkspaceVideoThumbnail cover={asset.coverUrl && asset.coverUrl !== asset.data.url ? asset.coverUrl : undefined} videoStorageKey={asset.data.storageKey} videoUrl={asset.data.url} />
                                                ) : (
                                                    <CachedResourceImage src={cover} storageKey={coverStorageKey} variant="thumbnail" alt="" className="h-full w-full object-cover" fallback={<KindIcon className="size-4 text-muted-foreground" />} />
                                                )}
                                            </span>
                                            <span className="min-w-0 flex-1">
                                                <span className="block truncate text-sm" title={asset.title}>
                                                    {asset.title}
                                                </span>
                                                <span className="block truncate text-xs text-muted-foreground">
                                                    {asset.kind === "entity" ? "角色卡" : resourceStorageLabel("storageKey" in asset.data ? asset.data.storageKey : undefined)}
                                                    {asset.tags?.length ? ` · ${asset.tags[0]}` : ""}
                                                </span>
                                            </span>
                                        </button>
                                        <Button
                                            type="text"
                                            size="small"
                                            aria-label={`插入画布：${asset.title}`}
                                            title={insertable ? "插入画布" : disconnected && asset.kind === "entity" ? t("canvasC.workspaceAssets.disconnected") : "此类型请在素材库中查看"}
                                            disabled={!insertable || Boolean(inserting)}
                                            loading={inserting === asset.id}
                                            icon={<Plus className="size-4" />}
                                            onClick={() => void insert(asset)}
                                        />
                                    </div>
                                </div>
                            );
                        })}
                    </div>
                ) : null}
                {!denied && !disconnected && active.isSuccess && !activeItems.length ? (
                    filtered ? (
                        <div className="wrap-anywhere">
                            <WorkspaceNoResultsState icon="canvas" compact query={search} onClear={clearFilters} />
                        </div>
                    ) : (
                        <WorkspaceState icon="canvas" compact title={t("library.picker.emptyTitle")} description={t("library.picker.emptyDescription")} />
                    )
                ) : null}
                {!denied && !disconnected && active.hasNextPage ? (
                    <Button block loading={active.isFetchingNextPage} onClick={() => void active.fetchNextPage()}>
                        加载更多
                    </Button>
                ) : null}
            </div>
            {preview && ("mediaType" in preview ? <OfficialAssetPreview scope={scope} asset={preview} onClose={() => setPreviewId(null)} /> : <CanvasWorkspacePersonalAssetPreview asset={preview} onClose={() => setPreviewId(null)} />)}
            <footer className="flex shrink-0 gap-2 border-t border-border p-2">
                <Button size="small" onClick={onManage}>
                    管理素材
                </Button>
                {onProjectAssets ? (
                    <Button size="small" onClick={onProjectAssets}>
                        项目素材
                    </Button>
                ) : null}
            </footer>
        </>
    );
}
