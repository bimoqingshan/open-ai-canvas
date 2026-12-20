import { registerSessionCacheCleaner } from "@/lib/session-cache-registry";
import { id3TagLength, parseAudioSampleRate } from "@/lib/audio-sample-rate";
import { captureUserSession, getActiveUserScope, type UserSessionSnapshot } from "@/lib/user-scope";
import { getResourceAccess, resolveResourceAccessURL, resourceIdFromStorageKey } from "@/services/api/resources";

// 素材卡片展示采样率时按需读取音频文件头：普通 GET 流式读取前若干 KB 后取消，
// 不发 Range 头（对象存储 CORS 不一定放行），也不下载整段音频。结果按用户 scope 缓存在内存里。

const HEAD_BYTES = 128 * 1024;
// MP3 的 ID3 标签可能内嵌封面图；标签过大时放弃，不为一个采样率下载几 MB。
const MAX_HEAD_BYTES = 4 * 1024 * 1024;
const MAX_CONCURRENT_PROBES = 2;
const MAX_CACHED_AUDIO_PROBES = 256;
const NEGATIVE_CACHE_TTL_MS = 5 * 60 * 1000;

const results = new Map<string, Promise<number | undefined>>();
const negativeResults = new Map<string, number>();
const inFlightControllers = new Map<string, { controller: AbortController; callers: number }>();
let running = 0;
const waiting: Array<() => void> = [];

async function withProbeSlot<T>(task: () => Promise<T>, signal?: AbortSignal): Promise<T | undefined> {
    if (signal?.aborted) return undefined;
    if (running >= MAX_CONCURRENT_PROBES) {
        const acquired = await new Promise<boolean>((resolve) => {
            const onAbort = () => {
                const index = waiting.indexOf(grant);
                if (index >= 0) waiting.splice(index, 1);
                resolve(false);
            };
            const grant = () => {
                signal?.removeEventListener("abort", onAbort);
                resolve(true);
            };
            signal?.addEventListener("abort", onAbort, { once: true });
            waiting.push(grant);
        });
        if (!acquired || signal?.aborted) return undefined;
    }
    running += 1;
    try {
        return await task();
    } finally {
        running -= 1;
        waiting.shift()?.();
    }
}

async function readHead(url: string, credentials: RequestCredentials, maxBytes: number, sessionSignal?: AbortSignal, probeSignal?: AbortSignal) {
    const controller = new AbortController();
    const timer = globalThis.setTimeout(() => controller.abort(), 20_000);
    const abort = () => controller.abort();
    sessionSignal?.addEventListener("abort", abort, { once: true });
    probeSignal?.addEventListener("abort", abort, { once: true });
    try {
        if (sessionSignal?.aborted || probeSignal?.aborted) return new Uint8Array();
        const response = await fetch(url, { credentials, mode: "cors", signal: controller.signal });
        if (!response.ok || !response.body) return new Uint8Array();
        const reader = response.body.getReader();
        const chunks: Uint8Array[] = [];
        let length = 0;
        try {
            while (length < maxBytes) {
                const { done, value } = await reader.read();
                if (done || !value) break;
                chunks.push(value);
                length += value.length;
            }
        } finally {
            void reader.cancel().catch(() => undefined);
        }
        const head = new Uint8Array(Math.min(length, maxBytes));
        let offset = 0;
        for (const chunk of chunks) {
            const slice = chunk.subarray(0, head.length - offset);
            head.set(slice, offset);
            offset += slice.length;
            if (offset >= head.length) break;
        }
        return head;
    } finally {
        sessionSignal?.removeEventListener("abort", abort);
        probeSignal?.removeEventListener("abort", abort);
        globalThis.clearTimeout(timer);
        controller.abort();
    }
}

async function probe(storageKey: string | undefined, url: string, session: UserSessionSnapshot, probeSignal: AbortSignal) {
    if (session.signal.aborted || probeSignal.aborted) return undefined;
    let source = url;
    let credentials: RequestCredentials = "same-origin";
    if (resourceIdFromStorageKey(storageKey)) {
        const access = await getResourceAccess(storageKey, "browser-process");
        if (session.signal.aborted || probeSignal.aborted) return undefined;
        source = resolveResourceAccessURL(access.url);
        // 与 getResourceBlob 一致：平台本地/代理地址带会话 Cookie，公开/CDN/对象存储签名地址不带。
        credentials = (access.delivery === "platform-local" || access.delivery === "platform-proxy") && !access.url.includes("/public/resources/") ? "include" : "omit";
    }
    if (!source || session.signal.aborted || probeSignal.aborted) return undefined;
    let head = await readHead(source, credentials, HEAD_BYTES, session.signal, probeSignal);
    const tagLength = id3TagLength(head);
    if (tagLength + 16 * 1024 > head.length && tagLength + 16 * 1024 <= MAX_HEAD_BYTES && head.length >= HEAD_BYTES && !session.signal.aborted && !probeSignal.aborted) {
        head = await readHead(source, credentials, tagLength + 16 * 1024, session.signal, probeSignal);
    }
    return parseAudioSampleRate(head);
}

