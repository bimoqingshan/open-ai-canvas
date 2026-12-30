import { create } from "zustand";
import { persist, type PersistStorage, type StorageValue } from "zustand/middleware";

import { nanoid } from "nanoid";
import type { AssetCategory } from "@/lib/asset-category";
import { parseAssetRecord } from "@/lib/asset-record";
import { parseAssetStorageDocumentRecovering, rebaseAssetSnapshot, serializeAssetStorageDocument, type AssetStorageDocument } from "@/lib/asset-storage-revision";
import { parseCanvasStorageDocument } from "@/lib/canvas/canvas-storage-revision";
import { loadDocument, saveDocument } from "@/lib/partitioned-document";
import { rawDocumentStorage, localForageStorageForScope } from "@/lib/localforage-storage";
import { sha256Hex } from "@/lib/sha256";
import { assertCurrentUserSession, captureUserSession, getActiveUserScope, type UserSessionSnapshot } from "@/lib/user-scope";
import { resourceFileUrl, resourceIdFromStorageKey } from "@/services/api/resources";
import { cleanupUnusedImages, collectImageStorageKeys, resolveImageUrl } from "@/services/image-storage";
import { inlineMediaUploadIdentity, uploadInlineDataUrl } from "@/services/user-data-sync-media";
import { cleanupUnusedMedia, collectMediaStorageKeys, resolveMediaUrl } from "@/services/file-storage";
import { flushGenerationAssetStorageLocks, insertOrReturnGenerationAsset, withGenerationArtifactCommitLock, withGenerationAssetStorageLock } from "@/services/generation-asset-repository";
import { CANVAS_STORE_KEY, commitPendingCanvasStorePersistenceLocked, pendingCanvasStorePersistence, withCanvasStorePersistenceLock } from "@/stores/canvas/use-canvas-store";

export type AssetKind = "text" | "image" | "video" | "audio" | "model" | "entity";
export type { AssetCategory } from "@/lib/asset-category";
export type AssetStatus = "draft" | "review" | "confirmed" | "archived";
export type TextAsset = AssetBase<"text"> & { data: { content: string } };
export type ImageAsset = AssetBase<"image"> & { data: { dataUrl: string; storageKey?: string; width: number; height: number; bytes: number; mimeType: string } };
export type VideoAsset = AssetBase<"video"> & { data: { url: string; storageKey?: string; width: number; height: number; durationMs?: number; hasAudio?: boolean; bytes: number; mimeType: string } };
export type AudioAsset = AssetBase<"audio"> & { data: { url: string; storageKey?: string; durationMs?: number; bytes: number; mimeType: string } };
export type ModelAsset = AssetBase<"model"> & { data: { url: string; storageKey?: string; bytes: number; mimeType: string; fileName: string } };
/** 角色卡：设定来自版本；列表接口会补上当前版本的形象/声音存储键与状态（只读展示字段）。 */
export type EntityAsset = AssetBase<"entity"> & {
    data: {
        definition: Record<string, unknown>;
        version?: number;
        coverStorageKey?: string;
        voiceName?: string;
        voiceSampleStorageKey?: string;
        visualStatus?: string;
        voiceStatus?: string;
    };
};
export type Asset = TextAsset | ImageAsset | VideoAsset | AudioAsset | ModelAsset | EntityAsset;
export type NewAsset =
    | Omit<TextAsset, "id" | "createdAt" | "updatedAt">
    | Omit<ImageAsset, "id" | "createdAt" | "updatedAt">
    | Omit<VideoAsset, "id" | "createdAt" | "updatedAt">
    | Omit<AudioAsset, "id" | "createdAt" | "updatedAt">
    | Omit<ModelAsset, "id" | "createdAt" | "updatedAt">
    | Omit<EntityAsset, "id" | "createdAt" | "updatedAt">;

export type ArkCertificationKind = "real" | "virtual" | "ip";

