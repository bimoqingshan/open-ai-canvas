import { registerSessionCacheCleaner } from "@/lib/session-cache-registry";
import { useEffect, useMemo, useRef, useState } from "react";

import type { CanvasResourceReference } from "@/lib/canvas/canvas-resource-references";
import { getResourceAccess, resolveResourceAccessURL, resourceIdFromStorageKey } from "@/services/api/resources";
import { resolveImageUrl } from "@/services/image-storage";
import { translate } from "@/i18n";

type ResolvedPreview = {
    identity: string;
    url: string;
};

type CachedPreview = {
    promise: Promise<string>;
    expiresAt: number;
    url?: string;
};

// 签名地址的有效期由 getResourceAccess 的缓存判断；这里只合并短时间内同一素材的重复解析。
// 不能永久持有：地址过期后重新打开提示词面板仍会拿到旧地址，@ 缩略图就显示空白。
import { getActiveUserScope } from "@/lib/user-scope";

const STORAGE_PREVIEW_CACHE_MS = 60_000;
const MAX_PREVIEW_CACHE_ENTRIES = 128;
// 同一素材加载失败后强制换新地址的最短间隔，避免坏文件反复请求后端。
const PREVIEW_REFRESH_COOLDOWN_MS = 30_000;

const previewPromiseCache = new Map<string, CachedPreview>();
const forcedRefreshAt = new Map<string, number>();
const pendingForceRefresh = new Set<string>();
const previewFailureListeners = new Set<() => void>();

export function clearCanvasResourcePreviewCache() {
    previewPromiseCache.clear();
    forcedRefreshAt.clear();
    pendingForceRefresh.clear();
}

function scopedPreviewKey(identity: string) {
    return `${getActiveUserScope()}:${identity}`;
}

function setBoundedPreviewCache(key: string, entry: CachedPreview, drawingPrefix?: string) {
    if (drawingPrefix) {
        for (const existingKey of previewPromiseCache.keys()) {
            if (existingKey.startsWith(drawingPrefix) && existingKey !== key) {
                previewPromiseCache.delete(existingKey);
            }
        }
    }
    if (previewPromiseCache.has(key)) previewPromiseCache.delete(key);
    previewPromiseCache.set(key, entry);
    while (previewPromiseCache.size > MAX_PREVIEW_CACHE_ENTRIES) {
        const oldestKey = previewPromiseCache.keys().next().value;
        if (oldestKey === undefined) break;
        previewPromiseCache.delete(oldestKey);
    }
}

/** 缩略图加载失败时调用：作废对应地址，并让正在使用它的提示词编辑器换新签名地址。 */
export function reportResourcePreviewFailure(url: string) {
    if (!url) return;
    const now = Date.now();
    let refreshed = false;
    previewPromiseCache.forEach((entry, cacheKey) => {
        if (entry.url !== url) return;
        previewPromiseCache.delete(cacheKey);
        if (now - (forcedRefreshAt.get(cacheKey) ?? 0) < PREVIEW_REFRESH_COOLDOWN_MS) return;
        forcedRefreshAt.set(cacheKey, now);
        pendingForceRefresh.add(cacheKey);
        refreshed = true;
    });
    if (refreshed) previewFailureListeners.forEach((listener) => listener());
}

export function referenceImageStorageKey(reference: CanvasResourceReference) {
    if (reference.drawingId) return undefined;
    if (reference.kind === "video") return reference.previewStorageKey;
    if (reference.kind === "image" || reference.kind === "character") return reference.storageKey;
}

