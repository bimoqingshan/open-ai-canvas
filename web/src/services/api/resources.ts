import * as localforageStorage from "@/lib/localforage-storage";
import { assertCurrentUserSession, captureUserSession, getActiveUserScope } from "@/lib/user-scope";
import { workspaceApiPath } from "@/lib/workspace-routes";
import type { DetectedImageGrid } from "@/lib/canvas/image-operation-plan";
import { http, apiBaseURL, ApiError } from "@/services/api/request";
import type { OSSConnectionTestInput, OSSConnectionTestResult, OSSProvider, S3Preset } from "@/lib/oss-settings";

export type RemoteResource = {
    id: string;
    userId: string;
    kind: "image" | "video" | "audio" | "file" | string;
    status: "pending" | "ready" | "failed" | "deleted" | string;
    provider: string;
    endpoint: string;
    bucket: string;
    objectKey: string;
    publicUrl: string;
    mimeType: string;
    size: number;
    width?: number;
    height?: number;
    durationMs?: number;
    etag?: string;
    playbackStatus?: string;
    playbackObjectKey?: string;
    playbackError?: string;
    error?: string;
    createdAt: string;
    updatedAt: string;
};

export type UserOSSSetting = {
    enabled: boolean;
    provider: OSSProvider;
    s3Preset: S3Preset;
    region: string;
    endpoint: string;
    cdnBaseUrl: string;
    cdnAuthMode: "" | "public" | "qiniu" | string;
    requireCDN: boolean;
    allowPrivateProxy: boolean;
    bucket: string;
    accessKeyId: string;
    hasAccessKeySecret: boolean;
    sessionToken?: string;
    hasSessionToken: boolean;
    pathStyle: boolean;
    allowUserS3: boolean;
    publicBaseUrl: string;
    pathPrefix: string;
    testedAt?: string;
    testedDigest?: string;
    historyCount?: number;
    referencedResourceCount?: number;
    updatedAt?: string;
};

export type UserOSSSettingInput = Pick<UserOSSSetting, "enabled" | "provider" | "s3Preset" | "region" | "endpoint" | "cdnBaseUrl" | "bucket" | "accessKeyId" | "pathPrefix" | "pathStyle"> & {
    accessKeySecret?: string;
    sessionToken?: string;
    cdnAuthMode?: "" | "public" | "qiniu" | string;
    requireCDN?: boolean;
    allowPrivateProxy?: boolean;
};

/** totalBytes = baseBytes（后台全局容量）+ purchasedBytes（当前生效的扩容）。 */
export type AccountFileStorageUsage = {
    usedBytes: number;
    totalBytes: number;
    baseBytes: number;
    purchasedBytes: number;
    nextExpiresAt?: string;
    overLimit: boolean;
    overLimitSince?: string;
    readOnlyAt?: string;
    readOnly: boolean;
};

export type ArkPrivateAssetSync = {
    resourceId: string;
    status: "active" | string;
};

export type ResourceUploadPurpose = "resource" | "community_work_video";

export type ResourceUploadMeta = {
    personal?: boolean;
    width?: number;
    height?: number;
    durationMs?: number;
    fileName?: string;
    idempotencyKey?: string;
    expectedUserId?: string;
    purpose?: ResourceUploadPurpose;
    canvasProjectId?: string;
    signal?: AbortSignal;
};

/**
 * 资源直传失败。
 *
 * `permanent` 是这条边界上唯一重要的信息：媒体直传失败后，调用方默认会把文件留在本机
 * IndexedDB，并由云端数据同步用同一幂等键重传（见 user-data-sync 的 uploadLocalStorageKey）。
 * 但鉴权失效、越权、请求本身不合法这几类失败重传多少次都是同样结果，把它们也归入
 * "稍后自动同步" 等于向用户撒谎，必须当场抛出。
 */
export class ResourceUploadError extends Error {
    readonly status?: number;
    /** true 表示重试不会自愈，调用方不得降级为本地暂存。 */
    readonly permanent: boolean;

    constructor(message: string, options: { status?: number; permanent: boolean; cause?: unknown }) {
        super(message, options.cause === undefined ? undefined : { cause: options.cause });
        this.name = "ResourceUploadError";
        this.status = options.status;
        this.permanent = options.permanent;
    }
}

const MAX_RESOURCE_CACHE_ENTRIES = 1000;
const MAX_ACCESS_CACHE_ENTRIES = 1500;
const MAX_PERSISTED_ACCESS_ENTRIES_PER_SCOPE = 500;

function setBoundedMapEntry<K, V>(map: Map<K, V>, key: K, value: V, limit: number) {
    if (map.has(key)) map.delete(key);
    map.set(key, value);
    while (map.size > limit) {
        const oldest = map.keys().next().value;
        if (oldest === undefined) break;
        map.delete(oldest);
    }
}

const resourceCache = new Map<string, RemoteResource>();
const resourceRequests = new Map<string, Promise<RemoteResource>>();
const MAX_MISSING_RESOURCE_IDS = 2000;
const MAX_REFRESH_EPOCHS = 2000;
const missingResourceIds = new Set<string>();
function addMissingResourceId(cacheKey: string) {
    missingResourceIds.delete(cacheKey);
    missingResourceIds.add(cacheKey);
    while (missingResourceIds.size > MAX_MISSING_RESOURCE_IDS) {
        const oldest = missingResourceIds.values().next().value;
        if (oldest === undefined) break;
        missingResourceIds.delete(oldest);
    }
}
export type ResourceAccessPurpose = "display" | "copy" | "download" | "browser-process" | "provider-input" | "ecommerce-export";
export type ResourceAccessVariant = "original" | "playback" | "thumbnail";
export type ResourceAccess = {
    resourceId: string;
    requestedVariant: ResourceAccessVariant;
    actualVariant: ResourceAccessVariant;
    url: string;
    delivery: "cdn" | "origin" | "platform-local" | "platform-proxy";
    issuedAt: string;
    expiresAt?: string;
    refreshAt: string;
    revision: string;
    fallbackReason?: string;
    originalWidth?: number;
    originalHeight?: number;
};

export type ResourceAccessFetchOptions = {
    /** Bypass both in-memory and persisted display-address caches. */
    forceRefresh?: boolean;
    /** Cancel waiting for a queued batch request (e.g. node scrolled off-screen). */
    signal?: AbortSignal;
};

type ResourceAccessBatchItem = { resourceId: string; access?: ResourceAccess; error?: { msg?: string } };
type CachedResourceAccess = { value: ResourceAccess; expiresAt: number };
type ResourceAccessRequestPayload = {
    resourceId: string;
    purpose: ResourceAccessPurpose;
    variant: ResourceAccessVariant;
    downloadName?: string;
};
type PendingResourceAccess = {
    key: string;
    scope: string;
    generation: number;
    refreshEpoch: number;
    payload: ResourceAccessRequestPayload;
    waiters: Array<{ resolve: (value: ResourceAccess) => void; reject: (reason?: unknown) => void }>;
};
const accessCache = new Map<string, CachedResourceAccess>();
type InFlightAccessRequest = {
    promise: Promise<ResourceAccess>;
    controller: AbortController;
    activeWaiters: number;
    unabortable: boolean;
    settled: boolean;
    refresh?: Promise<ResourceAccess>;
    onAbort?: () => void;
};
const accessRequests = new Map<string, InFlightAccessRequest>();
const nonForcedAccessRequests = new Map<string, InFlightAccessRequest>();
const pendingResourceAccess = new Map<string, PendingResourceAccess>();
const accessRefreshEpochs = new Map<string, number>();
let resourceAccessBatchTimer: ReturnType<typeof setTimeout> | undefined;