/** 方舟素材组审核通过后由服务端写入；previousCategory 是认证前的业务分类，取消认证时据此恢复。 */
export type ArkCertification = {
    kind: ArkCertificationKind;
    scope?: "user" | "platform";
    portraitAssetId?: string;
    groupId?: string;
    groupName?: string;
    arkGroupId?: string;
    certifiedAt?: string;
    expiresAt?: string;
    previousCategory?: AssetCategory;
};

type AssetBase<T extends AssetKind> = {
    id: string;
    kind: T;
    title: string;
    coverUrl: string;
    tags: string[];
    folderId?: string;
    category?: AssetCategory;
    status?: AssetStatus;
    primaryVersionId?: string;
    source?: string;
    note?: string;
    /** 方舟素材 ID：认证通过时由服务端写入，也可手填方舟预置虚拟人像等外部 ID。 */
    arkAssetId?: string;
    arkCertification?: ArkCertification;
    createdAt: string;
    updatedAt: string;
    metadata?: Record<string, unknown>;
};

type AssetStore = {
    hydrated: boolean;
    assets: Asset[];
    addAsset: (asset: NewAsset) => string;
    addGenerationAsset: (effectKey: string, asset: NewAsset, signal?: AbortSignal) => Promise<string>;
    updateAsset: (id: string, patch: Partial<Omit<Asset, "id" | "createdAt">>) => void;
    removeAsset: (id: string) => Promise<void>;
    removeAssets: (ids: string[]) => Promise<void>;
    replaceAssets: (assets: Asset[]) => void;
    cleanupImages: (extra?: unknown) => Promise<void>;
};

export const ASSET_STORE_KEY = "yingce:asset_store";

type PersistedAssetState = Pick<AssetStore, "assets">;
type ObservedAssetPersist = {
    assets: Asset[];
    revision: number;
};

type QueuedAssetPersist = {
    name: string;
    scope: string;
    baseAssets: Asset[];
    baseRevision: number;
    assets: Asset[];
    token: number;
};

let suppressAssetStorePersistence = 0;
const ASSET_PERSIST_DEBOUNCE_MS = 250;
const assetMemoryStates = new Map<string, PersistedAssetState>();
const observedAssetPersists = new Map<string, ObservedAssetPersist>();
const queuedAssetPersists = new Map<string, QueuedAssetPersist>();
const assetPersistTokens = new Map<string, number>();
const assetPersistTimers = new Map<string, ReturnType<typeof setTimeout>>();
const assetOperations = new Set<Promise<unknown>>();
const assetOperationScopes = new Map<Promise<unknown>, string>();
const generationAssetFailures = new Map<string, unknown>();
const generationAssetDefaults = new Map<string, Map<string, Asset>>();
const legacyImageMigrations = new Map<string, UserSessionSnapshot>();
const MAX_GENERATION_ASSET_DEFAULTS_PER_SCOPE = 200;
const validatedAssetObjects = new WeakSet<Asset>();

function parseAssetRecordCached(asset: Asset): Asset {
    if (validatedAssetObjects.has(asset)) return asset;
    const parsed = parseAssetRecord(asset);
    validatedAssetObjects.add(parsed);
    return parsed;
}

function recordGenerationAssetDefault(scope: string, id: string, asset: Asset) {
    const defaults = generationAssetDefaults.get(scope) ?? new Map<string, Asset>();
    if (defaults.has(id)) defaults.delete(id);
    defaults.set(id, structuredClone(asset));
    while (defaults.size > MAX_GENERATION_ASSET_DEFAULTS_PER_SCOPE) {
        const oldestKey = defaults.keys().next().value;
        if (oldestKey === undefined) break;
        defaults.delete(oldestKey);
    }
    generationAssetDefaults.set(scope, defaults);
}

function clearAssetPersistTimer(scope: string) {
    const timer = assetPersistTimers.get(scope);
    if (timer !== undefined) {
        clearTimeout(timer);
        assetPersistTimers.delete(scope);
    }
}