function isRawResourceFileUrl(url?: string): boolean {
    return Boolean(url && /^\/api\/resources\/[^/]+\/file(?:[?#]|$)/.test(url));
}

export function useResolvedCanvasResourceReferences(references: CanvasResourceReference[], options?: { projectId?: string; resolvePreviews?: boolean; resolveReference?: (reference: CanvasResourceReference) => boolean }) {
    const projectId = options?.projectId;
    const resolvePreviews = options?.resolvePreviews ?? true;
    const resolveReference = options?.resolveReference;
    const [refreshEpoch, setRefreshEpoch] = useState(0);
    useEffect(() => {
        if (!resolvePreviews) return;
        const listener = () => setRefreshEpoch((value) => value + 1);
        previewFailureListeners.add(listener);
        return () => {
            previewFailureListeners.delete(listener);
        };
    }, [resolvePreviews]);
    const rawRequests = useMemo(
        () =>
            !resolvePreviews
                ? []
                : references.flatMap((reference) => {
                      if (resolveReference && !resolveReference(reference)) return [];
                      const identity = previewIdentity(reference, projectId);
                      return identity ? [{ reference, identity }] : [];
                  }),
        [projectId, references, resolvePreviews, resolveReference],
    );
    const requestKey = useMemo(() => rawRequests.map(({ reference, identity }) => `${reference.id}\0${identity}`).join("\n"), [rawRequests]);
    const stableRequestsRef = useRef<{ key: string; value: typeof rawRequests }>({ key: "", value: [] });
    const requests = useMemo(() => {
        if (stableRequestsRef.current.key === requestKey) return stableRequestsRef.current.value;
        stableRequestsRef.current = { key: requestKey, value: rawRequests };
        return rawRequests;
    }, [rawRequests, requestKey]);
    const [resolvedById, setResolvedById] = useState<Record<string, ResolvedPreview>>({});

    useEffect(() => {
        if (!resolvePreviews || !requests.length) return;
        let cancelled = false;
        const needsDrawingStorage = Boolean(projectId) && requests.some(({ reference }) => Boolean(reference.drawingId));
        void (async () => {
            const loadDrawingPreview = needsDrawingStorage ? await import("@/lib/canvas/canvas-drawing-storage").then((module) => module.loadCanvasDrawingPreview).catch(() => undefined) : undefined;
            if (cancelled) return;
            const resolved = await Promise.all(
                requests.map(async ({ reference, identity }) => ({
                    id: reference.id,
                    identity,
                    url: await resolveReferencePreview(reference, identity, projectId, loadDrawingPreview),
                })),
            );
            if (cancelled) return;
            setResolvedById((current) => {
                let changed = false;
                const next = { ...current };
                resolved.forEach(({ id, identity, url }) => {
                    if (!url || (current[id]?.identity === identity && current[id]?.url === url)) return;
                    next[id] = { identity, url };
                    changed = true;
                });
                return changed ? next : current;
            });
        })();
        return () => {
            cancelled = true;
        };
    }, [projectId, requests, refreshEpoch, resolvePreviews]);

    return useMemo(
        () =>
            !resolvePreviews
                ? references
                : references.map((reference) => {
                      const identity = previewIdentity(reference, projectId);
                      const resolved = identity ? resolvedById[reference.id] : undefined;
                      if (resolved?.identity === identity) {
                          return resolved.url !== reference.previewUrl ? { ...reference, previewUrl: resolved.url } : reference;
                      }
                      const storageKey = referenceImageStorageKey(reference);
                      if (resourceIdFromStorageKey(storageKey) && isRawResourceFileUrl(reference.previewUrl)) {
                          return { ...reference, previewUrl: "" };
                      }
                      return reference;
                  }),
        [projectId, references, resolvePreviews, resolvedById],
    );
}

function previewIdentity(reference: CanvasResourceReference, projectId?: string) {
    // 只有当 drawingId 和 projectId 同时存在时才返回绘图身份,避免不完整的缓存键导致运行时错误
    if (reference.drawingId) {
        if (!projectId) return "";
        return `drawing:${projectId}:${reference.drawingId}:${reference.drawingRevision || 0}`;
    }
    const storageKey = referenceImageStorageKey(reference);
    if (!storageKey) return "";
    return `${reference.kind}:${storageKey}`;
}

function resolveReferencePreview(reference: CanvasResourceReference, identity: string, projectId?: string, loadDrawingPreview?: (projectId: string, drawingId: string) => Promise<Blob | null>) {
    const cacheKey = scopedPreviewKey(identity);
    const cached = previewPromiseCache.get(cacheKey);
    if (cached && cached.expiresAt > Date.now()) {
        previewPromiseCache.delete(cacheKey);
        previewPromiseCache.set(cacheKey, cached);
        return cached.promise;
    }
    const fallback = reference.previewUrl || "";
    let resolving: Promise<string>;
    let expiresAt: number;
    let drawingPrefix: string | undefined;
    if (reference.drawingId && projectId) {
        // 绘图预览按修订号区分且是本地 data URL，仅保留最新修订避免内存无限增长。
        drawingPrefix = scopedPreviewKey(`drawing:${projectId}:${reference.drawingId}:`);
        resolving = loadDrawingPreview ? loadDrawingPreview(projectId, reference.drawingId).then((preview) => (preview ? blobToDataUrl(preview) : "")) : Promise.resolve("");
        expiresAt = Number.POSITIVE_INFINITY;
    } else {
        const storageKey = referenceImageStorageKey(reference);
        const forceRefresh = pendingForceRefresh.delete(cacheKey);
        if (resourceIdFromStorageKey(storageKey)) {
            const refreshOptions = forceRefresh ? { forceRefresh: true } : undefined;
            resolving = getResourceAccess(storageKey, "display", "thumbnail", "", refreshOptions)
                .catch(() => getResourceAccess(storageKey, "display", "original", "", refreshOptions))
                .then((access) => resolveResourceAccessURL(access.url));
        } else {
            resolving = resolveImageUrl(storageKey, "", { cacheMiss: true });
        }
        expiresAt = Date.now() + STORAGE_PREVIEW_CACHE_MS;
    }
    const entry: CachedPreview = { promise: Promise.resolve(""), expiresAt };
    // 解析失败只退回引用自带的地址，不进缓存：它可能已过期或已被释放，下次仍要重新解析。
    entry.promise = resolving
        .catch(() => "")
        .then((url) => {
            if (!url) {
                if (previewPromiseCache.get(cacheKey) === entry) previewPromiseCache.delete(cacheKey);
                return fallback;
            }
            entry.url = url;
            return url;
        });
    setBoundedPreviewCache(cacheKey, entry, drawingPrefix);
    return entry.promise;
}

function blobToDataUrl(blob: Blob) {
    return new Promise<string>((resolve, reject) => {
        const reader = new FileReader();
        reader.onerror = () => reject(reader.error || new Error(translate("canvasC.resourceRefs.drawingPreviewReadFailed")));
        reader.onload = () => resolve(typeof reader.result === "string" ? reader.result : "");
        reader.readAsDataURL(blob);
    });
}

registerSessionCacheCleaner(clearCanvasResourcePreviewCache);
