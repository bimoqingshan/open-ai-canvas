import "@/styles/features/assets-library.css";
import { workspacePath, workspaceTeamId } from "@/lib/workspace-routes";
import { uploadImage } from "@/services/image-storage";
import { assetStorageUsageQueryKey, AssetStorageUsage } from "./asset-storage-usage";
import { readFileAsDataUrl, readImageMeta, formatBytes } from "@/lib/image-utils";
import { uploadMediaFile } from "@/services/file-storage";
import { exportAssets, readAssetPackage } from "./asset-transfer";
import { WorkspacePage, CollectionGrid, PaginationBar } from "@/components/layout/workspace-page";
import { Trash2, RotateCcw, Plus, Images, FolderOpen, FileUp, Upload, Download, MoreHorizontal, LayoutGrid, FolderPlus, PencilLine, AlertTriangle, ShieldCheck, ChevronDown, ListFilter } from "lucide-react";
import { ListSearchInput } from "@/components/ui/base/list-search-input";
import { CollectionToolbar } from "@/components/layout/collection-toolbar";
import { Select } from "@/components/ui/base/select";
import { AssetFilterGroup, AssetsBatchBar, AssetsEmptyState, AssetDrawer } from "./asset-library-panels";
import { DeleteButton } from "@/components/ui/base/buttons/delete-button";
import { cn } from "@/lib/utils";
import { WorkspaceErrorState, WorkspaceLoadingState, WorkspaceNoResultsState, WorkspaceState } from "@/components/layout/workspace-state";
import { MemoAssetCard } from "./asset-library-cards";
import { resourceStorageTitle, resourceStorageLabel } from "@/lib/canvas/resource-storage-status";
import { AssetBatchUploadModal } from "./asset-batch-upload-modal";
import { AssetRenameModal } from "./asset-rename-modal";
import { assetGridCardMinWidth, type AssetGridDensity, assetGridDensityOptions, parseAssetGridDensity } from "./asset-grid-density";
import { memo, useCallback, useEffect, useMemo, useRef, useState, type RefObject } from "react";
import { keepPreviousData, useQuery, useQueryClient } from "@tanstack/react-query";
import { Alert, App, Form, Popconfirm, Button, Checkbox, Dropdown, Input, Modal, Space, Tag, Typography, Progress } from "antd";
import { createOfficialAssetRecommendation } from "@/services/api/official-asset-recommendations";
import { ensureAssetAvailableForRecommendation } from "@/services/user-data-sync";
import { useNavigate } from "react-router";
import { useTranslation } from "react-i18next";
import { translate } from "@/i18n";
import { ArkCertifyModal } from "./ark-certify-modal";
import { arkPortraitOverviewQueryKey, getArkPortraitOverview } from "@/services/api/ark-portraits";
import { useArkLibraryReconcile } from "@/hooks/use-ark-library-reconcile";
import { useCopyText } from "@/hooks/use-copy-text";
import { useAssetBatchDownload } from "@/hooks/use-asset-batch-download";
import { resolveAssetMediaDownload } from "@/lib/asset-media-download";
import { useDebouncedValue } from "@/hooks/use-debounced-value";
import { arkLibraryProgressMap } from "@/lib/ark-assets";
import { ARK_ASSET_CATEGORY, ASSET_ASSIGNABLE_CATEGORY_OPTIONS, ASSET_CATEGORY_LABELS, ASSET_CATEGORY_OPTIONS, defaultAssetCategoryForKind, normalizeAssetCategory } from "@/lib/asset-category";
import { downloadAssetMedia } from "./asset-media-transfer";
import { flushAssetStorePersistence, useAssetStore, type AssetCategory, type AssetKind, type ImageAsset } from "@/stores/use-asset-store";
import { acknowledgeRemoteAssetFolderChange, loadAssetLibraryPage, loadAssetsForUse, saveRemoteUserDataNow, localSavedRemotePendingMessage, deleteAssetsWithRemoteSync, deleteAssetWithRemoteSync } from "@/services/user-data-sync";
import { useUserStore } from "@/stores/use-user-store";
import { createAssetFolder, deleteAssetFolder, listAssetFolders, listRemoteAssetsPage, updateAssetFolder, type AssetFolder, moveRemoteAssetsToFolder } from "@/services/api/user-data";
import { assetCountMap, assetSearchText, readAssetGridDensity, assetKindIcons, assetCategoryIcons } from "./asset-library-format";
import { ASSET_GRID_DENSITY_KEY, type LibraryAsset } from "./asset-library-format";
import { selectAssetIds } from "./asset-library-selection";
import { TeamAssetShareModal } from "@/components/assets/team-asset-share-modal";

export { ASSET_GRID_DENSITY_KEY, type LibraryAsset, assetKindIcons } from "./asset-library-format";

type AssetFormValues = {
    kind: AssetKind;
    category: AssetCategory;
    folderId?: string;
    title: string;
    coverUrl: string;
    tags: string[];
    source?: string;
    note?: string;
    content?: string;
    arkAssetId?: string;
};

type ImageDraft = ImageAsset["data"] | null;

const kindOptions = [
    {
        get label() {
            return translate("library.assets.kind.all");
        },
        value: "all",
    },
    {
        get label() {
            return translate("library.assets.kind.text");
        },
        value: "text",
    },
    {
        get label() {
            return translate("library.assets.kind.image");
        },
        value: "image",
    },
    {
        get label() {
            return translate("library.assets.kind.video");
        },
        value: "video",
    },
    {
        get label() {
            return translate("library.assets.kind.audio");
        },
        value: "audio",
    },
    {
        get label() {
            return translate("library.assets.kind.model");
        },
        value: "model",
    },
    {
        get label() {
            return translate("library.assets.kind.entity");
        },
        value: "entity",
    },
];

const categoryOptions = [
    {
        get label() {
            return translate("library.assets.allCategories");
        },
        value: "all",
    },
    ...ASSET_CATEGORY_OPTIONS,
];
// 方舟认证分类只能由认证结果写入：未认证素材从可选分类里排除，已认证素材只展示锁定的方舟认证分类。
const arkLockedCategoryOptions = [{ label: ASSET_CATEGORY_LABELS[ARK_ASSET_CATEGORY], value: ARK_ASSET_CATEGORY }];
const ASSET_LIBRARY_QUERY_KEY = ["asset-library"] as const;
const ASSET_FOLDER_QUERY_KEY = ["asset-folders"] as const;
type AssetFolderFilter = "all" | "uncategorized" | string;

const EMPTY_ASSETS: LibraryAsset[] = [];