export function evictAssetStoreScopeCaches(scope?: string) {
    if (scope) committedAssets.delete(scope);
    else committedAssets.clear();
    if (scope) {
        clearAssetPersistTimer(scope);
        assetMemoryStates.delete(scope);
        observedAssetPersists.delete(scope);
        queuedAssetPersists.delete(scope);
        legacyImageMigrations.delete(scope);
        generationAssetDefaults.delete(scope);
        const failurePrefix = `${scope}\0`;
        for (const key of [...generationAssetFailures.keys()]) {
            if (key.startsWith(failurePrefix)) generationAssetFailures.delete(key);
        }
        return;
    }
    for (const timer of assetPersistTimers.values()) clearTimeout(timer);
    assetPersistTimers.clear();
    assetMemoryStates.clear();
    observedAssetPersists.clear();
    queuedAssetPersists.clear();
    legacyImageMigrations.clear();
    generationAssetDefaults.clear();
    generationAssetFailures.clear();
}

// 只记录本次实际创建的生成输入，不能把重读的缓存（可能已编辑）当作默认值。
export function getGenerationAssetDefaults(id: string): Asset | undefined {
    return generationAssetDefaults.get(getActiveUserScope())?.get(id);
}

function recordAssetStorageDocument(scope: string, document: AssetStorageDocument) {
    observedAssetPersists.set(scope, {
        assets: document.state.assets,
        revision: document.storageRevision,
    });
}

export function withAssetStorePersistenceSuppressed<T>(operation: () => T) {
    suppressAssetStorePersistence += 1;
    try {
        return operation();
    } finally {
        suppressAssetStorePersistence -= 1;
    }
}

const committedAssets = new Map<string, { index: string; document: AssetStorageDocument }>();
async function commitPendingAssetStorePersistenceLocked(scope: string) {
    const storage = rawDocumentStorage(scope);
    let committed: AssetStorageDocument | null = null;

    while (true) {
        clearAssetPersistTimer(scope);
        const queued = queuedAssetPersists.get(scope);
        if (!queued) return committed;

        // 读取旧版本时允许隔离历史坏记录；真正写回前，queued.assets 已经由 persistAssetState 严格校验。
        // 这样既不会用伪造默认值掩盖坏数据，也不会让一条旧记录阻断整库的后续写入。
        const raw = await storage.getItem(queued.name);
        const cached = committedAssets.get(scope);
        const recovery = cached && cached.index === raw ? { document: cached.document, invalid: [] } : parseAssetStorageDocumentRecovering(await loadDocument(storage, queued.name, raw), queued.baseAssets);
        if (recovery.invalid.length) {
            console.warn("素材本地缓存包含无法恢复的历史记录，写回时将隔离这些记录", {
                scope,
                invalid: recovery.invalid,
            });
        }
        const durable = recovery.document;
        const rebased = rebaseAssetSnapshot({
            document: durable,
            baseAssets: queued.baseAssets,
            localAssets: queued.assets,
            baseRevision: queued.baseRevision,
        });
        const { state, ...header } = rebased;
        const { index } = await saveDocument(storage, queued.name, raw, "assets", state.assets, header, durable.state.assets);
        committedAssets.set(scope, { index, document: rebased });
        committed = rebased;
        recordAssetStorageDocument(scope, rebased);

        const latest = queuedAssetPersists.get(scope);
        if (!latest || latest.token === queued.token) {
            if (latest?.token === queued.token) queuedAssetPersists.delete(scope);
            return committed;
        }

        const nextRebased = rebaseAssetSnapshot({
            document: rebased,
            baseAssets: queued.assets,
            localAssets: latest.assets,
            baseRevision: rebased.storageRevision,
        });
        latest.baseAssets = rebased.state.assets;
        latest.assets = nextRebased.state.assets;
        latest.baseRevision = rebased.storageRevision;
    }
}

async function writeQueuedAssetPersist(scope: string, _token: number) {
    await withGenerationAssetStorageLock(scope, () => commitPendingAssetStorePersistenceLocked(scope));
}

