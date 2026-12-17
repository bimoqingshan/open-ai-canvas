import { getActiveUserScope } from "@/lib/user-scope";

const MAX_RETAINED_PREVIOUS_VERSIONS = 2;
const MAX_LOCAL_MEDIA_OBJECT_URL_ENTRIES = 256;
const STALE_VERSION_REVOKE_GRACE_MS = 10_000;
type LocalUrlEntry = { current: string; versions: Set<string> };
type MediaSession = { scope: string; generation: number };
const entries = new Map<string, LocalUrlEntry>();
const pendingRevocations = new Map<string, ReturnType<typeof setTimeout>>();
let generation = 0;

function revokeNow(url: string) {
    const timer = pendingRevocations.get(url);
    if (timer !== undefined) {
        clearTimeout(timer);
        pendingRevocations.delete(url);
    }
    URL.revokeObjectURL(url);
}

function scheduleStaleRevocation(url: string, graceMs = STALE_VERSION_REVOKE_GRACE_MS) {
    if (pendingRevocations.has(url)) return;
    const timer = setTimeout(() => {
        pendingRevocations.delete(url);
        URL.revokeObjectURL(url);
    }, graceMs);
    pendingRevocations.set(url, timer);
}

export function localMediaSession(): MediaSession {
    return { scope: getActiveUserScope(), generation };
}

export function assertLocalMediaSession(session: MediaSession) {
    if (session.generation !== generation || session.scope !== getActiveUserScope()) throw new DOMException("媒体所属账号已切换", "AbortError");
}

export function peekLocalMediaObjectUrl(kind: "image" | "media", key: string) {
    const id = `${getActiveUserScope()}:${kind}:${key}`;
    const entry = entries.get(id);
    if (!entry) return "";
    // 命中时刷新 LRU 位置，优先保留最近活跃的本地对象地址。
    entries.delete(id);
    entries.set(id, entry);
    return entry.current || "";
}

export function storeLocalMediaObjectUrl(kind: "image" | "media", key: string, blob: Blob, session: MediaSession, options: { replace?: boolean; url?: string; revokeGraceMs?: number } = {}) {
    assertLocalMediaSession(session);
    const id = `${session.scope}:${kind}:${key}`;
    const previous = entries.get(id);
    if (previous && !options.replace) return previous.current;
    const url = options.url || URL.createObjectURL(blob);
    // 保留最近 2 个历史版本供正在渲染的快照/撤销栈平稳过渡，更早版本在宽限期后异步释放，防止 Blob URL 无限累积。
    const versions = previous?.versions || new Set<string>();
    if (versions.has(url)) versions.delete(url);
    const pendingTimer = pendingRevocations.get(url);
    if (pendingTimer !== undefined) {
        clearTimeout(pendingTimer);
        pendingRevocations.delete(url);
    }
    versions.add(url);
    const maxVersions = MAX_RETAINED_PREVIOUS_VERSIONS + 1;
    if (versions.size > maxVersions) {
        const graceMs = options.revokeGraceMs ?? STALE_VERSION_REVOKE_GRACE_MS;
        for (const candidate of versions) {
            if (versions.size <= maxVersions) break;
            if (candidate === url) continue;
            versions.delete(candidate);
            scheduleStaleRevocation(candidate, graceMs);
        }
    }
    entries.delete(id);
    entries.set(id, { current: url, versions });
    while (entries.size > MAX_LOCAL_MEDIA_OBJECT_URL_ENTRIES) {
        const oldestKey = entries.keys().next().value;
        if (!oldestKey || oldestKey === id) break;
        const evicted = entries.get(oldestKey);
        entries.delete(oldestKey);
        evicted?.versions.forEach((staleUrl) => scheduleStaleRevocation(staleUrl, options.revokeGraceMs ?? STALE_VERSION_REVOKE_GRACE_MS));
    }
    return url;
}

export function releaseLocalMediaObjectUrls(kind: "image" | "media", key: string) {
    const suffix = `:${kind}:${key}`;
    for (const [id, entry] of entries) {
        if (!id.endsWith(suffix)) continue;
        entry.versions.forEach((url) => revokeNow(url));
        entries.delete(id);
    }
}

/** 只回收会话地址，不删除 IndexedDB 中尚未上传的原件。 */
export function clearLocalMediaObjectUrls() {
    generation += 1;
    entries.forEach((entry) => entry.versions.forEach((url) => revokeNow(url)));
    entries.clear();
    for (const [url, timer] of pendingRevocations) {
        clearTimeout(timer);
        URL.revokeObjectURL(url);
    }
    pendingRevocations.clear();
}

if (typeof window !== "undefined") {
    window.addEventListener("pagehide", (event) => {
        if (!event.persisted) clearLocalMediaObjectUrls();
    });
}