export default function AssetsPage() {
    const { message } = App.useApp();
    const { t } = useTranslation();
    const navigate = useNavigate();
    const [certifyingAsset, setCertifyingAsset] = useState<ImageAsset | null>(null);
    const queryClient = useQueryClient();
    const copyText = useCopyText();
    const [form] = Form.useForm<AssetFormValues>();
    const coverInputRef = useRef<HTMLInputElement>(null);
    const imageInputRef = useRef<HTMLInputElement>(null);
    const assetInputRef = useRef<HTMLInputElement>(null);
    const modelInputRef = useRef<HTMLInputElement>(null);
    const userId = useUserStore((state) => state.user?.id || "");
    const addAsset = useAssetStore((state) => state.addAsset);
    const updateAsset = useAssetStore((state) => state.updateAsset);
    const teamsEnabled = useUserStore((state) => state.features.teamsEnabled) && !workspaceTeamId;
    const retentionDays = useUserStore((state) => (workspaceTeamId ? 0 : (state.runtimeLimits.recycleBinRetentionDays ?? 30)));
    // 方舟审核由服务端定时刷新；有审核中的素材时降频轮询概览，让认证角标跟上结果。
    const arkQuery = useQuery({
        queryKey: arkPortraitOverviewQueryKey,
        queryFn: ({ signal }) => getArkPortraitOverview(signal),
        enabled: Boolean(userId) && !workspaceTeamId,
        staleTime: 60_000,
        refetchInterval: (query) => (query.state.data?.groups.some((group) => group.owned && group.assets.some((asset) => asset.status === "processing")) ? 30_000 : false),
    });
    const arkEnabled = Boolean(arkQuery.data?.enabled);
    const arkProgress = useMemo(() => arkLibraryProgressMap(arkQuery.data), [arkQuery.data]);
    useArkLibraryReconcile(arkQuery.data);
    const [viewMode, setViewMode] = useState<"library" | "trash">("library");
    const [keyword, setKeyword] = useState("");
    const [kindFilter, setKindFilter] = useState<AssetKind | "all">("all");
    const [categoryFilter, setCategoryFilter] = useState<AssetCategory | "all">("all");
    const [folderFilter, setFolderFilter] = useState<AssetFolderFilter>("all");
    const [filtersExpanded, setFiltersExpanded] = useState(false);
    const [page, setPage] = useState(1);
    const [pageSize, setPageSize] = useState(40);
    const [gridDensity, setGridDensity] = useState<AssetGridDensity>(readAssetGridDensity);
    const [editingAsset, setEditingAsset] = useState<LibraryAsset | null>(null);
    const [renamingAsset, setRenamingAsset] = useState<LibraryAsset | null>(null);
    const [isAssetOpen, setIsAssetOpen] = useState(false);
    const [previewAsset, setPreviewAsset] = useState<LibraryAsset | null>(null);
    const [deletingAsset, setDeletingAsset] = useState<LibraryAsset | null>(null);
    const [archivingAsset, setArchivingAsset] = useState<LibraryAsset | null>(null);
    const [selectedIds, setSelectedIds] = useState<string[]>([]);
    const [teamShareIds, setTeamShareIds] = useState<string[] | null>(null);
    const [selecting, setSelecting] = useState(false);
    const selectionAnchor = useRef<string | undefined>(undefined);
    const editRequestSeqRef = useRef(0);
    const [batchMutating, setBatchWorking] = useState(false);
    const { downloading, download } = useAssetBatchDownload(viewMode);
    const batchWorking = batchMutating || downloading;
    const [batchDeleteOpen, setBatchDeleteOpen] = useState(false);
    const [batchArchiveOpen, setBatchArchiveOpen] = useState(false);
    const [batchUploadOpen, setBatchUploadOpen] = useState(false);
    const [folderEditor, setFolderEditor] = useState<AssetFolder | "new" | null>(null);
    const [folderName, setFolderName] = useState("");
    const [folderSaving, setFolderSaving] = useState(false);
    const [recommendAsset, setRecommendAsset] = useState<LibraryAsset | null>(null);
    const [recommendConsent, setRecommendConsent] = useState(false);
    const [recommendNote, setRecommendNote] = useState("");
    const [recommendSaving, setRecommendSaving] = useState(false);

    const [formKind, setFormKind] = useState<AssetKind>("text");
    const [imageDraft, setImageDraft] = useState<ImageDraft>(null);
    const [imageFile, setImageFile] = useState<File | null>(null);
    const [imageUploading, setImageUploading] = useState(false);
    const [imageUploadProgress, setImageUploadProgress] = useState<{ phase: "uploading" | "confirming"; percent?: number } | null>(null);
    const debouncedKeyword = useDebouncedValue(keyword.trim(), 250);

    const foldersQuery = useQuery({
        queryKey: [...ASSET_FOLDER_QUERY_KEY, userId],
        queryFn: ({ signal }) => listAssetFolders(signal),
        enabled: Boolean(userId),
    });
    const folders = foldersQuery.data?.folders || [];

    const assetPageQuery = useQuery({
        queryKey: [...ASSET_LIBRARY_QUERY_KEY, userId, page, pageSize, viewMode, kindFilter, categoryFilter, folderFilter, debouncedKeyword],
        queryFn: ({ signal }) =>
            loadAssetLibraryPage({
                page,
                pageSize,
                status: viewMode === "trash" ? "archived" : "active",
                kind: kindFilter === "all" ? undefined : kindFilter,
                category: categoryFilter === "all" ? undefined : categoryFilter,
                folderId: folderFilter !== "all" && folderFilter !== "uncategorized" ? folderFilter : undefined,
                uncategorized: folderFilter === "uncategorized",
                query: debouncedKeyword || undefined,
                signal,
            }),
        enabled: Boolean(userId),
        placeholderData: keepPreviousData,
    });

    // 远端成功且本页有可展示素材时直接走远端分页，跳过整库本地筛选与搜索文本拼接。
    const remotePageAssets = useMemo(() => assetPageQuery.data?.assets || [], [assetPageQuery.data?.assets]);
    const remoteTotal = assetPageQuery.data?.total ?? 0;
    const remoteReady = assetPageQuery.isSuccess && assetPageQuery.data !== undefined;
    const remotePageHasItems = remoteReady && remoteTotal > 0 && remotePageAssets.length > 0;
    const storeAssets = useAssetStore((state) => (userId && remotePageHasItems ? EMPTY_ASSETS : state.assets));
    const activeAssets = useMemo(() => storeAssets.filter((asset) => asset.status !== "archived"), [storeAssets]);
    const trashAssets = useMemo(() => storeAssets.filter((asset) => asset.status === "archived"), [storeAssets]);
    const validAssets = viewMode === "trash" ? trashAssets : activeAssets;
    const filteredAssets = useMemo(() => {
        if (remotePageHasItems) return [];
        const query = keyword.trim().toLowerCase();
        return validAssets.filter((asset) => {
            if (kindFilter !== "all" && asset.kind !== kindFilter) return false;
            if (categoryFilter !== "all" && (asset.category || "other") !== categoryFilter) return false;
            if (folderFilter === "uncategorized" && asset.folderId) return false;
            if (folderFilter !== "all" && folderFilter !== "uncategorized" && asset.folderId !== folderFilter) return false;
            if (!query) return true;
            return assetSearchText(asset).includes(query);
        });
    }, [remotePageHasItems, validAssets, keyword, kindFilter, categoryFilter, folderFilter]);

    const localVisibleAssets = useMemo(() => {
        if (remotePageHasItems) return [];
        const start = (page - 1) * pageSize;
        return filteredAssets.slice(start, start + pageSize);
    }, [remotePageHasItems, filteredAssets, page, pageSize]);
    // 远端成功且本页有可展示素材时用远端。真正的空结果保持空页。
    // 仅在「远端空、本地仍有筛选结果」或「远端总数>0 但本页全是被排除的 entity」时回退本地。
    const preferLocalUnsynced = !remotePageHasItems && remoteReady && remoteTotal === 0 && localVisibleAssets.length > 0;
    const remoteEntityOnlyPage = remoteReady && remotePageAssets.length === 0 && remoteTotal > 0;
    const useRemotePage = remotePageHasItems || (remoteReady && !preferLocalUnsynced && !remoteEntityOnlyPage && (remotePageAssets.length > 0 || remoteTotal === 0));
    const visibleAssets = useMemo(() => (useRemotePage ? remotePageAssets : localVisibleAssets), [useRemotePage, remotePageAssets, localVisibleAssets]);
    const visibleAssetIds = useMemo(() => visibleAssets.map((asset) => asset.id), [visibleAssets]);
    const selectedIdSet = useMemo(() => new Set(selectedIds), [selectedIds]);
    const hasUnselectedOnPage = visibleAssetIds.some((id) => !selectedIdSet.has(id));
    const selectionMode = selecting || selectedIds.length > 0;
    const totalAssets = useRemotePage ? remoteTotal : filteredAssets.length;
    const folderSelectOptions = useMemo(() => [{ label: t("library.assets.uncategorized"), value: "" }, ...folders.map((folder) => ({ label: folder.name, value: folder.id }))], [folders, t]);
    // 分页响应不会合并到本地素材库，三个维度的统计必须和当前列表使用同一来源。
    const facets = useRemotePage ? assetPageQuery.data : undefined;
    const kindCounts = useMemo(() => assetCountMap(kindOptions, facets?.kindCounts, validAssets, (asset) => asset.kind), [facets?.kindCounts, validAssets]);
    const categoryCounts = useMemo(() => assetCountMap(categoryOptions, facets?.categoryCounts, validAssets, (asset) => asset.category || "other"), [facets?.categoryCounts, validAssets]);
    const folderCounts = useMemo(() => assetCountMap(folderSelectOptions, facets?.folderCounts, validAssets, (asset) => asset.folderId || ""), [folderSelectOptions, facets?.folderCounts, validAssets]);
    const hasFilters = Boolean(keyword.trim() || kindFilter !== "all" || categoryFilter !== "all" || folderFilter !== "all");
    const waitingForResults = userId && !visibleAssets.length && (assetPageQuery.isFetching || debouncedKeyword !== keyword.trim());
    const resetFilters = () => {
        setKeyword("");
        setKindFilter("all");
        setCategoryFilter("all");
        setFolderFilter("all");
        setPage(1);
    };
    const filterSummary = [
        viewMode === "trash" && t("library.picker.recycleBin"),
        kindFilter !== "all" && kindOptions.find((option) => option.value === kindFilter)?.label,
        categoryFilter !== "all" && categoryOptions.find((option) => option.value === categoryFilter)?.label,
        folderFilter === "uncategorized" ? t("library.assets.uncategorized") : folders.find((folder) => folder.id === folderFilter)?.name,
    ]
        .filter(Boolean)
        .join(" · ");
    const [assetSaving, setAssetSaving] = useState(false);
    const folderSavingRef = useRef(false);
    const assetSavingRef = useRef(false);
    const recommendSavingRef = useRef(false);
    const trashCountQuery = useQuery({
        queryKey: [...ASSET_LIBRARY_QUERY_KEY, "trash-count", userId],
        queryFn: ({ signal }) => listRemoteAssetsPage({ page: 1, pageSize: 1, status: "archived", signal }),
        enabled: Boolean(userId),
        staleTime: 30_000,
    });
    const activeCountQuery = useQuery({
        queryKey: [...ASSET_LIBRARY_QUERY_KEY, "active-count", userId],
        queryFn: ({ signal }) => listRemoteAssetsPage({ page: 1, pageSize: 1, status: "active", signal }),
        enabled: Boolean(userId) && viewMode === "trash",
        staleTime: 30_000,
    });
    const sidebarActiveCount = viewMode === "library" ? kindCounts.get("all") : (activeCountQuery.data?.total ?? activeAssets.length);
    const sidebarTrashCount = viewMode === "trash" ? kindCounts.get("all") : (trashCountQuery.data?.total ?? trashAssets.length);

    useEffect(() => {
        if (assetPageQuery.isPlaceholderData) return;
        const maxPage = Math.max(1, Math.ceil(totalAssets / pageSize));
        setPage((value) => Math.min(value, maxPage));
    }, [assetPageQuery.isPlaceholderData, pageSize, totalAssets]);

    useEffect(() => {
        try {
            window.localStorage.setItem(ASSET_GRID_DENSITY_KEY, String(gridDensity));
        } catch {
            // 浏览器隐私模式或配额不足时忽略本地密度偏好写入。
        }
    }, [gridDensity]);

    useEffect(() => {
        setSelectedIds([]);
        setSelecting(false);
        selectionAnchor.current = undefined;
    }, [userId, viewMode, keyword, kindFilter, categoryFilter, folderFilter]);

    const selectAsset = (id: string, selected: boolean, range = false) => {
        if (batchWorking || assetPageQuery.isFetching) return;
        setSelecting(true);
        const anchorId = range ? selectionAnchor.current : undefined;
        setSelectedIds((current) => selectAssetIds(current, visibleAssetIds, id, selected, anchorId));
        selectionAnchor.current = id;
    };

    const invalidateAssetLibrary = async () => {
        await Promise.all([queryClient.invalidateQueries({ queryKey: ASSET_LIBRARY_QUERY_KEY }), queryClient.invalidateQueries({ queryKey: ASSET_FOLDER_QUERY_KEY }), queryClient.invalidateQueries({ queryKey: assetStorageUsageQueryKey })]);
    };

    const saveFolder = async () => {
        if (folderSavingRef.current) return;
        const name = folderName.trim();
        if (!name || !folderEditor) return;
        const isNew = folderEditor === "new";
        folderSavingRef.current = true;
        setFolderSaving(true);
        try {
            if (isNew) await createAssetFolder(name);
            else await updateAssetFolder(folderEditor.id, name);
            setFolderEditor(null);
            setFolderName("");
            await invalidateAssetLibrary();
            message.success(isNew ? t("library.assets.folder.created") : t("library.assets.folder.renamed"));
        } catch (error) {
            message.error(error instanceof Error ? error.message : t("library.assets.folder.saveFailed"));
        } finally {
            folderSavingRef.current = false;
            setFolderSaving(false);
        }
    };

    const removeFolder = async (folder: AssetFolder) => {
        try {
            await deleteAssetFolder(folder.id);
            const affectedAssetIds = useAssetStore
                .getState()
                .assets.filter((asset) => asset.folderId === folder.id)
                .map((asset) => asset.id);
            await acknowledgeRemoteAssetFolderChange(affectedAssetIds, undefined);
            if (folderFilter === folder.id) setFolderFilter("all");
            setPage(1);
            await invalidateAssetLibrary();
            message.success(t("library.assets.folder.deleted", { name: folder.name }));
        } catch (error) {
            message.error(error instanceof Error ? error.message : t("library.assets.folder.deleteFailed"));
            throw error;
        }
    };

    const moveAssetsToFolder = async (assetIds: string[], folderId: string) => {
        if (!assetIds.length) return;
        try {
            await moveRemoteAssetsToFolder(assetIds, folderId);
            await acknowledgeRemoteAssetFolderChange(assetIds, folderId || undefined);
            setSelectedIds([]);
            await invalidateAssetLibrary();
            message.success(t("library.assets.moved", { count: assetIds.length }));
        } catch (error) {
            message.error(error instanceof Error ? error.message : t("library.assets.moveFailed"));
        }
    };

    const openCreate = () => {
        setEditingAsset(null);
        setImageDraft(null);
        setImageFile(null);
        setImageUploading(false);
        setImageUploadProgress(null);
        setFormKind("text");
        form.setFieldsValue({ kind: "text", category: "other", folderId: folderFilter !== "all" && folderFilter !== "uncategorized" ? folderFilter : "", title: "", coverUrl: "", tags: [], source: "手动添加", note: "", content: "", arkAssetId: "" });
        setIsAssetOpen(true);
    };

    const openEdit = async (asset: LibraryAsset) => {
        const requestSeq = ++editRequestSeqRef.current;
        let editableAsset = useAssetStore.getState().assets.find((item) => item.id === asset.id);
        // 服务端会直接改写素材（方舟认证通过后移入「方舟认证」分类）；列表里的版本更新时先刷新本机副本，避免拿旧版本编辑。
        const remoteNewer = Boolean(editableAsset && Date.parse(asset.updatedAt) > Date.parse(editableAsset.updatedAt));
        if (!editableAsset || remoteNewer) {
            try {
                // 分页卡片是轻量 DTO，编辑前补齐完整记录，避免保存时覆盖远端 metadata。
                await loadAssetsForUse([asset.id], remoteNewer ? { refresh: true } : undefined);
                if (editRequestSeqRef.current !== requestSeq) return;
                editableAsset = useAssetStore.getState().assets.find((item) => item.id === asset.id);
            } catch (error) {
                if (editRequestSeqRef.current !== requestSeq) return;
                message.error(error instanceof Error ? error.message : t("library.assets.detailFailed"));
                return;
            }
        }
        if (editRequestSeqRef.current !== requestSeq) return;
        if (!editableAsset) {
            message.error(t("library.assets.detailFailed"));
            return;
        }
        setEditingAsset(editableAsset);
        setImageFile(null);
        setImageUploading(false);
        setImageUploadProgress(null);
        setFormKind(editableAsset.kind);
        setImageDraft(editableAsset.kind === "image" ? editableAsset.data : null);
        form.setFieldsValue({
            kind: editableAsset.kind,
            category: editableAsset.category || "other",
            folderId: editableAsset.folderId || "",
            title: editableAsset.title,
            coverUrl: editableAsset.coverUrl,
            tags: editableAsset.tags || [],
            source: editableAsset.source,
            note: editableAsset.note,
            content: editableAsset.kind === "text" ? editableAsset.data.content : "",
            arkAssetId: editableAsset.arkAssetId || "",
        });
        setIsAssetOpen(true);
    };

    const ensureAssetsInStore = async (assetIds: string[]) => {
        const missingIds = assetIds.filter((id) => !useAssetStore.getState().assets.some((asset) => asset.id === id));
        if (missingIds.length) await loadAssetsForUse(missingIds);
    };

    const saveAsset = async () => {
        if (assetSavingRef.current || assetSaving || imageUploading) return;
        assetSavingRef.current = true;
        setAssetSaving(true);
        try {
            const values = await form.validateFields();
            let imageData = imageDraft;
            if (values.kind === "image" && imageFile) {
                setImageUploading(true);
                setImageUploadProgress({ phase: "uploading", percent: 0 });
                try {
                    const image = await uploadImage(imageFile);
                    setImageUploadProgress({ phase: "confirming" });
                    imageData = { dataUrl: image.url, storageKey: image.storageKey, width: image.width, height: image.height, bytes: image.bytes, mimeType: image.mimeType };
                    setImageDraft(imageData);
                    setImageFile(null);
                    void queryClient.invalidateQueries({ queryKey: assetStorageUsageQueryKey });
                } catch (error) {
                    message.error(error instanceof Error ? error.message : t("library.assets.imageUploadFailed"));
                    return;
                } finally {
                    setImageUploading(false);
                    setImageUploadProgress(null);
                }
            }

            // 方舟认证绑定认证时的图片文件：换图后认证失效，恢复认证前的分类，之后可以重新提交认证。
            const certification = editingAsset?.arkCertification;
            const previousStorageKey = editingAsset?.kind === "image" ? editingAsset.data.storageKey : undefined;
            const certificationLost = Boolean(certification && values.kind === "image" && imageData && imageData.storageKey !== previousStorageKey);
            const keptCertification = certification && !certificationLost ? certification : undefined;
            const restoredCategory = normalizeAssetCategory(certification?.previousCategory, defaultAssetCategoryForKind(values.kind));
            const base = {
                title: values.title.trim(),
                category: certificationLost ? (restoredCategory === ARK_ASSET_CATEGORY ? defaultAssetCategoryForKind(values.kind) : restoredCategory) : keptCertification ? ARK_ASSET_CATEGORY : values.category,
                folderId: values.folderId || undefined,
                status: editingAsset?.status || ("confirmed" as const),
                primaryVersionId: editingAsset?.primaryVersionId,
                coverUrl: values.coverUrl?.trim() || (values.kind === "image" && imageData ? imageData.dataUrl : ""),
                tags: values.tags || [],
                source: values.source?.trim(),
                note: values.note?.trim(),
                arkAssetId: keptCertification ? editingAsset?.arkAssetId : certificationLost ? undefined : values.arkAssetId?.trim() || undefined,
                arkCertification: keptCertification,
                metadata: editingAsset?.metadata || { source: "manual" },
            };

            if (values.kind === "text") {
                const asset = { ...base, kind: "text" as const, data: { content: (values.content || "").trim() } };
                editingAsset ? updateAsset(editingAsset.id, asset) : addAsset(asset);
            } else {
                if (!imageData) {
                    message.error(t("library.assets.batch.chooseImages"));
                    return;
                }
                const asset = { ...base, kind: "image" as const, data: imageData };
                editingAsset ? updateAsset(editingAsset.id, asset) : addAsset(asset);
            }

            await flushAssetStorePersistence();
            try {
                await saveRemoteUserDataNow([]);
                await invalidateAssetLibrary();
                message.success(editingAsset ? t("library.assets.updated") : t("library.assets.saved"));
            } catch (error) {
                message.warning(localSavedRemotePendingMessage(editingAsset ? t("library.assets.updatedLocal") : t("library.assets.savedLocal"), error));
            }
            setIsAssetOpen(false);
        } finally {
            assetSavingRef.current = false;
            setAssetSaving(false);
        }
    };

    const readCoverFile = async (file?: File) => {
        if (!file) return;
        try {
            const dataUrl = await readFileAsDataUrl(file);
            form.setFieldValue("coverUrl", dataUrl);
        } catch (error) {
            message.error(error instanceof Error ? error.message : t("library.assets.imageReadFailed"));
        }
    };

    const readImageFile = async (file?: File) => {
        if (!file || !file.type.startsWith("image/") || imageUploading) return;
        try {
            const dataUrl = await readFileAsDataUrl(file);
            const meta = await readImageMeta(dataUrl);
            setImageFile(file);
            const draft = { dataUrl, storageKey: "", width: meta.width, height: meta.height, bytes: file.size, mimeType: file.type || meta.mimeType };
            setImageDraft(draft);
            if (!form.getFieldValue("coverUrl")) form.setFieldValue("coverUrl", dataUrl);
            if (!form.getFieldValue("title")) form.setFieldValue("title", file.name);
        } catch (error) {
            message.error(error instanceof Error ? error.message : t("library.assets.imageReadFailed"));
        }
    };

    const readModelFile = async (file?: File) => {
        if (!file || !/\.(glb|gltf)$/i.test(file.name)) return;
        try {
            const uploaded = await uploadMediaFile(file, "model");
            void queryClient.invalidateQueries({ queryKey: assetStorageUsageQueryKey });
            addAsset({
                kind: "model",
                title: file.name.replace(/\.(glb|gltf)$/i, ""),
                coverUrl: "",
                tags: ["3D模型"],
                source: "手动上传",
                data: { url: uploaded.url, storageKey: uploaded.storageKey, bytes: uploaded.bytes, mimeType: uploaded.mimeType, fileName: file.name },
                metadata: { source: "manual" },
            });
            await flushAssetStorePersistence();
            // 直传失败时文件只落在本机，云端同步会重传；此时不能说成"已保存"。
            if (uploaded.pendingRemoteUpload) {
                message.warning(uploaded.remoteUploadError ? t("library.assets.modelPendingWithError", { error: uploaded.remoteUploadError }) : t("library.assets.modelPending"));
                return;
            }
            try {
                await saveRemoteUserDataNow([]);
                await invalidateAssetLibrary();
                message.success(t("library.assets.modelSaved"));
            } catch (error) {
                message.warning(localSavedRemotePendingMessage(t("library.assets.savedLocal"), error));
            }
        } catch (error) {
            message.error(error instanceof Error ? error.message : "3D 模型上传失败");
        }
    };

    const copyAssetText = async (asset: LibraryAsset) => {
        if (asset.kind !== "text") return;
        copyText(asset.data.content, t("library.assets.textCopied"));
    };

    const downloadAsset = async (asset: LibraryAsset) => {
        if (asset.kind !== "image" && asset.kind !== "video" && asset.kind !== "audio" && asset.kind !== "model") return;
        try {
            await downloadAssetMedia(asset);
        } catch (error) {
            message.error(error instanceof Error ? error.message : t("library.assets.downloadFailed"));
        }
    };

    const collectAllAssetIds = async (status: "active" | "archived") => {
        if (!userId)
            return useAssetStore
                .getState()
                .assets.filter((asset) => (asset.status === "archived") === (status === "archived"))
                .map((asset) => asset.id);
        // 先提交本机待保存素材，再固定完整集合；删除期间不继续翻页，避免页偏移漏项。
        await flushAssetStorePersistence();
        await saveRemoteUserDataNow([]);
        const ids = new Set<string>();
        for (let currentPage = 1; ; currentPage++) {
            if (useUserStore.getState().user?.id !== userId) throw new Error(t("library.assets.accountSwitched"));
            const result = await listRemoteAssetsPage({ page: currentPage, pageSize, status });
            if (useUserStore.getState().user?.id !== userId) throw new Error(t("library.assets.accountSwitched"));
            for (const asset of result.assets) ids.add(asset.id);
            if (!result.hasMore) return [...ids];
        }
    };

    const submitRecommendation = async () => {
        if (recommendSavingRef.current || !recommendAsset) return;
        if (!recommendConsent) {
            message.error("请先确认素材使用授权");
            return;
        }
        recommendSavingRef.current = true;
        setRecommendSaving(true);
        try {
            try {
                await ensureAssetAvailableForRecommendation(recommendAsset.id);
            } catch (error) {
                throw new Error(`素材尚未同步到云端，推荐未提交：${error instanceof Error ? error.message : "请检查网络后重试"}`);
            }
            const result = await createOfficialAssetRecommendation({ assetId: recommendAsset.id, note: recommendNote.trim() || undefined, consentVersion: "commercial-use-v1" });
            if (result.consentVersion !== "commercial-use-v1" || !result.consentAt) throw new Error("推荐已提交，但服务尚未记录授权；请联系管理员升级服务后退回并重新提交");
            message.success("已提交官方素材推荐，等待管理员审核");
            setRecommendAsset(null);
            setRecommendNote("");
            setRecommendConsent(false);
            void invalidateAssetLibrary();
        } catch (error) {
            message.error(error instanceof Error ? error.message : "提交官方素材推荐失败");
        } finally {
            recommendSavingRef.current = false;
            setRecommendSaving(false);
        }
    };

    const exportAllAssets = async () => {
        if (batchWorking) return;
        setBatchWorking(true);
        try {
            const ids = await collectAllAssetIds(viewMode === "trash" ? "archived" : "active");
            if (!ids.length) {
                message.warning(t("library.assets.nothingToExport"));
                return;
            }
            await loadAssetsForUse(ids);
            const byId = new Map(useAssetStore.getState().assets.map((asset) => [asset.id, asset]));
            const targets = ids.map((id) => byId.get(id)).filter((asset): asset is NonNullable<typeof asset> => Boolean(asset));
            if (!targets.length) {
                message.warning(t("library.assets.nothingToExport"));
                return;
            }
            await exportAssets(targets);
        } catch (error) {
            message.error(error instanceof Error ? error.message : t("library.assets.exportFailed"));
        } finally {
            setBatchWorking(false);
        }
    };

    const importAssetZip = async (file?: File) => {
        if (!file) return;
        try {
            const importedAssets = await readAssetPackage(file);
            importedAssets.forEach((asset) => {
                const payload = { ...asset } as Record<string, unknown>;
                delete payload.id;
                delete payload.createdAt;
                delete payload.updatedAt;
                // 方舟认证属于原素材与原账号，导入的副本不带认证：去掉认证记录与平台写入的方舟素材 ID，并恢复认证前的分类。
                if (asset.arkCertification || asset.category === ARK_ASSET_CATEGORY) {
                    const restored = normalizeAssetCategory(asset.arkCertification?.previousCategory, defaultAssetCategoryForKind(asset.kind));
                    payload.category = restored === ARK_ASSET_CATEGORY ? defaultAssetCategoryForKind(asset.kind) : restored;
                    if (asset.arkCertification) delete payload.arkAssetId;
                    delete payload.arkCertification;
                }
                addAsset(payload as Parameters<typeof addAsset>[0]);
            });
            await flushAssetStorePersistence();
            try {
                await saveRemoteUserDataNow([]);
                await invalidateAssetLibrary();
                message.success(t("library.assets.imported", { count: importedAssets.length }));
            } catch (error) {
                message.warning(localSavedRemotePendingMessage(t("library.assets.imported", { count: importedAssets.length }), error));
            }
        } catch {
            message.error(t("library.assets.importFailed"));
        } finally {
            if (assetInputRef.current) assetInputRef.current.value = "";
        }
    };

    const changeAssetStatus = async (ids: string[], status: "archived" | "confirmed") => {
        if (!ids.length || batchWorking) return;
        const assetIds = [...ids];
        const archiving = status === "archived";
        let locallyUpdated = false;
        setBatchWorking(true);
        try {
            await ensureAssetsInStore(assetIds);
            for (const id of assetIds) updateAsset(id, { status });
            await flushAssetStorePersistence();
            locallyUpdated = true;
            setSelectedIds((current) => current.filter((id) => !assetIds.includes(id)));
            if (selectionAnchor.current && assetIds.includes(selectionAnchor.current)) {
                selectionAnchor.current = undefined;
            }
            await saveRemoteUserDataNow([]);
            setArchivingAsset(null);
            setBatchArchiveOpen(false);
            message.success(t(archiving ? "library.assets.status.archived" : "library.assets.status.restored", { count: assetIds.length }));
            void invalidateAssetLibrary();
        } catch (error) {
            if (locallyUpdated) message.warning(localSavedRemotePendingMessage(t(archiving ? "library.assets.status.archivedLocal" : "library.assets.status.restoredLocal"), error));
            else message.error(error instanceof Error ? error.message : t(archiving ? "library.assets.status.archiveFailed" : "library.assets.status.restoreFailed"));
        } finally {
            setBatchWorking(false);
        }
    };

    const emptyTrash = async () => {
        if (batchWorking) return;
        setBatchWorking(true);
        let deletedCount = 0;
        try {
            const ids = await collectAllAssetIds("archived");
            if (!ids.length) {
                message.info(t("library.assets.trash.alreadyEmpty"));
                return;
            }
            for (let offset = 0; offset < ids.length; offset += pageSize) {
                if (useUserStore.getState().user?.id !== userId) throw new Error(t("library.assets.accountSwitched"));
                const batch = ids.slice(offset, offset + pageSize);
                await deleteAssetsWithRemoteSync(batch);
                deletedCount += batch.length;
                setSelectedIds((current) => current.filter((id) => !batch.includes(id)));
                if (selectionAnchor.current && batch.includes(selectionAnchor.current)) {
                    selectionAnchor.current = undefined;
                }
            }
            setSelectedIds([]);
            selectionAnchor.current = undefined;
            message.success(t("library.assets.trash.emptied", { count: deletedCount }));
        } catch (error) {
            const reason = error instanceof Error ? error.message : t("library.assets.trash.emptyFailed");
            if (deletedCount) message.warning(t("library.assets.trash.partial", { count: deletedCount, reason }));
            else message.error(reason);
        } finally {
            if (deletedCount > 0) void invalidateAssetLibrary();
            setBatchWorking(false);
        }
    };

    const confirmDelete = async () => {
        if (!deletingAsset || batchWorking) return;
        const deletedId = deletingAsset.id;
        setBatchWorking(true);
        try {
            await deleteAssetWithRemoteSync(deletedId);
            setSelectedIds((current) => current.filter((id) => id !== deletedId));
            if (selectionAnchor.current === deletedId) {
                selectionAnchor.current = undefined;
            }
            message.success(t("library.assets.deleted"));
            setDeletingAsset(null);
            void invalidateAssetLibrary();
        } catch (error) {
            message.error(error instanceof Error ? error.message : t("library.assets.deleteFailed"));
        } finally {
            setBatchWorking(false);
        }
    };

    const selectedAssetsForUse = async () => {
        await loadAssetsForUse(selectedIds);
        const byId = new Map(useAssetStore.getState().assets.map((asset) => [asset.id, asset]));
        return selectedIds.map((id) => byId.get(id)).filter((asset) => asset !== undefined);
    };

    const downloadSelectedAssets = () => {
        if (!selectedIds.length || batchWorking) return;
        void download(async () => (await selectedAssetsForUse()).map((asset) => resolveAssetMediaDownload({ title: asset.title, asset })));
    };

    const exportSelectedAssets = async () => {
        if (!selectedIds.length || batchWorking) return;
        setBatchWorking(true);
        try {
            const targets = await selectedAssetsForUse();
            if (!targets.length) {
                message.warning(t("library.assets.nothingToExport"));
                return;
            }
            await exportAssets(targets);
        } catch (error) {
            message.error(error instanceof Error ? error.message : t("library.assets.exportFailed"));
        } finally {
            setBatchWorking(false);
        }
    };

    const confirmBatchDelete = async () => {
        if (!selectedIds.length || batchWorking) return;
        const ids = [...selectedIds];
        setBatchWorking(true);
        try {
            await deleteAssetsWithRemoteSync(ids);
            message.success(t("library.assets.batchDeleted", { count: ids.length }));
            setSelectedIds([]);
            setBatchDeleteOpen(false);
            void invalidateAssetLibrary();
        } catch (error) {
            message.error(error instanceof Error ? error.message : t("library.assets.batchDeleteFailed"));
        } finally {
            setBatchWorking(false);
        }
    };

    const assetCardActionsRef = useRef<AssetCardActions>({
        selectAsset,
        openPreview: setPreviewAsset,
        openEdit: (asset) => void openEdit(asset),
        openRename: setRenamingAsset,
        copyAssetText,
        downloadAsset,
        restoreAsset: (assetId) => void changeAssetStatus([assetId], "confirmed"),
        archiveAsset: setArchivingAsset,
        deleteAsset: setDeletingAsset,
        moveToFolder: (assetId, folderId) => void moveAssetsToFolder([assetId], folderId),
        recommendAsset: (candidate) => {
            setRecommendAsset(candidate);
            setRecommendNote("");
            setRecommendConsent(false);
        },
    });
    assetCardActionsRef.current = {
        selectAsset,
        openPreview: setPreviewAsset,
        openEdit: (asset) => void openEdit(asset),
        openRename: setRenamingAsset,
        copyAssetText,
        downloadAsset,
        restoreAsset: (assetId) => void changeAssetStatus([assetId], "confirmed"),
        archiveAsset: setArchivingAsset,
        deleteAsset: setDeletingAsset,
        moveToFolder: (assetId, folderId) => void moveAssetsToFolder([assetId], folderId),
        recommendAsset: (candidate) => {
            setRecommendAsset(candidate);
            setRecommendNote("");
            setRecommendConsent(false);
        },
    };

    return (
        <>
            <WorkspacePage grid className="library-page assets-library-page canvas-library-page">
                <div className="studio-band assets-library-header">
                    <div className="assets-header-main">
                        <div className="assets-header-identity">
                            <div className="assets-header-title-row">
                                <h1>{viewMode === "trash" ? t("library.assets.page.trashTitle") : t("library.assets.page.title")}</h1>
                                <span>{t("library.assets.page.count", { count: totalAssets })}</span>
                            </div>
                            <AssetStorageUsage />
                            {viewMode === "trash" ? <p>{t("library.assets.page.trashDescription")}</p> : null}
                        </div>
                        <div className="assets-header-action-buttons">
                            {viewMode === "trash" ? (
                                <>
                                    {userId || trashAssets.length > 0 ? (
                                        <Popconfirm
                                            title={t("library.assets.trash.confirmTitle")}
                                            description={t("library.assets.trash.confirmDescription")}
                                            onConfirm={() => void emptyTrash()}
                                            okText={t("library.assets.trash.confirmOk")}
                                            okButtonProps={{ danger: true }}
                                            cancelText={t("common.cancel")}
                                        >
                                            <Button danger loading={batchWorking} icon={<Trash2 className="size-3.5" />}>
                                                {t("library.assets.trash.empty")}
                                            </Button>
                                        </Popconfirm>
                                    ) : null}
                                    <Button
                                        icon={<RotateCcw className="size-3.5" />}
                                        onClick={() => {
                                            setViewMode("library");
                                            setPage(1);
                                            setSelectedIds([]);
                                        }}
                                    >
                                        {t("library.assets.page.backToLibrary")}
                                    </Button>
                                </>
                            ) : (
                                <>
                                    <Button type="primary" icon={<Plus />} onClick={openCreate}>
                                        {t("library.assets.page.create")}
                                    </Button>
                                    <Button icon={<Images />} onClick={() => setBatchUploadOpen(true)}>
                                        {t("library.assets.page.uploadImages")}
                                    </Button>
                                    {arkEnabled ? (
                                        <Button icon={<ShieldCheck />} onClick={() => navigate("/settings?section=ark-assets")}>
                                            {t("library.assets.page.ark")}
                                        </Button>
                                    ) : null}
                                    <Dropdown
                                        trigger={["click"]}
                                        menu={{
                                            items: [
                                                { key: "eagle", icon: <FolderOpen />, label: t("library.assets.page.eagle"), onClick: () => navigate("/plugins/eagle") },
                                                { key: "package", icon: <FileUp />, label: t("library.assets.page.importPackage"), onClick: () => assetInputRef.current?.click() },
                                                { key: "model", icon: <Upload />, label: t("library.assets.page.uploadModel"), onClick: () => modelInputRef.current?.click() },
                                                { key: "export", icon: <Download />, label: t("library.assets.page.exportAll"), onClick: () => void exportAllAssets() },
                                            ],
                                        }}
                                    >
                                        <Button type="text" aria-label={t("library.assets.page.moreActions")} icon={<MoreHorizontal />} />
                                    </Dropdown>
                                </>
                            )}
                        </div>
                    </div>
                    <CollectionToolbar
                        active={hasFilters}
                        onReset={resetFilters}
                        trailing={
                            <>
                                <Select
                                    aria-label={t("library.assets.page.density")}
                                    value={gridDensity}
                                    className="assets-density-select"
                                    prefix={<LayoutGrid aria-hidden className="size-3.5" />}
                                    options={assetGridDensityOptions}
                                    onChange={(value) => setGridDensity(parseAssetGridDensity(value))}
                                />
                                <Button
                                    aria-pressed={selectionMode}
                                    onClick={() => {
                                        setSelecting(!selectionMode);
                                        setSelectedIds([]);
                                        selectionAnchor.current = undefined;
                                    }}
                                    disabled={batchWorking || (!selectionMode && visibleAssetIds.length === 0)}
                                >
                                    {selectionMode ? t("library.assets.page.exitSelection") : t("library.assets.page.batchSelect")}
                                </Button>
                            </>
                        }
                    >
                        <ListSearchInput
                            aria-label={t("library.assets.page.searchPlaceholder")}
                            value={keyword}
                            placeholder={t("library.assets.page.searchPlaceholder")}
                            onValueChange={(value) => {
                                setPage(1);
                                setKeyword(value);
                            }}
                        />
                    </CollectionToolbar>
                </div>

                <div className="collection-content assets-collection-content">
                    <div className="assets-collection-layout">
                        <button type="button" className="asset-filter-toggle" aria-expanded={filtersExpanded} aria-controls="asset-browser-filters" onClick={() => setFiltersExpanded((open) => !open)}>
                            <ListFilter aria-hidden className="size-4 shrink-0" />
                            {t("library.assets.page.filters")}
                            <span className="min-w-0 flex-1 truncate text-right" title={filterSummary}>
                                {filterSummary}
                            </span>
                            <ChevronDown aria-hidden className="size-4 shrink-0" />
                        </button>
                        <aside id="asset-browser-filters" className="assets-collection-filters" aria-label={t("library.assets.page.filters")}>
                            <div className="assets-collection-filter-scroll">
                                <AssetFilterGroup
                                    title={t("library.assets.page.kindFilter")}
                                    options={kindOptions}
                                    value={viewMode === "library" ? kindFilter : ""}
                                    counts={kindCounts}
                                    onChange={(value) => {
                                        setViewMode("library");
                                        setKindFilter(value as AssetKind | "all");
                                        setPage(1);
                                    }}
                                />
                                <AssetFilterGroup
                                    title={t("library.assets.batch.category")}
                                    options={categoryOptions}
                                    icons={assetCategoryIcons}
                                    value={viewMode === "library" ? categoryFilter : ""}
                                    counts={categoryCounts}
                                    onChange={(value) => {
                                        setViewMode("library");
                                        setCategoryFilter(value as AssetCategory | "all");
                                        setPage(1);
                                    }}
                                />
                                <section className="collection-filter-group assets-folder-filter">
                                    <div className="collection-folder-heading">
                                        <span className="collection-filter-label">{t("library.assets.page.myFolders")}</span>
                                        <button
                                            type="button"
                                            className="assets-folder-add"
                                            title={t("library.assets.folder.create")}
                                            aria-label={t("library.assets.folder.create")}
                                            onClick={() => {
                                                setFolderName("");
                                                setFolderEditor("new");
                                            }}
                                        >
                                            <FolderPlus className="size-3.5" />
                                        </button>
                                    </div>
                                    <div className="collection-folder-list">
                                        <button
                                            type="button"
                                            aria-pressed={viewMode === "library" && folderFilter === "all"}
                                            className={`assets-filter-item ${viewMode === "library" && folderFilter === "all" ? "is-active" : ""}`}
                                            onClick={() => {
                                                setViewMode("library");
                                                setFolderFilter("all");
                                                setPage(1);
                                            }}
                                        >
                                            <span className="assets-filter-item-label">{t("library.assets.kind.all")}</span>
                                            <span className="assets-filter-count">{sidebarActiveCount}</span>
                                        </button>
                                        <button
                                            type="button"
                                            aria-pressed={viewMode === "library" && folderFilter === "uncategorized"}
                                            className={`assets-filter-item ${viewMode === "library" && folderFilter === "uncategorized" ? "is-active" : ""}`}
                                            onClick={() => {
                                                setViewMode("library");
                                                setFolderFilter("uncategorized");
                                                setPage(1);
                                            }}
                                        >
                                            <span className="assets-filter-item-label">{t("library.assets.uncategorized")}</span>
                                            <span className="assets-filter-count">{folderCounts.get("")}</span>
                                        </button>
                                        {folders.map((folder) => (
                                            <div key={folder.id} className="assets-folder-row">
                                                <button
                                                    type="button"
                                                    aria-pressed={viewMode === "library" && folderFilter === folder.id}
                                                    className={`assets-filter-item min-w-0 flex-1 ${viewMode === "library" && folderFilter === folder.id ? "is-active" : ""}`}
                                                    onClick={() => {
                                                        setViewMode("library");
                                                        setFolderFilter(folder.id);
                                                        setPage(1);
                                                    }}
                                                >
                                                    <span className="assets-filter-item-label min-w-0 truncate">{folder.name}</span>
                                                    <span className="assets-filter-count">{folderCounts.get(folder.id)}</span>
                                                </button>
                                                <button
                                                    type="button"
                                                    className="product-icon-button"
                                                    aria-label={t("library.assets.folder.renameLabel", { name: folder.name })}
                                                    onClick={() => {
                                                        setFolderName(folder.name);
                                                        setFolderEditor(folder);
                                                    }}
                                                >
                                                    <PencilLine />
                                                </button>
                                                <DeleteButton label={t("library.assets.folder.deleteLabel", { name: folder.name })} description={t("library.assets.folder.deleteDescription")} onConfirm={() => removeFolder(folder)} />
                                            </div>
                                        ))}
                                    </div>
                                </section>
                            </div>
                            <div className="collection-trash-entry">
                                <button
                                    type="button"
                                    aria-pressed={viewMode === "trash"}
                                    className={cn(
                                        "assets-filter-item w-full transition-colors",
                                        viewMode === "trash" ? "is-active !bg-amber-500/15 !text-amber-600 dark:!text-amber-400 font-semibold shadow-sm" : "text-foreground/65 hover:text-foreground",
                                    )}
                                    onClick={() => {
                                        if (viewMode === "trash") {
                                            setViewMode("library");
                                        } else {
                                            setViewMode("trash");
                                            setKindFilter("all");
                                            setCategoryFilter("all");
                                        }
                                        setPage(1);
                                        setSelectedIds([]);
                                    }}
                                >
                                    <span className="assets-filter-item-label flex items-center gap-2">
                                        <Trash2 className="size-3.5" />
                                        <span>{t("library.picker.recycleBin")}</span>
                                    </span>
                                    <span className="assets-filter-count">{sidebarTrashCount}</span>
                                </button>
                            </div>
                        </aside>
                        <section className="min-w-0" aria-busy={assetPageQuery.isFetching}>
                            {viewMode === "trash" ? (
                                <div className="mb-4 flex items-center justify-between gap-3 rounded-xl border border-amber-500/30 bg-amber-500/10 px-4 py-3 text-xs text-amber-600 dark:text-amber-300">
                                    <div className="flex items-center gap-2">
                                        <AlertTriangle className="size-4 shrink-0 text-amber-500" />
                                        <span>{retentionDays > 0 ? t("library.assets.trash.retention", { days: retentionDays }) : t("library.assets.trash.retentionForever")}</span>
                                    </div>
                                </div>
                            ) : null}
                            {selectionMode ? (
                                <AssetsBatchBar
                                    count={selectedIds.length}
                                    isTrash={viewMode === "trash"}
                                    allSelected={!hasUnselectedOnPage}
                                    busy={batchWorking}
                                    pageLoading={assetPageQuery.isFetching}
                                    onSelectAll={() => setSelectedIds((current) => Array.from(new Set([...current, ...visibleAssetIds])))}
                                    onClear={() => {
                                        setSelectedIds([]);
                                        selectionAnchor.current = undefined;
                                    }}
                                    onDownloadOriginal={downloadSelectedAssets}
                                    downloading={downloading}
                                    onExport={() => void exportSelectedAssets()}
                                    onShareTeam={userId && teamsEnabled ? () => setTeamShareIds([...selectedIds]) : undefined}
                                    onRestore={() => void changeAssetStatus(selectedIds, "confirmed")}
                                    onArchive={() => setBatchArchiveOpen(true)}
                                    onDelete={() => setBatchDeleteOpen(true)}
                                />
                            ) : null}
                            {userId && assetPageQuery.isError && visibleAssets.length > 0 ? (
                                <Alert
                                    type="error"
                                    showIcon
                                    className="mb-3"
                                    title={t("account.layout.state.errorTitle")}
                                    description={assetPageQuery.error instanceof Error ? assetPageQuery.error.message : t("account.layout.state.errorDescription")}
                                    action={
                                        <Button size="small" onClick={() => void assetPageQuery.refetch()}>
                                            {t("account.layout.state.reload")}
                                        </Button>
                                    }
                                />
                            ) : null}
                            {waitingForResults ? (
                                <WorkspaceLoadingState />
                            ) : userId && assetPageQuery.isError && visibleAssets.length === 0 ? (
                                <WorkspaceErrorState compact description={assetPageQuery.error instanceof Error ? assetPageQuery.error.message : undefined} onRetry={() => void assetPageQuery.refetch()} />
                            ) : validAssets.length === 0 && totalAssets === 0 && !hasFilters ? (
                                viewMode === "trash" ? (
                                    <WorkspaceState icon="assets" compact title={t("library.picker.recycleBinEmpty")} description={t("library.assets.trash.emptyDescription")} />
                                ) : (
                                    <AssetsEmptyState onNew={openCreate} onImport={() => assetInputRef.current?.click()} onGoCanvas={() => navigate(workspacePath("/canvas"))} />
                                )
                            ) : (
                                <>
                                    {visibleAssets.length === 0 ? (
                                        <WorkspaceNoResultsState icon="assets" compact query={keyword} description={t("library.assets.page.noResults")} onClear={resetFilters} />
                                    ) : (
                                        <CollectionGrid className="library-grid assets-library-grid" style={{ "--collection-grid-min-width": `${assetGridCardMinWidth[gridDensity]}px` } as React.CSSProperties}>
                                            {visibleAssets.map((asset) => (
                                                <div key={asset.id} style={{ contentVisibility: "auto", containIntrinsicSize: "240px 280px" }}>
                                                    <MemoAssetCardItem
                                                        asset={asset}
                                                        selected={selectedIdSet.has(asset.id)}
                                                        selectionMode={selectionMode}
                                                        isTrash={viewMode === "trash"}
                                                        retentionDays={retentionDays}
                                                        folderOptions={folderSelectOptions}
                                                        canRecommend={!workspaceTeamId}
                                                        arkProgress={arkEnabled ? arkProgress.get(asset.id) : undefined}
                                                        actionsRef={assetCardActionsRef}
                                                    />
                                                </div>
                                            ))}
                                        </CollectionGrid>
                                    )}
                                    <PaginationBar
                                        current={page}
                                        pageSize={pageSize}
                                        total={totalAssets}
                                        pageSizeOptions={[40, 80, 120]}
                                        onChange={(nextPage, nextPageSize) => {
                                            setPage(nextPageSize !== pageSize ? 1 : nextPage);
                                            setPageSize(nextPageSize);
                                        }}
                                    />
                                </>
                            )}
                        </section>
                    </div>
                </div>
            </WorkspacePage>

            <ArkCertifyModal asset={certifyingAsset} onClose={() => setCertifyingAsset(null)} />
            {renamingAsset ? (
                <AssetRenameModal
                    key={renamingAsset.id}
                    asset={renamingAsset}
                    onClose={() => setRenamingAsset(null)}
                    onSaved={async (id, title) => {
                        setPreviewAsset((current) => (current?.id === id ? { ...current, title } : current));
                        await invalidateAssetLibrary();
                    }}
                />
            ) : null}
            <Modal
                className="workspace-modal workspace-modal-wide library-modal"
                title={editingAsset ? t("library.assets.form.editTitle") : t("library.assets.page.create")}
                open={isAssetOpen}
                onCancel={() => {
                    if (!imageUploading && !assetSaving) setIsAssetOpen(false);
                }}
                onOk={() => void saveAsset()}
                okText={imageUploading ? t("library.assets.form.uploading") : t("common.save")}
                cancelText={t("common.cancel")}
                confirmLoading={imageUploading || assetSaving}
                cancelButtonProps={{ disabled: imageUploading || assetSaving }}
                closable={!imageUploading && !assetSaving}
                destroyOnHidden
            >
                <div className="grid gap-4 lg:grid-cols-[minmax(0,1fr)_280px]">
                    <Form form={form} layout="vertical" requiredMark={false} initialValues={{ kind: "text", category: "other", folderId: "", tags: [] }}>
                        <Form.Item name="folderId" hidden>
                            <Input />
                        </Form.Item>
                        <Form.Item name="kind" label={t("library.assets.form.kind")}>
                            <Select
                                options={[
                                    { label: t("library.assets.kind.text"), value: "text" },
                                    { label: t("library.assets.kind.image"), value: "image" },
                                ]}
                                onChange={(value) => setFormKind(value)}
                            />
                        </Form.Item>
                        <Form.Item name="category" label={t("library.assets.batch.category")} extra={editingAsset?.category === ARK_ASSET_CATEGORY ? t("library.assets.form.arkCategoryLocked") : undefined}>
                            <Select disabled={editingAsset?.category === ARK_ASSET_CATEGORY} options={editingAsset?.category === ARK_ASSET_CATEGORY ? arkLockedCategoryOptions : ASSET_ASSIGNABLE_CATEGORY_OPTIONS} />
                        </Form.Item>
                        <Form.Item name="title" label={t("library.assets.form.title")} rules={[{ required: true, message: t("library.assets.form.titleRequired") }]}>
                            <Input placeholder={t("library.assets.form.titlePlaceholder")} />
                        </Form.Item>
                        <Form.Item name="coverUrl" label={t("library.assets.form.coverUrl")}>
                            <Space.Compact className="w-full">
                                <Input placeholder={t("library.assets.form.coverUrlPlaceholder")} />
                                <Button icon={<Upload className="size-3.5" />} onClick={() => coverInputRef.current?.click()}>
                                    {t("library.assets.form.upload")}
                                </Button>
                            </Space.Compact>
                        </Form.Item>
                        <Form.Item name="tags" label={t("library.assets.form.tags")}>
                            <Select mode="tags" tokenSeparators={[",", "，"]} placeholder={t("library.assets.form.tagsPlaceholder")} />
                        </Form.Item>
                        <Form.Item
                            name="arkAssetId"
                            label={t("library.assets.form.arkAssetId")}
                            extra={editingAsset?.arkCertification ? t("library.ark.detail.hint") : undefined}
                            rules={[{ pattern: /^asset-[A-Za-z0-9-]+$/, message: t("library.assets.form.arkAssetIdInvalid") }]}
                        >
                            <Input autoComplete="off" allowClear disabled={Boolean(editingAsset?.arkCertification)} placeholder={t("library.assets.form.arkAssetIdPlaceholder")} />
                        </Form.Item>
                        <div className="grid gap-4 sm:grid-cols-2">
                            <Form.Item name="source" label={t("library.assets.form.source")}>
                                <Input placeholder={t("library.assets.form.sourcePlaceholder")} />
                            </Form.Item>
                            <Form.Item name="note" label={t("library.assets.form.note")}>
                                <Input placeholder={t("library.assets.form.optional")} />
                            </Form.Item>
                        </div>
                        {formKind === "text" ? (
                            <Form.Item name="content" label={t("library.assets.form.content")} rules={[{ required: true, message: t("library.assets.form.contentRequired") }]}>
                                <Input.TextArea rows={8} placeholder={t("library.assets.form.contentPlaceholder")} />
                            </Form.Item>
                        ) : (
                            <Form.Item label={t("library.assets.form.image")} required>
                                <div className="rounded-lg border border-dashed border-stone-300 p-4 dark:border-stone-700">
                                    <Button disabled={imageUploading} icon={<Upload className="size-4" />} onClick={() => imageInputRef.current?.click()}>
                                        {imageUploading ? t("library.assets.form.imageUploading") : t("library.assets.form.chooseImage")}
                                    </Button>
                                    {imageFile ? (
                                        <Tag color="gold" className="ml-3">
                                            {t("library.assets.form.pendingUpload")}
                                        </Tag>
                                    ) : null}
                                    {imageDraft ? (
                                        <Typography.Text type="secondary" className="ml-3 text-xs" title={resourceStorageTitle(imageDraft.storageKey)}>
                                            {imageDraft.width}x{imageDraft.height} · {formatBytes(imageDraft.bytes)} · {resourceStorageLabel(imageDraft.storageKey)}
                                        </Typography.Text>
                                    ) : (
                                        <Typography.Text type="secondary" className="ml-3 text-xs">
                                            {t("library.assets.form.noImage")}
                                        </Typography.Text>
                                    )}
                                </div>
                            </Form.Item>
                        )}
                    </Form>
                    <AssetFormLivePreview form={form} imageDraft={imageDraft} imageUploading={imageUploading} imageUploadProgress={imageUploadProgress} />
                </div>
                <input
                    ref={coverInputRef}
                    type="file"
                    accept="image/*"
                    className="hidden"
                    onChange={(event) => {
                        void readCoverFile(event.target.files?.[0]);
                        event.target.value = "";
                    }}
                />
                <input
                    ref={imageInputRef}
                    type="file"
                    accept="image/*"
                    className="hidden"
                    onChange={(event) => {
                        void readImageFile(event.target.files?.[0]);
                        event.target.value = "";
                    }}
                />
            </Modal>

            <AssetDrawer
                asset={previewAsset}
                onClose={() => setPreviewAsset(null)}
                onCopy={copyAssetText}
                onDownload={downloadAsset}
                ark={
                    arkEnabled && previewAsset
                        ? {
                              progress: arkProgress.get(previewAsset.id),
                              onCertify: (asset) => setCertifyingAsset(asset),
                              onManage: () => navigate("/settings?section=ark-assets"),
                          }
                        : undefined
                }
            />

            <Modal
                className="library-modal library-confirm-modal"
                title="推荐为官方素材"
                open={Boolean(recommendAsset)}
                onCancel={() => {
                    if (!recommendSaving) setRecommendAsset(null);
                }}
                onOk={() => void submitRecommendation()}
                confirmLoading={recommendSaving}
                okText="提交审核"
                cancelText="取消"
            >
                <Space direction="vertical" className="w-full">
                    <Typography.Text>推荐「{recommendAsset?.title}」后，原个人素材仍保留；管理员审核通过后，官方库会直接引用同一份资源，不会为每个用户复制文件。</Typography.Text>
                    <Checkbox checked={recommendConsent} onChange={(event) => setRecommendConsent(event.target.checked)}>
                        我确认有权授权出彩及其用户使用此素材（包括商业用途）；版权仍归原权利人所有。
                    </Checkbox>
                    <Input.TextArea value={recommendNote} maxLength={2000} showCount rows={4} placeholder="可补充素材用途、来源或合规说明（选填）" onChange={(event) => setRecommendNote(event.target.value)} />
                </Space>
            </Modal>

            <AssetBatchUploadModal
                open={batchUploadOpen}
                defaultFolderId={folderFilter !== "all" && folderFilter !== "uncategorized" ? folderFilter : ""}
                folders={folders}
                onClose={() => setBatchUploadOpen(false)}
                onComplete={async () => {
                    setBatchUploadOpen(false);
                    await invalidateAssetLibrary();
                }}
            />

            <Modal
                className="library-modal library-confirm-modal"
                title={folderEditor === "new" ? t("library.assets.folder.create") : t("library.assets.folder.rename")}
                open={Boolean(folderEditor)}
                confirmLoading={folderSaving}
                onCancel={() => {
                    if (!folderSaving) setFolderEditor(null);
                }}
                onOk={() => void saveFolder()}
                okText={t("common.save")}
                cancelText={t("common.cancel")}
            >
                <Input autoFocus disabled={folderSaving} value={folderName} maxLength={40} placeholder={t("library.assets.folder.namePlaceholder")} onChange={(event) => setFolderName(event.target.value)} onPressEnter={() => void saveFolder()} />
            </Modal>

            <input ref={assetInputRef} type="file" accept="application/zip,.zip" className="hidden" onChange={(event) => void importAssetZip(event.target.files?.[0])} />
            <input
                ref={modelInputRef}
                type="file"
                accept=".glb,.gltf,model/gltf-binary,model/gltf+json"
                className="hidden"
                onChange={(event) => {
                    void readModelFile(event.target.files?.[0]);
                    event.currentTarget.value = "";
                }}
            />

            <Modal
                className="library-modal library-confirm-modal"
                title={t("library.assets.archive.title")}
                open={Boolean(archivingAsset)}
                onCancel={() => {
                    if (!batchWorking) setArchivingAsset(null);
                }}
                onOk={() => {
                    if (archivingAsset) {
                        void changeAssetStatus([archivingAsset.id], "archived");
                    }
                }}
                confirmLoading={batchWorking}
                cancelButtonProps={{ disabled: batchWorking }}
                okText={t("library.assets.archive.ok")}
                cancelText={t("common.cancel")}
            >
                {t("library.assets.archive.confirm", { name: archivingAsset?.title })}
            </Modal>
            <Modal
                className="library-modal library-confirm-modal"
                title={t("library.assets.archive.batchTitle")}
                open={batchArchiveOpen}
                onCancel={() => {
                    if (!batchWorking) setBatchArchiveOpen(false);
                }}
                onOk={() => void changeAssetStatus(selectedIds, "archived")}
                confirmLoading={batchWorking}
                cancelButtonProps={{ disabled: batchWorking }}
                okText={t("library.assets.archive.ok")}
                cancelText={t("common.cancel")}
            >
                {t("library.assets.archive.batchConfirm", { count: selectedIds.length })}
            </Modal>
            <Modal
                className="library-modal library-confirm-modal"
                title={t("library.assets.delete.title")}
                open={Boolean(deletingAsset)}
                onCancel={() => {
                    if (!batchWorking) setDeletingAsset(null);
                }}
                onOk={() => void confirmDelete()}
                confirmLoading={batchWorking}
                cancelButtonProps={{ disabled: batchWorking }}
                okText={t("library.picker.deletePermanently")}
                okButtonProps={{ danger: true }}
                cancelText={t("common.cancel")}
            >
                {t("library.assets.delete.confirm", { name: deletingAsset?.title })}
            </Modal>
            <Modal
                className="library-modal library-confirm-modal"
                title={t("library.assets.delete.batchTitle")}
                open={batchDeleteOpen}
                onCancel={() => {
                    if (!batchWorking) setBatchDeleteOpen(false);
                }}
                onOk={() => void confirmBatchDelete()}
                confirmLoading={batchWorking}
                cancelButtonProps={{ disabled: batchWorking }}
                okText={t("library.picker.deletePermanently")}
                okButtonProps={{ danger: true }}
                cancelText={t("common.cancel")}
            >
                {t("library.assets.delete.batchConfirm", { count: selectedIds.length })}
            </Modal>
            {teamsEnabled && teamShareIds ? <TeamAssetShareModal key={userId} assetIds={teamShareIds} onClose={() => setTeamShareIds(null)} /> : null}
        </>
    );
}