async function readPersistedAssetDocumentForScope(scope: string) {
    const storage = rawDocumentStorage(scope);
    const raw = await storage.getItem(ASSET_STORE_KEY);
    const cached = committedAssets.get(scope);
    if (cached && cached.index === raw) {
        return { storage, raw, document: cached.document, hasInvalidRecords: false };
    }
    const recovery = parseAssetStorageDocumentRecovering(await loadDocument(storage, ASSET_STORE_KEY, raw));
    if (recovery.invalid.length) {
        console.warn("素材本地缓存包含无法恢复的历史记录，已隔离并保留其诊断信息", {
            scope,
            invalid: recovery.invalid,
        });
    }
    return { storage, raw, document: recovery.document, hasInvalidRecords: recovery.invalid.length > 0 };
}

/**
 * 登记一个素材写操作，供登出、切换账号和页面卸载前统一冲刷。
 *
 * 这里不能直接对 finally 返回的 Promise 放任不管：原操作失败时，finally 派生的
 * Promise 也会拒绝并产生未处理拒绝。用 then 的成功/失败分支做同一个清理动作，
 * 既保留原 Promise 给调用方观察真实错误，也不会制造第二条未处理错误链。
 */
function trackAssetOperation<T>(scope: string, operation: Promise<T>) {
    assetOperations.add(operation);
    assetOperationScopes.set(operation, scope);
    const cleanup = () => {
        assetOperations.delete(operation);
        assetOperationScopes.delete(operation);
    };
    void operation.then(cleanup, cleanup);
    return operation;
}

function scheduleQueuedAssetPersist(scope: string) {
    clearAssetPersistTimer(scope);
    const timer = setTimeout(() => {
        if (assetPersistTimers.get(scope) !== timer) return;
        assetPersistTimers.delete(scope);
        const latest = queuedAssetPersists.get(scope);
        if (!latest) return;
        void trackAssetOperation(scope, writeQueuedAssetPersist(scope, latest.token)).catch(() => undefined);
    }, ASSET_PERSIST_DEBOUNCE_MS);
    assetPersistTimers.set(scope, timer);
}

function persistAssetState(name: string, value: StorageValue<AssetStore>) {
    const scope = getActiveUserScope();
    const nextAssets = value.state.assets.map(parseAssetRecordCached);
    const queued = queuedAssetPersists.get(scope);
    const observed = observedAssetPersists.get(scope);
    const baseAssets = assetMemoryStates.get(scope)?.assets ?? observed?.assets ?? [];
    assetMemoryStates.set(scope, { assets: nextAssets });
    if (suppressAssetStorePersistence) return;

    const token = (assetPersistTokens.get(scope) ?? 0) + 1;
    assetPersistTokens.set(scope, token);
    queuedAssetPersists.set(scope, {
        name,
        scope,
        baseAssets: queued?.baseAssets ?? baseAssets,
        baseRevision: queued?.baseRevision ?? observed?.revision ?? 0,
        assets: nextAssets,
        token,
    });
    // 合并短时间内的连续素材变更，减少整库 IndexedDB 读-解析-序列化-写回风暴；
    // flushAssetStorePersistence 与 pagehide 会立即落盘。
    scheduleQueuedAssetPersist(scope);
}

function generationAssetFailureKey(scope: string, effectKey: string) {
    return `${scope}\0${effectKey}`;
}

function trackGenerationAssetOperation<T>(scope: string, effectKey: string, operation: Promise<T>) {
    const failureKey = generationAssetFailureKey(scope, effectKey);
    return trackAssetOperation(
        scope,
        operation.then(
            (value) => {
                generationAssetFailures.delete(failureKey);
                return value;
            },
            (error) => {
                throw error;
            },
        ),
    );
}

export async function flushAssetStorePersistence() {
    const flushedScopes = new Set<string>([getActiveUserScope()]);
    while (true) {
        for (const [scope, timer] of assetPersistTimers) {
            clearTimeout(timer);
            flushedScopes.add(scope);
        }
        assetPersistTimers.clear();

        if (assetOperations.size) {
            for (const operation of assetOperations) {
                const scope = assetOperationScopes.get(operation);
                if (scope) flushedScopes.add(scope);
            }
            await Promise.all([...assetOperations]);
            continue;
        }

        const pending = [...queuedAssetPersists.values()];
        for (const item of pending) flushedScopes.add(item.scope);
        const writes = pending.map(({ scope, token }) => writeQueuedAssetPersist(scope, token));
        if (writes.length) {
            await Promise.all(writes);
            continue;
        }

        await flushGenerationAssetStorageLocks();
        if (!assetOperations.size && !queuedAssetPersists.size && !assetPersistTimers.size) break;
    }

    for (const [key, error] of generationAssetFailures) {
        const separator = key.indexOf("\0");
        const failureScope = separator >= 0 ? key.slice(0, separator) : "";
        if (flushedScopes.has(failureScope)) throw error;
    }
}