const persistedAccessIndexByScope = new Map<string, string[]>();
const sweptAccessScopes = new Set<string>();

function getPersistedAccessStorage(scope: string) {
    return typeof localforageStorage.resourceAccessStorageForScope === "function" ? localforageStorage.resourceAccessStorageForScope(scope) : localforageStorage.localForageStorageForScope(scope);
}

function persistedDisplayAccessKey(resourceId: string, variant: ResourceAccessVariant) {
    const version = variant === "thumbnail" ? 3 : 1;
    return `resource-access-v${version}:${resourceId}:${variant}`;
}

function shouldPersistDisplayAccess(value: ResourceAccess) {
    // 只跨页面缓存 OSS/CDN 直连地址；平台本地/代理地址仍只在内存中保留，避免把平台签名凭据落到持久存储。
    return value.delivery === "cdn" || value.delivery === "origin";
}

function resourceAccessCacheExpiry(value: ResourceAccess, now = Date.now()) {
    const expiresAt = value.expiresAt ? new Date(value.expiresAt).getTime() : Number.NaN;
    if (Number.isFinite(expiresAt) && expiresAt <= now + 1_000) return now;
    const refreshAt = value.refreshAt ? new Date(value.refreshAt).getTime() : Number.NaN;
    const candidates = [Number.isFinite(refreshAt) && refreshAt > now ? refreshAt : Number.POSITIVE_INFINITY, Number.isFinite(expiresAt) && expiresAt > now ? expiresAt - 15_000 : Number.POSITIVE_INFINITY].filter(Number.isFinite);
    if (candidates.length) return Math.max(now, Math.min(...candidates));
    return now + 5 * 60_000;
}

function scheduleSweepExpiredPersistedAccess(scope: string) {
    if (sweptAccessScopes.has(scope)) return;
    const storage = getPersistedAccessStorage(scope);
    if (!("keys" in storage) || typeof storage.keys !== "function") return;
    sweptAccessScopes.add(scope);
    void storage
        .keys()
        .then(async (logicalKeys: string[]) => {
            const now = Date.now();
            const liveKeys: string[] = [];
            const accessKeys = logicalKeys.filter((logicalKey) => logicalKey.startsWith("resource-access-"));
            const expiredKeys: string[] = [];
            for (let offset = 0; offset < accessKeys.length; offset += 8) {
                const batch = accessKeys.slice(offset, offset + 8);
                await Promise.all(
                    batch.map(async (logicalKey) => {
                        try {
                            const raw = await storage.getItem(logicalKey);
                            if (!raw) {
                                expiredKeys.push(logicalKey);
                                return;
                            }
                            const parsed = JSON.parse(raw) as Partial<CachedResourceAccess>;
                            const actualExpiresAt = parsed.value?.expiresAt ? new Date(parsed.value.expiresAt).getTime() : Number.NaN;
                            if (!parsed.value?.url || typeof parsed.expiresAt !== "number" || parsed.expiresAt <= now || (Number.isFinite(actualExpiresAt) && actualExpiresAt <= now + 1_000)) {
                                expiredKeys.push(logicalKey);
                            } else {
                                liveKeys.push(logicalKey);
                            }
                        } catch {
                            expiredKeys.push(logicalKey);
                        }
                    }),
                );
            }
            for (let offset = 0; offset < expiredKeys.length; offset += 8) {
                await Promise.all(expiredKeys.slice(offset, offset + 8).map((key) => Promise.resolve(storage.removeItem(key)).catch(() => undefined)));
            }
            // 合并清扫期间并发写入的新 key，避免覆盖 persistedAccessIndexByScope 削弱容量淘汰。
            const concurrentKeys = persistedAccessIndexByScope.get(scope) || [];
            const mergedKeys = [...liveKeys];
            const seen = new Set(mergedKeys);
            for (const key of concurrentKeys) {
                if (!seen.has(key)) {
                    seen.add(key);
                    mergedKeys.push(key);
                }
            }
            while (mergedKeys.length > MAX_PERSISTED_ACCESS_ENTRIES_PER_SCOPE) {
                const evicted = mergedKeys.shift();
                if (evicted) await Promise.resolve(storage.removeItem(evicted)).catch(() => undefined);
            }
            persistedAccessIndexByScope.set(scope, mergedKeys);
        })
        .catch(() => {
            sweptAccessScopes.delete(scope);
        });
}

async function readPersistedDisplayAccess(scope: string, resourceId: string, variant: ResourceAccessVariant): Promise<CachedResourceAccess | undefined> {
    const storage = getPersistedAccessStorage(scope);
    const storageKey = persistedDisplayAccessKey(resourceId, variant);
    try {
        const raw = await storage.getItem(storageKey);
        if (!raw) return undefined;
        const parsed = JSON.parse(raw) as Partial<CachedResourceAccess>;
        if (!parsed.value?.url || !shouldPersistDisplayAccess(parsed.value) || typeof parsed.expiresAt !== "number") return undefined;
        const actualExpiresAt = parsed.value.expiresAt ? new Date(parsed.value.expiresAt).getTime() : Number.NaN;
        if (parsed.expiresAt <= Date.now() || (Number.isFinite(actualExpiresAt) && actualExpiresAt <= Date.now() + 1_000)) {
            await storage.removeItem(storageKey);
            return undefined;
        }
        return parsed as CachedResourceAccess;
    } catch {
        // 签名地址缓存只是性能优化，存储不可用或数据损坏时继续走后端签发。
        return undefined;
    }
}

async function persistDisplayAccess(scope: string, resourceId: string, variant: ResourceAccessVariant, entry: CachedResourceAccess) {
    if (!shouldPersistDisplayAccess(entry.value) || entry.expiresAt <= Date.now()) return;
    scheduleSweepExpiredPersistedAccess(scope);
    const storage = getPersistedAccessStorage(scope);
    const storageKey = persistedDisplayAccessKey(resourceId, variant);
    try {
        await storage.setItem(storageKey, JSON.stringify(entry));
        let keys = persistedAccessIndexByScope.get(scope);
        if (!keys) {
            keys = [];
            persistedAccessIndexByScope.set(scope, keys);
        }
        const existingIndex = keys.indexOf(storageKey);
        if (existingIndex >= 0) keys.splice(existingIndex, 1);
        keys.push(storageKey);
        while (keys.length > MAX_PERSISTED_ACCESS_ENTRIES_PER_SCOPE) {
            const evicted = keys.shift();
            if (evicted) void Promise.resolve(storage.removeItem(evicted)).catch(() => undefined);
        }
    } catch {
        // 不把本地缓存失败升级为资源访问失败。
    }
}
let accessGeneration = 0;