type AssetCardActions = {
    selectAsset: (id: string, selected: boolean, range?: boolean) => void;
    openPreview: (asset: LibraryAsset) => void;
    openEdit: (asset: LibraryAsset) => void;
    openRename: (asset: LibraryAsset) => void;
    copyAssetText: (asset: LibraryAsset) => void;
    downloadAsset: (asset: LibraryAsset) => void;
    restoreAsset: (assetId: string) => void;
    archiveAsset: (asset: LibraryAsset) => void;
    deleteAsset: (asset: LibraryAsset) => void;
    moveToFolder: (assetId: string, folderId: string) => void;
    recommendAsset: (asset: LibraryAsset) => void;
};

const MemoAssetCardItem = memo(function MemoAssetCardItem({
    asset,
    selected,
    selectionMode,
    isTrash,
    retentionDays,
    folderOptions,
    canRecommend,
    arkProgress,
    actionsRef,
}: {
    asset: LibraryAsset;
    selected: boolean;
    selectionMode: boolean;
    isTrash: boolean;
    retentionDays: number;
    folderOptions: Array<{ label: string; value: string }>;
    canRecommend: boolean;
    arkProgress?: ReturnType<typeof arkLibraryProgressMap> extends Map<string, infer V> ? V : never;
    actionsRef: RefObject<AssetCardActions>;
}) {
    const onSelect = useCallback((next: boolean, range?: boolean) => actionsRef.current.selectAsset(asset.id, next, range), [actionsRef, asset.id]);
    const onOpen = useCallback(() => actionsRef.current.openPreview(asset), [actionsRef, asset]);
    const onEdit = useCallback(() => actionsRef.current.openEdit(asset), [actionsRef, asset]);
    const onRename = useCallback(() => actionsRef.current.openRename(asset), [actionsRef, asset]);
    const onCopy = useCallback((item: LibraryAsset) => actionsRef.current.copyAssetText(item), [actionsRef]);
    const onDownload = useCallback((item: LibraryAsset) => actionsRef.current.downloadAsset(item), [actionsRef]);
    const onRestore = useCallback(() => actionsRef.current.restoreAsset(asset.id), [actionsRef, asset.id]);
    const onArchive = useCallback(() => actionsRef.current.archiveAsset(asset), [actionsRef, asset]);
    const onDelete = useCallback(() => actionsRef.current.deleteAsset(asset), [actionsRef, asset]);
    const onMoveToFolder = useCallback((folderId: string) => actionsRef.current.moveToFolder(asset.id, folderId), [actionsRef, asset.id]);
    const onRecommend = useCallback((candidate: LibraryAsset) => actionsRef.current.recommendAsset(candidate), [actionsRef]);

    return (
        <MemoAssetCard
            asset={asset}
            selected={selected}
            selectionMode={selectionMode}
            isTrash={isTrash}
            retentionDays={retentionDays}
            onSelect={onSelect}
            onOpen={onOpen}
            onEdit={onEdit}
            onRename={onRename}
            onCopy={onCopy}
            onDownload={onDownload}
            onRestore={onRestore}
            onArchive={onArchive}
            onDelete={onDelete}
            folderOptions={folderOptions}
            onMoveToFolder={onMoveToFolder}
            onRecommend={canRecommend ? onRecommend : undefined}
            arkProgress={arkProgress}
        />
    );
});