if (typeof window !== "undefined") {
    const onPageHide = () => {
        if (assetPersistTimers.size || queuedAssetPersists.size) {
            void flushAssetStorePersistence().catch(() => undefined);
        }
    };
    window.addEventListener("pagehide", onPageHide);
    import.meta.hot?.dispose(() => window.removeEventListener("pagehide", onPageHide));
}

const assetStorage: PersistStorage<AssetStore> = {
    getItem: async (name) => {
        const session = captureUserSession(true);
        const { scope } = session;
        const value = await localForageStorageForScope(scope).getItem(name);
        if (!value) {
            assetMemoryStates.set(scope, { assets: [] });
            observedAssetPersists.set(scope, { assets: [], revision: 0 });
            return null;
        }
        const recovery = parseAssetStorageDocumentRecovering(value);
        if (recovery.invalid.length) {
            console.warn("素材本地缓存包含无法恢复的历史记录，已隔离并保留其诊断信息", {
                scope,
                invalid: recovery.invalid,
            });
        }
        const document = recovery.document;
        // 持久化恢复只恢复结构化记录，不能为每个 resource: key 逐条读取资源元数据或 Blob。
        // 远程资源直接使用受鉴权的 file URL；本地 legacy key 仍恢复为 Blob URL，避免兼容性回归。
        const assets = await Promise.all(
            document.state.assets.map(async (asset) => {
                try {
                    return await normalizePersistedAsset(asset);
                } catch (error) {
                    if (error instanceof DOMException && error.name === "AbortError") throw error;
                    console.warn("单条素材持久化恢复失败，已保留原始记录", { id: asset.id, error });
                    return asset;
                }
            }),
        );
        assertCurrentUserSession(session, true);
        const hydratedDocument = { ...document, state: { assets } };
        assetMemoryStates.set(scope, { assets });
        recordAssetStorageDocument(scope, hydratedDocument);
        return hydratedDocument as unknown as StorageValue<AssetStore>;
    },
    setItem: persistAssetState,
    removeItem: (name) => {
        const scope = getActiveUserScope();
        return localForageStorageForScope(scope).removeItem(name);
    },
};

async function normalizePersistedAsset(asset: Asset): Promise<Asset> {
    asset = parseAssetRecord(asset);
    const storageKey = "data" in asset && asset.data && "storageKey" in asset.data ? asset.data.storageKey : undefined;
    const resourceId = resourceIdFromStorageKey(storageKey);
    if (resourceId) {
        const url = resourceFileUrl(resourceId);
        if (asset.kind === "video" || asset.kind === "audio" || asset.kind === "model") return { ...asset, data: { ...asset.data, url } } as Asset;
        if (asset.kind === "image") return { ...asset, coverUrl: asset.coverUrl.startsWith("blob:") ? url : asset.coverUrl, data: { ...asset.data, dataUrl: url } };
    }

    // 非 resource: key 是早期本地存储格式，必须继续从 localForage 恢复，
    // 但只在确有本地 key 时读取，不让远程资源重新走逐条网络查询。
    if (asset.kind === "video" && storageKey) return { ...asset, data: { ...asset.data, url: await resolveMediaUrl(storageKey, asset.data.url) } };
    if (asset.kind === "audio" && storageKey) return { ...asset, data: { ...asset.data, url: await resolveMediaUrl(storageKey, asset.data.url) } };
    if (asset.kind === "model" && storageKey) return { ...asset, data: { ...asset.data, url: await resolveMediaUrl(storageKey, asset.data.url) } };
    if (asset.kind !== "image") return asset;
    if (storageKey) {
        return {
            ...asset,
            coverUrl: asset.coverUrl.startsWith("blob:") ? await resolveImageUrl(storageKey, asset.coverUrl) : asset.coverUrl,
            data: { ...asset.data, dataUrl: await resolveImageUrl(storageKey, asset.data.dataUrl) },
        };
    }
    return asset;
}