function attachSharedCaller(key: string, callerSignal?: AbortSignal): { promiseWrapper: <T>(p: Promise<T | undefined>) => Promise<T | undefined> } {
    const entry = inFlightControllers.get(key);
    if (!entry) {
        return { promiseWrapper: (p) => (callerSignal?.aborted ? Promise.resolve(undefined) : p) };
    }
    entry.callers += 1;
    let settled = false;
    let detached = false;
    const detach = () => {
        if (detached) return;
        detached = true;
        entry.callers -= 1;
        if (!settled && entry.callers <= 0 && inFlightControllers.get(key) === entry) {
            entry.controller.abort();
        }
    };
    const onAbort = () => detach();
    if (callerSignal?.aborted) {
        detach();
        return { promiseWrapper: () => Promise.resolve(undefined) };
    }
    callerSignal?.addEventListener("abort", onAbort, { once: true });
    return {
        promiseWrapper: (p) =>
            p.finally(() => {
                settled = true;
                callerSignal?.removeEventListener("abort", onAbort);
                detach();
            }),
    };
}

/** 读取音频素材的源采样率（Hz）；格式不支持、文件头不在开头或读取失败时返回 undefined。 */
export function probeAudioSampleRate(storageKey: string | undefined, url: string, signal?: AbortSignal) {
    if (signal?.aborted) return Promise.resolve(undefined);
    let session: UserSessionSnapshot;
    try {
        session = captureUserSession();
    } catch {
        return Promise.resolve(undefined);
    }
    const key = `${session.scope}:${storageKey || url}`;
    const negativeExpiresAt = negativeResults.get(key);
    if (negativeExpiresAt !== undefined) {
        if (Date.now() < negativeExpiresAt) {
            return Promise.resolve(undefined);
        }
        negativeResults.delete(key);
    }
    const cached = results.get(key);
    if (cached) {
        results.delete(key);
        results.set(key, cached);
        return attachSharedCaller(key, signal).promiseWrapper(cached);
    }
    const entry = { controller: new AbortController(), callers: 0 };
    inFlightControllers.set(key, entry);
    const pending = withProbeSlot(() => probe(storageKey, url, session, entry.controller.signal), entry.controller.signal)
        .then((rate) => {
            if (rate === undefined) {
                if (results.get(key) === pending) results.delete(key);
                if (!entry.controller.signal.aborted && !session.signal.aborted) {
                    negativeResults.set(key, Date.now() + NEGATIVE_CACHE_TTL_MS);
                    while (negativeResults.size > MAX_CACHED_AUDIO_PROBES) {
                        const oldest = negativeResults.keys().next().value;
                        if (oldest === undefined) break;
                        negativeResults.delete(oldest);
                    }
                }
            }
            return rate;
        })
        .catch(() => {
            if (results.get(key) === pending) results.delete(key);
            if (!entry.controller.signal.aborted && !session.signal.aborted) {
                negativeResults.set(key, Date.now() + NEGATIVE_CACHE_TTL_MS);
            }
            return undefined;
        })
        .finally(() => {
            if (inFlightControllers.get(key) === entry) {
                inFlightControllers.delete(key);
            }
        });
    results.set(key, pending);
    while (results.size > MAX_CACHED_AUDIO_PROBES) {
        const oldest = results.keys().next().value;
        if (oldest === undefined) break;
        results.delete(oldest);
    }
    return attachSharedCaller(key, signal).promiseWrapper(pending);
}

export function clearAudioSampleRateProbeCache() {
    for (const entry of inFlightControllers.values()) {
        entry.controller.abort();
    }
    inFlightControllers.clear();
    results.clear();
    negativeResults.clear();
}

registerSessionCacheCleaner(clearAudioSampleRateProbeCache);