/**
 * Drop every in-memory access descriptor when the authenticated scope changes.
 * Signed URLs are credentials, so an old request must not be allowed to publish
 * its result into the next account's cache after a logout/login race.
 */
export function clearResourceAccessCache() {
    accessGeneration += 1;
    if (resourceAccessBatchTimer !== undefined) {
        clearTimeout(resourceAccessBatchTimer);
        resourceAccessBatchTimer = undefined;
    }
    const abortError = new DOMException("资源访问请求已因账号切换失效", "AbortError");
    pendingResourceAccess.forEach((entry) => entry.waiters.forEach((waiter) => waiter.reject(abortError)));
    pendingResourceAccess.clear();
    accessRefreshEpochs.clear();
    accessCache.clear();
    accessRequests.clear();
    nonForcedAccessRequests.clear();
    resourceCache.clear();
    resourceRequests.clear();
    missingResourceIds.clear();
    persistedAccessIndexByScope.clear();
    sweptAccessScopes.clear();
}

export function resourceStorageKey(id: string) {
    return `resource:${id}`;
}

export function getUserOSSSetting(signal?: AbortSignal) {
    return http.get<{ setting: UserOSSSetting }>("/settings/oss", { signal });
}

export function updateUserOSSSetting(input: UserOSSSettingInput) {
    return http.patch<{ setting: UserOSSSetting }>("/settings/oss", input);
}

export function testUserOSSConnection(input: OSSConnectionTestInput) {
    return http.post<OSSConnectionTestResult>("/settings/oss/test", input);
}

export async function getAccountFileStorageUsage() {
    const data = await http.get<{ usage: AccountFileStorageUsage }>("/resources/storage-usage");
    return data.usage;
}

export async function syncResourceToArkPrivateAsset(id: string) {
    const data = await http.post<{ sync: ArkPrivateAssetSync }>(`/resources/${encodeURIComponent(id)}/ark-private-asset`);
    return data.sync;
}

export async function detectResourceImageGrid(id: string) {
    const data = await http.get<{ grid: DetectedImageGrid | null }>(`/resources/${encodeURIComponent(id)}/image-grid`);
    return data.grid;
}

const BARE_RESOURCE_ID_PATTERN = /^[0-9a-f]{32}$/i;

export function resourceIdFromStorageKey(storageKey?: string) {
    const trimmed = storageKey?.trim() || "";
    if (trimmed.startsWith("resource:")) return trimmed.slice("resource:".length).trim();
    return BARE_RESOURCE_ID_PATTERN.test(trimmed) ? trimmed.toLowerCase() : "";
}