function isInlineImage(asset: Asset): asset is ImageAsset {
    return asset.kind === "image" && !asset.data.storageKey && asset.data.dataUrl.startsWith("data:image/");
}

async function migrateInlineImages(images: ImageAsset[], session: UserSessionSnapshot) {
    const { scope, signal } = session;
    if (legacyImageMigrations.get(scope)?.signal === signal) return;
    legacyImageMigrations.set(scope, session);
    const current = () => !signal.aborted && legacyImageMigrations.get(scope) === session && getActiveUserScope() === scope;
    try {
        // 网络请求不占用素材写锁，也不阻塞切号前的持久化冲刷。和云同步共用按内容计算的幂等键。
        const originals = new Map(images.map((image) => [image.id, image.data.dataUrl]));
        const uploaded = new Map<string, string>();
        for (const dataUrl of new Set(originals.values())) {
            if (!current()) return;
            try {
                const identity = await inlineMediaUploadIdentity(dataUrl);
                if (!current()) return;
                uploaded.set(dataUrl, await uploadInlineDataUrl(dataUrl, identity));
            } catch (error) {
                if (!current()) return;
                console.warn("内嵌图片迁移失败，已保留原始记录", { scope, error: error instanceof Error ? error.message : String(error) });
            }
        }
        if (!current() || !uploaded.size) return;

        await withGenerationAssetStorageLock(scope, async () => {
            if (!current()) return;
            const { document, hasInvalidRecords } = await readPersistedAssetDocumentForScope(scope);
            if (!current() || hasInvalidRecords) return;
            // 其他标签页可能已经删除或替换图片。只改两边都仍引用原图的记录，保留用户新编辑的其他字段。
            const durable = new Map(document.state.assets.filter(isInlineImage).map((image) => [image.id, image.data.dataUrl]));
            let changed = false;
            const assets = useAssetStore.getState().assets.map((asset) => {
                if (!isInlineImage(asset)) return asset;
                const { dataUrl } = asset.data;
                const key = uploaded.get(dataUrl);
                if (!key || originals.get(asset.id) !== dataUrl || durable.get(asset.id) !== dataUrl) return asset;
                const id = resourceIdFromStorageKey(key);
                if (!id) throw new Error("内嵌图片迁移未返回有效的资源标识");
                const url = resourceFileUrl(id);
                changed = true;
                return { ...asset, coverUrl: asset.coverUrl === dataUrl ? url : asset.coverUrl, data: { ...asset.data, dataUrl: url, storageKey: key } };
            });
            if (!changed) return;
            useAssetStore.setState({ assets });
            await commitPendingAssetStorePersistenceLocked(scope);
        });
    } catch (error) {
        if (current()) console.warn("内嵌图片迁移结果未能写入本地缓存", { scope, error });
    } finally {
        if (legacyImageMigrations.get(scope) === session) legacyImageMigrations.delete(scope);
    }
}

export async function generationAssetId(effectKey: string) {
    return `generation_${await sha256Hex(effectKey)}`;
}