const AssetFormLivePreview = memo(function AssetFormLivePreview({
    form,
    imageDraft,
    imageUploading,
    imageUploadProgress,
}: {
    form: ReturnType<typeof Form.useForm<AssetFormValues>>[0];
    imageDraft: ImageDraft;
    imageUploading: boolean;
    imageUploadProgress: { phase: "uploading" | "confirming"; percent?: number } | null;
}) {
    const { t } = useTranslation();
    const coverUrl = Form.useWatch("coverUrl", form) || "";
    const title = Form.useWatch("title", form) || "";
    const tags = Form.useWatch("tags", form) || [];
    const content = Form.useWatch("content", form) || "";
    return (
        <div className="lg:pl-4">
            <Typography.Text strong className="text-xs">
                {t("library.assets.form.preview")}
            </Typography.Text>
            <div className="mt-2 overflow-hidden rounded-md bg-stone-100 dark:bg-stone-900">
                {coverUrl || imageDraft?.dataUrl ? (
                    <div className={`asset-preview-uploading ${imageUploading ? "is-uploading" : ""}`}>
                        <img src={coverUrl || imageDraft?.dataUrl} alt="" loading="lazy" decoding="async" className="aspect-[4/3] w-full object-cover" />
                        {imageUploading && imageUploadProgress ? (
                            <div className="asset-preview-uploading-panel">
                                <div className="asset-preview-uploading-copy">
                                    <span>{imageUploadProgress.phase === "confirming" ? t("library.assets.form.confirming") : t("library.assets.form.uploadingCloud")}</span>
                                    {typeof imageUploadProgress.percent === "number" ? <strong>{imageUploadProgress.percent}%</strong> : null}
                                </div>
                                <Progress percent={imageUploadProgress.percent} showInfo={false} size="small" status="active" />
                            </div>
                        ) : null}
                    </div>
                ) : (
                    <div className="flex aspect-[4/3] items-center justify-center bg-stone-100 p-5 text-center text-sm text-stone-500 dark:bg-stone-900">{content || t("library.assets.form.noCover")}</div>
                )}
                <div className="bg-background p-3">
                    <Typography.Text strong ellipsis className="block">
                        {title || t("library.picker.untitled")}
                    </Typography.Text>
                    <div className="mt-2 flex flex-wrap gap-2">
                        {tags.length ? (
                            tags.map((tag) => (
                                <Tag key={tag} className="m-0">
                                    {tag}
                                </Tag>
                            ))
                        ) : (
                            <Tag className="m-0">{t("library.assets.form.noTags")}</Tag>
                        )}
                    </div>
                </div>
            </div>
        </div>
    );
});