export function isResourceUrl(url?: string) {
    const base = String(apiBaseURL).replace(/\/+$/, "");
    const path = url?.split(/[?#]/, 1)[0] || "";
    if (!path.startsWith(base)) return false;
    const suffix = path.slice(base.length);
    return /^(?:\/teams\/[^/]+\/workspace)?\/resources\/[^/]+\/file$/.test(suffix);
}

// 超过 2MB 或社区作品视频走会话上传（对象存储支持时优先浏览器直传 S3，不绕经服务端跨洋中转；不支持时自动回落服务端分片）。
const DIRECT_SESSION_THRESHOLD = 2 << 20;
const CHUNK_UPLOAD_RETRIES = 2;
const SERVER_CHUNK_MAX_RETRIES = 2;
const DIRECT_PART_RETRIES = 3;

type DirectUploadPlanResponse = {
    multipart: boolean;
    partSize: number;
    partCount: number;
    concurrency: number;
    putUrl?: string;
    partUrls?: string[];
    contentType?: string;
};

type UploadSessionResponse = {
    uploadId: string;
    mode?: "direct-s3" | "server-chunks";
    chunkSize: number;
    chunkCount: number;
    direct?: DirectUploadPlanResponse;
};

class DirectUploadFallbackError extends Error {
    uploadId?: string;

    constructor(message: string, uploadId?: string) {
        super(message);
        this.name = "DirectUploadFallbackError";
        this.uploadId = uploadId;
    }
}

function roundedPositiveInt(value?: number): number | undefined {
    if (typeof value !== "number" || !Number.isFinite(value) || value <= 0) return undefined;
    const rounded = Math.round(value);
    return rounded > 0 ? rounded : undefined;
}

export async function uploadResourceFile(file: Blob, kind: "image" | "video" | "audio" | "file", meta?: ResourceUploadMeta, onProgress?: (uploadedBytes: number, totalBytes: number) => void): Promise<RemoteResource> {
    const scope = meta?.personal ? captureUserSession().userId : getActiveUserScope();
    const name = meta?.fileName || (file instanceof File ? file.name : `${kind}.${extensionFromMime(file.type, kind)}`);
    // 会话直传 / 分片与 multipart 路径的失败统一归一成 ResourceUploadError，
    // 否则调用方只能靠文案猜测该重试还是该报错。
    try {
        if (meta?.purpose === "community_work_video" || file.size > DIRECT_SESSION_THRESHOLD) {
            const resource = await uploadFileViaSession(file, name, kind, meta, onProgress);
            setBoundedMapEntry(resourceCache, resourceCacheKey(resource.id, scope), resource, MAX_RESOURCE_CACHE_ENTRIES);
            return resource;
        }
        const formData = new FormData();
        formData.append("kind", kind);
        formData.append("file", file, name);
        const width = roundedPositiveInt(meta?.width);
        const height = roundedPositiveInt(meta?.height);
        const durationMs = roundedPositiveInt(meta?.durationMs);
        if (width) formData.append("width", String(width));
        if (height) formData.append("height", String(height));
        if (durationMs) formData.append("durationMs", String(durationMs));
        const data = await http.post<{ resource: RemoteResource }>("/resources", formData, {
            ...scopedUploadConfig(meta, uploadRequestConfig(meta?.idempotencyKey, file.size)),
            onUploadProgress: onProgress
                ? ({ loaded, total }) => {
                      if (total && total > 0) onProgress(Math.min(file.size, (file.size * loaded) / total), file.size);
                  }
                : undefined,
        });
        setBoundedMapEntry(resourceCache, resourceCacheKey(data.resource.id, scope), data.resource, MAX_RESOURCE_CACHE_ENTRIES);
        return data.resource;
    } catch (error) {
        throw normalizeUploadError(error);
    }
}

class DirectUploadHTTPError extends Error {
    readonly status: number;

    constructor(status: number, message: string) {
        super(message);
        this.name = "DirectUploadHTTPError";
        this.status = status;
    }
}

function abortableDelay(ms: number, signal?: AbortSignal): Promise<void> {
    if (signal?.aborted) return Promise.reject(new DOMException("上传已取消", "AbortError"));
    return new Promise<void>((resolve, reject) => {
        const timer = setTimeout(() => {
            signal?.removeEventListener("abort", onAbort);
            resolve();
        }, ms);
        const onAbort = () => {
            clearTimeout(timer);
            reject(new DOMException("上传已取消", "AbortError"));
        };
        signal?.addEventListener("abort", onAbort, { once: true });
    });
}

function matchesExpectedUser(expectedUserId: string | undefined, snapshot: { scope: string; userId: string }) {
    return !expectedUserId || expectedUserId === snapshot.scope || expectedUserId === snapshot.userId;
}

async function uploadFileViaSession(file: Blob, name: string, kind: "image" | "video" | "audio" | "file", meta: ResourceUploadMeta | undefined, onProgress?: (uploadedBytes: number, totalBytes: number) => void) {
    const initialSession = captureUserSession();
    const expectedUserId = meta?.expectedUserId;
    if (!matchesExpectedUser(expectedUserId, initialSession)) throw new DOMException("账号已切换", "AbortError");
    let directPreferred = true;
    let fallbackFromUploadId: string | undefined;
    const abortPendingFallback = async () => {
        if (!fallbackFromUploadId) return;
        const idToAbort = fallbackFromUploadId;
        fallbackFromUploadId = undefined;
        await abortUploadSession(idToAbort, meta);
    };
    for (let attempt = 0; attempt < CHUNK_UPLOAD_RETRIES; attempt++) {
        try {
            const result = await runUploadSession(file, name, kind, meta, directPreferred, onProgress, fallbackFromUploadId, () => {
                fallbackFromUploadId = undefined;
            });
            fallbackFromUploadId = undefined;
            return result;
        } catch (error) {
            if (error instanceof DOMException && error.name === "AbortError") {
                await abortPendingFallback();
                throw error;
            }
            if (meta?.signal?.aborted) {
                await abortPendingFallback();
                throw error;
            }
            try {
                assertCurrentUserSession(initialSession);
                if (!matchesExpectedUser(expectedUserId, captureUserSession())) throw error;
            } catch {
                await abortPendingFallback();
                throw error;
            }
            if (error instanceof DirectUploadFallbackError && directPreferred) {
                // 浏览器直传被 CORS、403/405 签名策略或客户端网络策略拦截时，立刻降级走服务端分片上传，
                // 并带上原直传会话 ID 交由服务端原子中止并免除社区作品视频日额度重复扣减。
                directPreferred = false;
                fallbackFromUploadId = error.uploadId;
                attempt -= 1;
                continue;
            }
            const nonRetryableApi = error instanceof ApiError && error.status !== undefined && (!error.retryable || error.status === 429);
            const nonRetryableDirect = error instanceof DirectUploadHTTPError && error.status >= 400 && error.status < 500 && error.status !== 403 && error.status !== 408 && error.status !== 429;
            if (nonRetryableApi || nonRetryableDirect || attempt === CHUNK_UPLOAD_RETRIES - 1) {
                await abortPendingFallback();
                throw error;
            }
        }
    }
    await abortPendingFallback();
    throw new Error("上传失败");
}

async function abortUploadSession(uploadId: string, meta?: ResourceUploadMeta) {
    try {
        await http.delete(`/resources/uploads/${encodeURIComponent(uploadId)}`, {
            personal: meta?.personal,
            headers: meta?.expectedUserId ? { "X-Canvas-Expected-User": meta.expectedUserId } : undefined,
            timeout: 5_000,
        });
    } catch {
        // 取消清理失败不覆盖原始上传异常。
    }
}

async function runUploadSession(
    file: Blob,
    name: string,
    kind: "image" | "video" | "audio" | "file",
    meta: ResourceUploadMeta | undefined,
    directPreferred: boolean,
    onProgress?: (uploadedBytes: number, totalBytes: number) => void,
    fallbackFromUploadId?: string,
    onSessionCreated?: () => void,
) {
    const userSession = captureUserSession();
    const retrySignal = meta?.signal ? AbortSignal.any([userSession.signal, meta.signal]) : userSession.signal;
    const session = await http.post<UploadSessionResponse>(
        "/resources/uploads",
        {
            fileName: name,
            kind,
            mimeType: file.type || undefined,
            size: file.size,
            width: roundedPositiveInt(meta?.width),
            height: roundedPositiveInt(meta?.height),
            durationMs: roundedPositiveInt(meta?.durationMs),
            purpose: meta?.purpose,
            canvasProjectId: meta?.canvasProjectId,
            directPreferred,
            ...(fallbackFromUploadId ? { fallbackFromUploadId } : {}),
        },
        scopedUploadConfig(meta, uploadRequestConfig(meta?.idempotencyKey)),
    );
    onSessionCreated?.();

    if (session.mode === "direct-s3" && session.direct) {
        return await runDirectS3Session(session.uploadId, session.direct, file, meta, onProgress);
    }

    try {
        for (let index = 0; index < session.chunkCount; index++) {
            const start = index * session.chunkSize;
            const end = Math.min(file.size, start + session.chunkSize);
            const blob = file.slice(start, end);
            for (let chunkAttempt = 0; ; chunkAttempt++) {
                try {
                    const chunkConfig = scopedUploadConfig(meta);
                    // raw 二进制直传，与后端按裸 body 逐片落盘对齐。
                    await http.put<{ index: number }>(`/resources/uploads/${encodeURIComponent(session.uploadId)}/chunks/${index}`, blob, {
                        ...chunkConfig,
                        timeout: uploadTimeoutMs(blob.size),
                        headers: { ...chunkConfig.headers, "Content-Type": "application/octet-stream" },
                        onUploadProgress: onProgress ? ({ loaded }) => onProgress(start + Math.min(loaded, blob.size), file.size) : undefined,
                    });
                    break;
                } catch (error) {
                    if (error instanceof DOMException && error.name === "AbortError") throw error;
                    if (retrySignal.aborted) throw new DOMException("上传已取消", "AbortError");
                    if (error instanceof ApiError && error.status !== undefined && !error.retryable) throw error;
                    if (chunkAttempt >= SERVER_CHUNK_MAX_RETRIES) throw error;
                    await abortableDelay(500 * (chunkAttempt + 1), retrySignal);
                }
            }
            onProgress?.(Math.min(end, file.size), file.size);
        }
        // 合并时后端要把整份文件写入存储（对象存储为同步上传），超时按整份大小计算。
        const complete = await http.post<{ resource: RemoteResource }>(`/resources/uploads/${encodeURIComponent(session.uploadId)}/complete`, undefined, {
            ...scopedUploadConfig(meta),
            timeout: uploadTimeoutMs(file.size),
        });
        return complete.resource;
    } catch (error) {
        await abortUploadSession(session.uploadId, meta);
        throw error;
    }
}

async function runDirectS3Session(uploadId: string, direct: DirectUploadPlanResponse, file: Blob, meta: ResourceUploadMeta | undefined, onProgress?: (uploadedBytes: number, totalBytes: number) => void) {
    const userSession = captureUserSession();
    const sessionAbort = new AbortController();
    const forwardAbort = () => sessionAbort.abort();
    if (meta?.signal?.aborted || userSession.signal.aborted) sessionAbort.abort();
    else {
        meta?.signal?.addEventListener("abort", forwardAbort, { once: true });
        userSession.signal.addEventListener("abort", forwardAbort, { once: true });
    }
    try {
        if (!direct.multipart && direct.putUrl) {
            await putBlobDirectWithRetry(direct.putUrl, file, direct.contentType || file.type || "application/octet-stream", true, sessionAbort.signal, (loaded) => onProgress?.(Math.min(Math.max(0, file.size - 1), loaded), file.size));
            const complete = await http.post<{ resource: RemoteResource }>(`/resources/uploads/${encodeURIComponent(uploadId)}/complete`, {}, { ...scopedUploadConfig(meta), timeout: 60_000 });
            onProgress?.(file.size, file.size);
            return complete.resource;
        }

        const partUrls = direct.partUrls || [];
        if (!partUrls.length) {
            throw new DirectUploadFallbackError("对象存储未返回分片直传地址");
        }
        const partLoaded = new Array<number>(partUrls.length).fill(0);
        const completedParts = new Array<{ partNumber: number; etag: string }>(partUrls.length);
        const reportProgress = () => {
            if (!onProgress) return;
            const totalLoaded = partLoaded.reduce((sum, value) => sum + value, 0);
            onProgress(Math.min(Math.max(0, file.size - 1), totalLoaded), file.size);
        };

        const uploadSinglePart = async (index: number) => {
            const start = index * direct.partSize;
            const end = Math.min(file.size, start + direct.partSize);
            const chunk = file.slice(start, end);
            const etag = await putBlobDirectWithRetry(partUrls[index], chunk, undefined, index === 0, sessionAbort.signal, (loaded) => {
                partLoaded[index] = Math.min(chunk.size, loaded);
                reportProgress();
            });
            if (!etag) {
                if (index === 0) throw new DirectUploadFallbackError("对象存储直传未暴露 ETag 响应头");
                throw new Error(`分片 ${index + 1} 缺少 ETag`);
            }
            partLoaded[index] = chunk.size;
            reportProgress();
            completedParts[index] = { partNumber: index + 1, etag };
        };

        // 先探测第 0 片（若目标桶未开 CORS，立刻触发降级，不浪费并发请求），随后并发上传剩余分片。
        await uploadSinglePart(0);
        if (partUrls.length > 1) {
            let cursor = 1;
            const workers = Math.max(1, Math.min(direct.concurrency || 3, partUrls.length - 1));
            await Promise.all(
                Array.from({ length: workers }, async () => {
                    while (cursor < partUrls.length && !sessionAbort.signal.aborted) {
                        const nextIndex = cursor;
                        cursor += 1;
                        if (sessionAbort.signal.aborted) throw new DOMException("上传已取消", "AbortError");
                        await uploadSinglePart(nextIndex);
                    }
                }),
            );
        }

        if (sessionAbort.signal.aborted) throw new DOMException("上传已取消", "AbortError");
        if (completedParts.length !== partUrls.length || completedParts.some((part) => !part?.etag)) {
            throw new Error("直传分片未全部完成，已中止提交");
        }

        const completeTimeoutMs = Math.min(600_000, Math.max(120_000, partUrls.length * 3_000));
        const complete = await http.post<{ resource: RemoteResource }>(`/resources/uploads/${encodeURIComponent(uploadId)}/complete`, { parts: completedParts }, { ...scopedUploadConfig(meta), timeout: completeTimeoutMs });
        onProgress?.(file.size, file.size);
        return complete.resource;
    } catch (error) {
        sessionAbort.abort();
        if (error instanceof DirectUploadFallbackError) {
            error.uploadId = uploadId;
            throw error;
        }
        await abortUploadSession(uploadId, meta);
        throw error;
    } finally {
        meta?.signal?.removeEventListener("abort", forwardAbort);
        userSession.signal.removeEventListener("abort", forwardAbort);
    }
}

async function putBlobDirectWithRetry(url: string, blob: Blob, contentType: string | undefined, allowFallbackOnNetworkError: boolean, signal: AbortSignal | undefined, onProgress: (loadedBytes: number) => void) {
    const maxAttempts = allowFallbackOnNetworkError ? 2 : DIRECT_PART_RETRIES;
    for (let attempt = 0; attempt < maxAttempts; attempt++) {
        try {
            return await putBlobDirectXHR(url, blob, contentType, signal, onProgress, allowFallbackOnNetworkError);
        } catch (error) {
            if (signal?.aborted || (error instanceof DOMException && error.name === "AbortError")) throw error;
            if (error instanceof DirectUploadFallbackError && allowFallbackOnNetworkError) throw error;
            if (error instanceof DirectUploadHTTPError) {
                if (error.status === 403 || error.status === 405) {
                    // 任意分片遇到 403（预签名过期/桶策略拦截）或 405 均降级回服务端分片上传，
                    // 避免长视频后半段预签名过期直接误判为永久失败。
                    throw new DirectUploadFallbackError(error.message);
                }
                if (error.status >= 400 && error.status < 500 && error.status !== 408 && error.status !== 429) {
                    throw error;
                }
            }
            if (attempt === maxAttempts - 1) throw error;
            await abortableDelay(1000 * (attempt + 1), signal);
        }
    }
    throw new Error("对象存储直传失败");
}

function putBlobDirectXHR(url: string, blob: Blob, contentType: string | undefined, signal: AbortSignal | undefined, onProgress: (loadedBytes: number) => void, allowFallbackOnNetworkError = false): Promise<string> {
    return new Promise<string>((resolve, reject) => {
        if (signal?.aborted) {
            reject(new DOMException("上传已取消", "AbortError"));
            return;
        }
        const xhr = new XMLHttpRequest();
        let bytesUploaded = 0;
        const onAbort = () => xhr.abort();
        signal?.addEventListener("abort", onAbort, { once: true });
        const cleanup = () => signal?.removeEventListener("abort", onAbort);

        xhr.open("PUT", url, true);
        xhr.timeout = uploadTimeoutMs(blob.size);
        if (contentType) xhr.setRequestHeader("Content-Type", contentType);
        xhr.upload.onprogress = (event) => {
            if (event.lengthComputable) {
                bytesUploaded = event.loaded;
                onProgress(event.loaded);
            }
        };
        xhr.onload = () => {
            cleanup();
            if (xhr.status >= 200 && xhr.status < 300) {
                resolve((xhr.getResponseHeader("ETag") || "").trim());
                return;
            }
            reject(new DirectUploadHTTPError(xhr.status, `对象存储直传失败（HTTP ${xhr.status}）`));
        };
        xhr.onerror = () => {
            cleanup();
            if (bytesUploaded === 0 || allowFallbackOnNetworkError) {
                reject(new DirectUploadFallbackError("浏览器直传对象存储被拦截或网络不可达"));
                return;
            }
            reject(new Error("对象存储直传网络中断，请重试"));
        };
        xhr.ontimeout = () => {
            cleanup();
            if (allowFallbackOnNetworkError) {
                reject(new DirectUploadFallbackError("对象存储直传超时，已切换服务端分片上传"));
                return;
            }
            reject(new Error("对象存储分片上传超时，请重试"));
        };
        xhr.onabort = () => {
            cleanup();
            reject(new DOMException("上传已取消", "AbortError"));
        };
        xhr.send(blob);
    });
}

// 失败分类直接复用 request() 已经算好的 ApiError.retryable（408/425/429/5xx 可重试），
// 不在这里另起一套响应码判断，避免两处规则漂移。
// 差别只有一处：没有拿到任何 HTTP 响应（断网、超时）时 retryable 为 false，
// 但这种失败恰恰是最该退回本机等待重传的，因此单独按瞬时处理。
function normalizeUploadError(error: unknown): ResourceUploadError {
    if (error instanceof ResourceUploadError) return error;
    // 请求取消不是上传失败，保持原始语义交给调用方。
    if (error instanceof DOMException && error.name === "AbortError") throw error;
    if (error instanceof ApiError) {
        const status = error.status;
        const permanent = status !== undefined && !error.retryable;
        // 即使误超 50MB multipart 上限（后端 http.MaxBytesError），也给出可读中文而非英文裸错。
        if (status === 400 && /body too large|MaxBytes/i.test(error.message)) {
            return new ResourceUploadError("文件过大，请使用小于 50MB 的文件或稍后重试", { status, permanent: true, cause: error });
        }
        if (status === 413) return new ResourceUploadError("文件过大，无法上传", { status, permanent: true, cause: error });
        return new ResourceUploadError(error.message || "上传失败", { status, permanent, cause: error });
    }
    if (error instanceof DirectUploadHTTPError) {
        const permanent = error.status >= 400 && error.status < 500 && error.status !== 403 && error.status !== 408 && error.status !== 429;
        return new ResourceUploadError(error.message, { status: error.status, permanent, cause: error });
    }
    return new ResourceUploadError(error instanceof Error ? error.message : "上传失败", { permanent: false, cause: error });
}

export async function importResourceFromUrl(url: string, kind: "image" | "video" | "audio" | "file", meta?: Omit<ResourceUploadMeta, "fileName">) {
    const data = await http.post<{ resource: RemoteResource }>(
        "/resources/import",
        { url, kind, width: roundedPositiveInt(meta?.width), height: roundedPositiveInt(meta?.height), durationMs: roundedPositiveInt(meta?.durationMs) },
        scopedUploadConfig(meta, uploadRequestConfig(meta?.idempotencyKey)),
    );
    setBoundedMapEntry(resourceCache, resourceCacheKey(data.resource.id), data.resource, MAX_RESOURCE_CACHE_ENTRIES);
    return data.resource;
}

const UPLOAD_TIMEOUT_FLOOR_MS = 60_000;
const UPLOAD_TIMEOUT_CEIL_MS = 15 * 60_000;
// 按 64KB/s（约 0.5Mbps）的保守上行带宽估算传输时间，再加一分钟留给服务端保存；50MB 约 14 分钟，仍在 15 分钟上限内。
// 固定 60s 会让慢网下的大文件必然超时，退回本机后在同步时再完整重传一遍。
const UPLOAD_MIN_BYTES_PER_SECOND = 64 * 1024;

export function uploadTimeoutMs(bytes = 0) {
    const transferMs = Math.ceil(Math.max(0, bytes) / UPLOAD_MIN_BYTES_PER_SECOND) * 1000;
    return Math.min(UPLOAD_TIMEOUT_CEIL_MS, UPLOAD_TIMEOUT_FLOOR_MS + transferMs);
}

function uploadRequestConfig(idempotencyKey?: string, bytes?: number) {
    const value = idempotencyKey?.trim();
    return { timeout: uploadTimeoutMs(bytes), ...(value ? { headers: { "X-Idempotency-Key": value } } : {}) };
}

function scopedUploadConfig(meta?: ResourceUploadMeta, config?: ReturnType<typeof uploadRequestConfig>) {
    const snapshot = captureUserSession();
    if (meta?.signal?.aborted || !matchesExpectedUser(meta?.expectedUserId, snapshot)) throw new DOMException("账号已切换", "AbortError");
    return { ...config, personal: meta?.personal, signal: meta?.signal, headers: { ...config?.headers, ...(meta?.expectedUserId ? { "X-Canvas-Expected-User": meta.expectedUserId } : {}) } };
}

export function getResource(id: string): Promise<RemoteResource> {
    const generation = accessGeneration;
    const scope = getActiveUserScope();
    const cacheKey = resourceCacheKey(id);
    const cached = resourceCache.get(cacheKey);
    if (cached) return Promise.resolve(cached);
    if (missingResourceIds.has(cacheKey)) return Promise.reject(new Error("资源不存在或已被删除"));
    const pending = resourceRequests.get(cacheKey);
    if (pending) return pending;
    const task = http
        .get<{ resource: RemoteResource }>(`/resources/${encodeURIComponent(id)}`)
        .then((data) => {
            assertResourceRequestCurrent(generation, scope);
            setBoundedMapEntry(resourceCache, cacheKey, data.resource, MAX_RESOURCE_CACHE_ENTRIES);
            return data.resource;
        })
        .catch((error) => {
            assertResourceRequestCurrent(generation, scope);
            if (error instanceof ApiError && error.status === 404) addMissingResourceId(cacheKey);
            throw error;
        })
        .finally(() => {
            if (resourceRequests.get(cacheKey) === task) resourceRequests.delete(cacheKey);
        });
    resourceRequests.set(cacheKey, task);
    return task;
}

// refreshResource 绕过缓存强制拉取资源最新状态（转码副本就绪轮询用），并回写缓存。
export function refreshResource(id: string): Promise<RemoteResource> {
    const generation = accessGeneration;
    const scope = getActiveUserScope();
    const cacheKey = resourceCacheKey(id);
    return http.get<{ resource: RemoteResource }>(`/resources/${encodeURIComponent(id)}`, { timeout: 15_000 }).then((data) => {
        assertResourceRequestCurrent(generation, scope);
        setBoundedMapEntry(resourceCache, cacheKey, data.resource, MAX_RESOURCE_CACHE_ENTRIES);
        missingResourceIds.delete(cacheKey);
        return data.resource;
    });
}

function assertResourceRequestCurrent(generation: number, scope: string) {
    if (generation !== accessGeneration || scope !== getActiveUserScope()) {
        throw new DOMException("资源请求已因账号切换失效", "AbortError");
    }
}

const RESOURCE_ACCESS_BATCH_LIMIT = 100;
const RESOURCE_ACCESS_BATCH_DELAY_MS = 16;

function resourceAccessAbortError() {
    return new DOMException("资源访问请求已因账号切换失效", "AbortError");
}

function scheduleResourceAccessBatch() {
    if (resourceAccessBatchTimer !== undefined) return;
    resourceAccessBatchTimer = setTimeout(() => {
        resourceAccessBatchTimer = undefined;
        void flushResourceAccessBatch();
    }, RESOURCE_ACCESS_BATCH_DELAY_MS);
}

function enqueueResourceAccess(entry: Omit<PendingResourceAccess, "waiters">, signal?: AbortSignal) {
    return new Promise<ResourceAccess>((resolve, reject) => {
        if (signal?.aborted) {
            reject(resourceAccessAbortError());
            return;
        }
        let targetEntry!: PendingResourceAccess;
        let onAbort: (() => void) | undefined;
        const cleanup = () => {
            if (signal && onAbort) {
                signal.removeEventListener("abort", onAbort);
                onAbort = undefined;
            }
        };
        const waiter = {
            resolve: (value: ResourceAccess) => {
                cleanup();
                resolve(value);
            },
            reject: (reason?: unknown) => {
                cleanup();
                reject(reason);
            },
        };
        let pendingEntry = pendingResourceAccess.get(entry.key);
        if (pendingEntry && pendingEntry.scope === entry.scope && pendingEntry.generation === entry.generation) {
            pendingEntry.refreshEpoch = Math.max(pendingEntry.refreshEpoch, entry.refreshEpoch);
            pendingEntry.waiters.push(waiter);
        } else {
            if (pendingEntry) {
                const abortError = resourceAccessAbortError();
                pendingEntry.waiters.forEach((existingWaiter) => existingWaiter.reject(abortError));
            }
            pendingEntry = { ...entry, waiters: [waiter] };
            pendingResourceAccess.set(entry.key, pendingEntry);
        }
        targetEntry = pendingEntry;
        if (signal) {
            onAbort = () => {
                const idx = targetEntry.waiters.indexOf(waiter);
                if (idx >= 0) targetEntry.waiters.splice(idx, 1);
                if (targetEntry.waiters.length === 0 && pendingResourceAccess.get(targetEntry.key) === targetEntry) {
                    pendingResourceAccess.delete(targetEntry.key);
                }
                waiter.reject(resourceAccessAbortError());
            };
            signal.addEventListener("abort", onAbort, { once: true });
        }
        scheduleResourceAccessBatch();
    });
}

async function completeResourceAccessBatchEntry(entry: PendingResourceAccess, item: ResourceAccessBatchItem | undefined) {
    const isSuperseded = () => entry.generation !== accessGeneration || entry.scope !== getActiveUserScope() || entry.refreshEpoch !== (accessRefreshEpochs.get(entry.key) ?? 0);
    if (isSuperseded()) throw resourceAccessAbortError();
    if (!item?.access?.url) throw new Error(item?.error?.msg || "后端未返回资源访问地址");
    const value = item.access;
    const cachedEntry = { value, expiresAt: resourceAccessCacheExpiry(value) } satisfies CachedResourceAccess;
    if (cachedEntry.expiresAt > Date.now() && !isSuperseded()) {
        setBoundedMapEntry(accessCache, entry.key, cachedEntry, MAX_ACCESS_CACHE_ENTRIES);
        if (entry.payload.purpose === "display") await persistDisplayAccess(entry.scope, entry.payload.resourceId, entry.payload.variant, cachedEntry);
    }
    if (isSuperseded()) {
        if ((accessRefreshEpochs.get(entry.key) ?? 0) === entry.refreshEpoch) {
            accessCache.delete(entry.key);
        }
        throw resourceAccessAbortError();
    }
    return value;
}

async function flushResourceAccessBatch() {
    const currentScope = getActiveUserScope();
    const currentGeneration = accessGeneration;
    const queuedEntries = Array.from(pendingResourceAccess.values());
    pendingResourceAccess.clear();
    const entries: PendingResourceAccess[] = [];
    for (const entry of queuedEntries) {
        if (entry.scope !== currentScope || entry.generation !== currentGeneration) {
            const abortError = resourceAccessAbortError();
            entry.waiters.forEach((waiter) => waiter.reject(abortError));
        } else if (entries.length < RESOURCE_ACCESS_BATCH_LIMIT) entries.push(entry);
        else pendingResourceAccess.set(entry.key, entry);
    }
    if (!entries.length) {
        if (pendingResourceAccess.size) scheduleResourceAccessBatch();
        return;
    }

    try {
        const data = await http.post<{ items: ResourceAccessBatchItem[] }>(
            "/resources/access",
            entries.map((entry) => entry.payload),
            { timeout: 15_000 },
        );
        await Promise.all(
            entries.map(async (entry, index) => {
                try {
                    const resolved = await completeResourceAccessBatchEntry(entry, data.items?.[index]);
                    entry.waiters.forEach((waiter) => waiter.resolve(resolved));
                } catch (error) {
                    entry.waiters.forEach((waiter) => waiter.reject(error));
                }
            }),
        );
    } catch (error) {
        entries.forEach((entry) => entry.waiters.forEach((waiter) => waiter.reject(error)));
    } finally {
        if (pendingResourceAccess.size) scheduleResourceAccessBatch();
    }
}

function attachInFlightCaller(entry: InFlightAccessRequest, signal?: AbortSignal): Promise<ResourceAccess> {
    if (!signal) {
        entry.unabortable = true;
        return entry.promise;
    }
    if (signal.aborted) return Promise.reject(resourceAccessAbortError());
    entry.activeWaiters += 1;
    let detached = false;
    return new Promise<ResourceAccess>((resolve, reject) => {
        const detach = () => {
            if (detached) return false;
            detached = true;
            signal.removeEventListener("abort", onAbort);
            entry.activeWaiters -= 1;
            return true;
        };
        const onAbort = () => {
            if (!detach()) return;
            if (!entry.settled && !entry.unabortable && entry.activeWaiters <= 0) {
                entry.onAbort?.();
                entry.controller.abort();
            }
            reject(resourceAccessAbortError());
        };
        signal.addEventListener("abort", onAbort, { once: true });
        entry.promise.then(
            (value) => {
                detach();
                resolve(value);
            },
            (error) => {
                detach();
                reject(error);
            },
        );
    });
}

export async function getResourceAccess(storageKey: string | undefined, purpose: ResourceAccessPurpose = "display", variant: ResourceAccessVariant = "original", downloadName = "", fetchOptions: ResourceAccessFetchOptions = {}) {
    if (fetchOptions.signal?.aborted) throw resourceAccessAbortError();
    const id = resourceIdFromStorageKey(storageKey);
    if (!id) throw new Error("当前媒体尚未上传到后端资源存储");
    const scope = getActiveUserScope();
    const generation = accessGeneration;
    const key = `${scope}:${id}:${purpose}:${variant}:${downloadName}`;
    const forceRefresh = fetchOptions.forceRefresh === true;
    if (forceRefresh) {
        const inFlightRefresh = accessRequests.get(key);
        if (inFlightRefresh) return attachInFlightCaller(inFlightRefresh, fetchOptions.signal);
        const refreshEpoch = (accessRefreshEpochs.get(key) ?? 0) + 1;
        setBoundedMapEntry(accessRefreshEpochs, key, refreshEpoch, MAX_REFRESH_EPOCHS);
        accessCache.delete(key);
        const previous = nonForcedAccessRequests.get(key);
        const entry: InFlightAccessRequest = {
            promise: undefined as unknown as Promise<ResourceAccess>,
            controller: new AbortController(),
            activeWaiters: 0,
            unabortable: false,
            settled: false,
            onAbort: () => {
                if (accessRequests.get(key) === entry) accessRequests.delete(key);
                if (previous?.refresh === entry.promise) previous.refresh = undefined;
            },
        };
        entry.promise = (async () => {
            try {
                if (purpose === "display") {
                    try {
                        await getPersistedAccessStorage(scope).removeItem(persistedDisplayAccessKey(id, variant));
                    } catch {
                        // Persisted address caching is optional; the network request below remains authoritative.
                    }
                }
                return await enqueueResourceAccess(
                    {
                        key,
                        scope,
                        generation,
                        refreshEpoch,
                        payload: { resourceId: id, purpose, variant, ...(downloadName ? { downloadName } : {}) },
                    },
                    entry.controller.signal,
                );
            } catch (error) {
                if (error instanceof ApiError) throw new Error(error.message || "获取对象存储地址失败");
                throw error;
            } finally {
                entry.settled = true;
                if (accessRequests.get(key) === entry) accessRequests.delete(key);
            }
        })();
        if (previous) previous.refresh = entry.promise;
        accessRequests.set(key, entry);
        return attachInFlightCaller(entry, fetchOptions.signal);
    }

    const cached = accessCache.get(key);
    if (cached && cached.expiresAt > Date.now()) return cached.value;
    const pendingRefresh = accessRequests.get(key);
    if (pendingRefresh) return attachInFlightCaller(pendingRefresh, fetchOptions.signal);
    const pending = nonForcedAccessRequests.get(key);
    if (pending?.promise) return attachInFlightCaller(pending, fetchOptions.signal);
    const refreshEpoch = accessRefreshEpochs.get(key) ?? 0;
    const request: InFlightAccessRequest = {
        promise: undefined as unknown as Promise<ResourceAccess>,
        controller: new AbortController(),
        activeWaiters: 0,
        unabortable: false,
        settled: false,
        onAbort: () => {
            if (nonForcedAccessRequests.get(key) === request) nonForcedAccessRequests.delete(key);
        },
    };
    request.promise = (async () => {
        try {
            // 只跨页面复用普通展示地址。下载和模型输入地址可能包含更敏感的权限/文件名，仍只保留内存缓存。
            if (purpose === "display") {
                const persisted = await readPersistedDisplayAccess(scope, id, variant);
                assertResourceRequestCurrent(generation, scope);
                if (request.refresh) return await request.refresh;
                if (persisted) {
                    setBoundedMapEntry(accessCache, key, persisted, MAX_ACCESS_CACHE_ENTRIES);
                    return persisted.value;
                }
            }
            return await enqueueResourceAccess(
                {
                    key,
                    scope,
                    generation,
                    refreshEpoch,
                    payload: { resourceId: id, purpose, variant, ...(downloadName ? { downloadName } : {}) },
                },
                request.controller.signal,
            );
        } catch (error) {
            assertResourceRequestCurrent(generation, scope);
            if (request.refresh) return await request.refresh;
            if (error instanceof ApiError) throw new Error(error.message || "获取对象存储地址失败");
            throw error;
        } finally {
            request.settled = true;
            if (nonForcedAccessRequests.get(key) === request) nonForcedAccessRequests.delete(key);
        }
    })();
    nonForcedAccessRequests.set(key, request);
    return attachInFlightCaller(request, fetchOptions.signal);
}

/** 模型上游读取资源使用更长 TTL，但仍走统一资源访问合同。 */
export async function getResourceInputURL(storageKey?: string) {
    return (await getResourceAccess(storageKey, "provider-input")).url;
}

/**
 * Resolve a platform delivery URL against the configured API origin.
 *
 * Cloud deliveries are already absolute CDN/origin URLs. Local/proxy
 * deliveries are intentionally returned by the backend as controlled API
 * paths; when the frontend talks to a separate backend origin, resolving the
 * path here prevents a Blob read from accidentally targeting the web origin.
 */
export function resolveResourceAccessURL(url: string) {
    if (!url || /^(?:[a-z][a-z\d+.-]*:|\/\/)/i.test(url)) return url;
    const base = String(apiBaseURL).trim();
    if (!/^https?:\/\//i.test(base)) return url;
    return new URL(url, `${base.replace(/\/+$/, "")}/`).toString();
}

function resourceCacheKey(id: string, scope = getActiveUserScope()) {
    return `${scope}:${id}`;
}

export function resourceFileUrl(id: string) {
    const base = String(apiBaseURL).replace(/\/+$/, "");
    return `${base}${workspaceApiPath(`/resources/${encodeURIComponent(id)}/file`)}`;
}

export function resolveResourceUrl(storageKey?: string, fallback = "") {
    const id = resourceIdFromStorageKey(storageKey);
    // 资源引用本身已经包含稳定 ID；恢复/展示阶段不需要再查一遍元数据。
    // 需要 publicUrl、mime 或尺寸时必须显式调用 getResource，避免隐式 N+1。
    return id ? resourceFileUrl(id) : fallback;
}

export function resolveResourceVariantUrl(storageKey: string | undefined, variant: ResourceAccessVariant, fallback = "") {
    const id = resourceIdFromStorageKey(storageKey);
    return id ? `${resourceFileUrl(id)}?variant=${encodeURIComponent(variant)}` : fallback;
}

// playbackVariantUrl 返回浏览器兼容播放副本 URL（H.265→H.264 转码结果）。
// 副本就绪前由后端回退原件，调用方再按需降级。
export function playbackVariantUrl(id: string) {
    return `${resourceFileUrl(id)}?variant=playback`;
}

export async function getResourceBlob(storageKey: string, purpose: ResourceAccessPurpose = "browser-process", signal?: AbortSignal) {
    const id = resourceIdFromStorageKey(storageKey);
    if (!id) return null;
    const session = captureUserSession();
    const signals: AbortSignal[] = [session.signal, AbortSignal.timeout(60_000)];
    if (signal) signals.push(signal);
    const combinedSignal = AbortSignal.any(signals);
    const access = await getResourceAccess(storageKey, purpose, "original", "", { signal: combinedSignal });
    assertCurrentUserSession(session);
    const resolvedUrl = resolveResourceAccessURL(access.url);
    const isPublicSigned = access.url.includes("/public/resources/");
    // CDN/origin/public-signed URLs carry their own authorization and must not
    // receive the application session cookie. Only session-bound private URLs
    // require include + no-store; public signed URLs return ACAO:* with no Vary:Origin
    // so both browsers and edge caches can reuse them safely.
    const credentials = !isPublicSigned && (access.delivery === "platform-local" || access.delivery === "platform-proxy") ? "include" : "omit";
    // 播放和整段处理可能共用签名地址，Edge 复用 206 分段缓存时会报 ERR_CACHE_READ_FAILURE。
    const fullVideo = purpose === "browser-process" && /\.(mp4|m4v|mov|webm|ogv|mpeg|mpg|mkv|avi)$/i.test(resolvedUrl.split(/[?#]/, 1)[0]);
    const cacheMode: RequestCache = credentials === "include" || fullVideo ? "no-store" : "default";
    const response = await fetch(resolvedUrl, { credentials, mode: "cors", cache: cacheMode, signal: combinedSignal });
    if (!response.ok) throw new Error(`资源读取失败（${response.status}）`);
    const blob = await response.blob();
    assertCurrentUserSession(session);
    return blob;
}

function extensionFromMime(mimeType: string, kind: string) {
    if (mimeType.includes("png")) return "png";
    if (mimeType.includes("jpeg")) return "jpg";
    if (mimeType.includes("webp")) return "webp";
    if (mimeType.includes("gif")) return "gif";
    if (mimeType.includes("mp4")) return "mp4";
    if (mimeType.includes("webm")) return "webm";
    if (mimeType.includes("mpeg")) return "mp3";
    if (mimeType.includes("wav")) return "wav";
    return kind === "image" ? "png" : "bin";
}