export const useAssetStore = create<AssetStore>()(
    persist(
        (set, get) => ({
            hydrated: false,
            assets: [],
            addAsset: (asset) => {
                const now = new Date().toISOString();
                const id = nanoid();
                set((state) => ({ assets: [parseAssetRecordCached(parseAssetRecord({ ...asset, id, createdAt: now, updatedAt: now }) as Asset), ...state.assets] }));
                return id;
            },
            addGenerationAsset: (effectKey, asset, signal) => {
                const scope = getActiveUserScope();
                const publicationBase = observedAssetPersists.get(scope) ?? { assets: get().assets, revision: 0 };
                return trackGenerationAssetOperation(
                    scope,
                    effectKey,
                    (async () => {
                        const id = await generationAssetId(effectKey);
                        let persistedDocument: AssetStorageDocument | null = null;
                        let persistedRaw: string | null = null;
                        let persistedStorage: ReturnType<typeof rawDocumentStorage> | null = null;
                        return insertOrReturnGenerationAsset<Asset>({
                            storageScope: scope,
                            effectKey,
                            assetId: id,
                            createAsset: () => {
                                const now = new Date().toISOString();
                                const created = parseAssetRecordCached(
                                    parseAssetRecord({
                                        ...asset,
                                        id,
                                        createdAt: now,
                                        updatedAt: now,
                                        metadata: { ...asset.metadata, generationEffectKey: effectKey },
                                    }) as Asset,
                                );
                                recordGenerationAssetDefault(scope, id, created);
                                return created;
                            },
                            updateAssets: (updater) => {
                                withAssetStorePersistenceSuppressed(() => {
                                    set((state) => {
                                        if (!persistedDocument) return { assets: updater(state.assets) };
                                        const liveDocument = rebaseAssetSnapshot({
                                            document: persistedDocument,
                                            baseAssets: publicationBase.assets,
                                            localAssets: state.assets,
                                            baseRevision: publicationBase.revision,
                                        });
                                        const generationAssets = updater(persistedDocument.state.assets);
                                        const published = rebaseAssetSnapshot({
                                            document: liveDocument,
                                            baseAssets: persistedDocument.state.assets,
                                            localAssets: generationAssets,
                                            baseRevision: persistedDocument.storageRevision,
                                        });
                                        return { assets: published.state.assets };
                                    });
                                });
                            },
                            readAssets: () => get().assets,
                            readPersistedAssets: async () => {
                                try {
                                    await commitPendingAssetStorePersistenceLocked(scope);
                                    const loaded = await readPersistedAssetDocumentForScope(scope);
                                    persistedStorage = loaded.storage;
                                    persistedRaw = loaded.raw;
                                    persistedDocument = loaded.document;
                                    recordAssetStorageDocument(scope, persistedDocument);
                                    return persistedDocument.state.assets;
                                } catch (error) {
                                    generationAssetFailures.set(generationAssetFailureKey(scope, effectKey), error);
                                    throw error;
                                }
                            },
                            isAssetDeleted: () => Boolean(persistedDocument?.tombstones.assets[id]),
                            requireCrossRealmLock: true,
                            signal,
                            persistAssets: async (assets) => {
                                let storage = persistedStorage;
                                let raw = persistedRaw;
                                let durable = persistedDocument;
                                if (!durable || !storage) {
                                    const loaded = await readPersistedAssetDocumentForScope(scope);
                                    storage = loaded.storage;
                                    raw = loaded.raw;
                                    durable = loaded.document;
                                }
                                const nextDocument: AssetStorageDocument = {
                                    ...durable,
                                    state: { assets },
                                    storageRevision: durable.storageRevision + 1,
                                };
                                const { state, ...header } = nextDocument;
                                try {
                                    const { index } = await saveDocument(storage, ASSET_STORE_KEY, raw, "assets", state.assets, header, durable.state.assets);
                                    committedAssets.set(scope, { index, document: nextDocument });
                                    persistedStorage = storage;
                                    persistedRaw = index;
                                } catch (error) {
                                    generationAssetFailures.set(generationAssetFailureKey(scope, effectKey), error);
                                    throw error;
                                }
                                persistedDocument = nextDocument;
                                recordAssetStorageDocument(scope, nextDocument);
                            },
                        });
                    })(),
                );
            },
            updateAsset: (id, patch) =>
                set((state) => ({
                    assets: state.assets.map((asset) => (asset.id === id ? parseAssetRecordCached(parseAssetRecord({ ...asset, ...patch, updatedAt: new Date().toISOString() }) as Asset) : asset)),
                })),
            removeAsset: async (id) => get().removeAssets([id]),
            removeAssets: async (ids) => {
                const removedIds = new Set(ids);
                for (const id of ids) generationAssetDefaults.get(getActiveUserScope())?.delete(id);
                let remainingAssets: Asset[] = [];
                let hasLocalMedia = false;
                set((state) => {
                    const assets = state.assets.filter((asset) => {
                        if (!removedIds.has(asset.id)) return true;
                        hasLocalMedia ||= !!collectImageStorageKeys(asset).size || !!collectMediaStorageKeys(asset).size;
                        return false;
                    });
                    remainingAssets = assets;
                    return { assets };
                });
                // 没有本地媒体定位时没有需要由该删除动作回收的 Blob；跳过全库扫描，
                // 避免纯文本/远程资源删除依赖浏览器 IndexedDB 驱动。
                if (!hasLocalMedia) return;
                await get().cleanupImages({ assets: remainingAssets });
            },
            replaceAssets: (assets) => set({ assets: assets.map(parseAssetRecordCached) }),
            cleanupImages: async (extra) => {
                const scope = getActiveUserScope();
                const frozenExtraImageKeys = collectImageStorageKeys(extra);
                const frozenExtraMediaKeys = collectMediaStorageKeys(extra);
                await new Promise<void>((resolve, reject) => {
                    window.setTimeout(() =>
                        withGenerationArtifactCommitLock(scope, async () => {
                            // 固定锁序：artifact -> Canvas（释放）-> Asset，避免跨 store 锁重入。
                            const canvasProjects = await withCanvasStorePersistenceLock(scope, async () => {
                                await commitPendingCanvasStorePersistenceLocked(scope);
                                const durableCanvas = parseCanvasStorageDocument(await localForageStorageForScope(scope).getItem(CANVAS_STORE_KEY));
                                return pendingCanvasStorePersistence(scope)?.projects ?? durableCanvas.state.projects;
                            });
                            await withGenerationAssetStorageLock(scope, async () => {
                                await commitPendingAssetStorePersistenceLocked(scope);
                                const durableAssets = (await readPersistedAssetDocumentForScope(scope)).document.state.assets;
                                const references = { projects: canvasProjects, assets: durableAssets };
                                const imageKeys = new Set(frozenExtraImageKeys);
                                const mediaKeys = new Set(frozenExtraMediaKeys);
                                // 单次递归同时收集图片和媒体 storageKey，避免对全部画布和素材对象树重复遍历两遍。
                                const collectBoth = (value: unknown) => {
                                    if (!value || typeof value !== "object") return;
                                    if (Array.isArray(value)) {
                                        for (let i = 0; i < value.length; i += 1) collectBoth(value[i]);
                                        return;
                                    }
                                    const record = value as Record<string, unknown>;
                                    const key = record.storageKey;
                                    if (typeof key === "string") {
                                        if (key.startsWith("image:") || key.startsWith("generation-image:")) imageKeys.add(key);
                                        if (key.includes(":")) mediaKeys.add(key);
                                    }
                                    for (const child of Object.values(record)) collectBoth(child);
                                };
                                collectBoth(references);
                                await cleanupUnusedImages(
                                    [...imageKeys].map((storageKey) => ({ storageKey })),
                                    scope,
                                );
                                await cleanupUnusedMedia(
                                    [...mediaKeys].map((storageKey) => ({ storageKey })),
                                    scope,
                                );
                            });
                        }).then(resolve, reject),
                    );
                });
            },
        }),
        {
            name: ASSET_STORE_KEY,
            storage: assetStorage,
            partialize: (state) => ({ assets: state.assets }) as StorageValue<AssetStore>["state"],
            onRehydrateStorage: () => {
                const session = captureUserSession(true);
                return (state) => {
                    if (session.signal.aborted) return;
                    // hydrated 不参与持久化，跳过无意义的空写回。
                    withAssetStorePersistenceSuppressed(() => {
                        useAssetStore.setState({ hydrated: true });
                    });
                    if (!state || observedAssetPersists.get(session.scope)?.assets !== state.assets) return;
                    const images = state.assets.filter(isInlineImage);
                    if (images.length) void migrateInlineImages(images, session);
                };
            },
        },
    ),
);
