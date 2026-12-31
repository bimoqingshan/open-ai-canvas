import { useInfiniteQuery } from "@tanstack/react-query";
import { useCallback, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { useDebouncedValue } from "@/hooks/use-debounced-value";
import { appQueryClient } from "@/lib/query-client";
import { useAssetStore, type Asset } from "@/stores/use-asset-store";
import { creationPickerMediaKinds, type CreationPickerMode } from "./creation-library";

const empty: Asset[] = [];

export function useCreationMentionLibrary(userId: string | undefined, mode: CreationPickerMode) {
    const { t } = useTranslation();
    const [search, setSearch] = useState<{ userId?: string; query: string } | null>(null);
    const onSearch = useCallback((query: string | null) => setSearch(query === null ? null : { userId, query }), [userId]);
    const query = search && search.userId === userId ? search.query : null;
    const keyword = useDebouncedValue(query?.trim() || "", 250);
    const open = query !== null;
    const local = useAssetStore((state) => (open ? state.assets : empty));
    const searching = open && keyword !== query.trim();
    const enabled = Boolean(userId) && open && !searching;
    const remote = useInfiniteQuery(
        {
            queryKey: ["asset-picker", userId, "mentions", enabled ? keyword : null],
            enabled,
            initialPageParam: 1,
            queryFn: async ({ pageParam, signal }) => {
                const { loadAssetLibraryPage } = await import("@/services/user-data-sync");
                return loadAssetLibraryPage({ page: pageParam, pageSize: 40, status: "active", query: keyword, signal });
            },
            getNextPageParam: (page) => (page.hasMore ? page.page + 1 : undefined),
            gcTime: 0,
        },
        appQueryClient,
    );
    // 登录只同步增量。本机新素材和远端分页都可选，不把搜索结果回写到本机素材库。
    const items = useMemo(() => {
        if (!open) return empty;
        const allowed = creationPickerMediaKinds(mode);
        const byId = new Map(local.map((asset) => [asset.id, asset]));
        for (const page of remote.data?.pages || []) {
            for (const asset of page.assets) byId.set(asset.id, asset);
        }
        return [...byId.values()].filter((asset) => {
            if (asset.status === "archived" || asset.kind === "model" || asset.kind === "entity") return false;
            return asset.kind === "text" || allowed.includes(asset.kind);
        });
    }, [local, mode, open, remote.data]);
    const footer =
        !userId || !open ? null : searching || remote.isFetching ? (
            <div className="canvas-resource-mention-empty" role="status">
                {t("library.picker.loadingTitle")}
            </div>
        ) : remote.error || remote.hasNextPage ? (
            <button
                type="button"
                className="canvas-resource-mention-back"
                onMouseDown={(event) => event.preventDefault()}
                onClick={() => {
                    if (remote.isError && !remote.isFetchNextPageError) void remote.refetch();
                    else void remote.fetchNextPage();
                }}
            >
                {remote.error ? `${remote.error.message} · ${t("common.retry")}` : t("create.home.loadMore")}
            </button>
        ) : null;
    return { items, onSearch, footer };
}
