import { registerSessionCacheCleaner } from "@/lib/session-cache-registry";
import localforage from "localforage";
import { createClientUUID } from "@/lib/client-id";
import { getResourceAccess, resolveResourceAccessURL } from "@/services/api/resources";
import { getCachedResourceBlob } from "@/services/resource-blob-cache";
import { probeMediaDurationMs } from "@/lib/media-metadata";
import { captureVideoFrames } from "@/lib/canvas/canvas-video-frame";
import { computeWaveformPeaks, decodeAudioBufferWithSharedContext } from "@/lib/canvas/canvas-audio-waveform";
import type { CutAsset, EpisodeCut } from "@/lib/drama/episode-cut";

const drafts = localforage.createInstance({ name: "yingce", storeName: "episode_cuts" });
// 用户导入的本地源文件独立于衍生缓存存储，避免波形/缩略图 LRU 把源文件静默驱逐。
let sourceFiles = localforage.createInstance({ name: "yingce", storeName: "episode_cut_source_files" });
let media = localforage.createInstance({ name: "yingce", storeName: "episode_cut_files" });

// 供测试隔离内存存储，避免与其他测试共用全局 localforage 实例。
export function __setCutMediaStoresForTest(next: { sourceFiles: Pick<typeof sourceFiles, "getItem" | "setItem" | "removeItem" | "keys">; media: Pick<typeof media, "getItem" | "setItem" | "removeItem"> }) {
    sourceFiles = next.sourceFiles as typeof sourceFiles;
    media = next.media as typeof media;
}

const CUT_MEDIA_LRU_INDEX_KEY = "__yingce_cut_media_lru__";
const MAX_CUT_MEDIA_ENTRIES = 20;
const MAX_CUT_MEDIA_BYTES = 200 * 1024 * 1024;
const MAX_CUT_WAVEFORM_DECODE_BYTES = 64 * 1024 * 1024;

type CutMediaLruEntry = { key: string; bytes: number; accessedAt: number };

let lruUpdateChain: Promise<void> = Promise.resolve();

function estimateCutMediaBytes(value: unknown): number {
    if (value instanceof Blob) return value.size;
    if (Array.isArray(value)) {
        let total = 0;
        for (const item of value) {
            if (item && typeof item === "object" && "blob" in item && (item as { blob?: unknown }).blob instanceof Blob) {
                total += (item as { blob: Blob }).blob.size;
            } else {
                total += 16;
            }
        }
        return total;
    }
    return 1024;
}

function recordCutMediaUsage(cacheKey: string, bytes: number): Promise<void> {
    const task = lruUpdateChain
        .then(async () => {
            const existing = (await media.getItem<CutMediaLruEntry[]>(CUT_MEDIA_LRU_INDEX_KEY)) || [];
            const now = Date.now();
            const filtered = existing.filter((entry) => entry.key !== cacheKey);
            filtered.push({ key: cacheKey, bytes: Math.max(0, bytes), accessedAt: now });
            let totalBytes = filtered.reduce((sum, entry) => sum + entry.bytes, 0);
            const evicted: string[] = [];
            while (filtered.length > MAX_CUT_MEDIA_ENTRIES || totalBytes > MAX_CUT_MEDIA_BYTES) {
                const candidateIndex = filtered.findIndex((entry) => entry.key !== cacheKey);
                if (candidateIndex < 0) break;
                const [oldest] = filtered.splice(candidateIndex, 1);
                totalBytes -= oldest.bytes;
                evicted.push(oldest.key);
            }
            await media.setItem(CUT_MEDIA_LRU_INDEX_KEY, filtered);
            for (const key of evicted) {
                await media.removeItem(key).catch(() => undefined);
            }
        })
        .catch(() => undefined);
    lruUpdateChain = task;
    return task;
}

async function putCutMediaItem(cacheKey: string, value: unknown) {
    const bytes = estimateCutMediaBytes(value);
    if (bytes > MAX_CUT_MEDIA_BYTES) return;
    await media.setItem(cacheKey, value);
    await recordCutMediaUsage(cacheKey, bytes);
}

async function readCutSourceFile(key: string): Promise<Blob | null> {
    const stored = await sourceFiles.getItem<Blob>(key);
    if (stored) return stored;
    // 兼容此前写入 episode_cut_files 的旧本地源文件，读取时回退查找。
    return media.getItem<Blob>(key);
}

const pendingWrites = new Map<string, Promise<EpisodeCut>>();
export async function readCutDraft(key: string) {
    await pendingWrites.get(key)?.catch(() => undefined);
    return drafts.getItem<EpisodeCut>(key);
}
export async function writeCutDraft(key: string, cut: EpisodeCut) {
    const write = (pendingWrites.get(key) ?? Promise.resolve()).then(
        () => drafts.setItem(key, cut),
        () => drafts.setItem(key, cut),
    );
    pendingWrites.set(key, write);
    try {
        await write;
    } finally {
        if (pendingWrites.get(key) === write) pendingWrites.delete(key);
    }
}

export async function cloneCutDraft(sourceKey: string, targetKey: string) {
    const cut = await readCutDraft(sourceKey);
    if (!cut) return;
    const tracks = [...cut.clips, cut.music, cut.overlay, ...(cut.audioLayers ?? [])];
    const files = new Map<string, CutAsset>();
    for (const track of tracks) {
        if (track?.asset.origin === "file") files.set(track.asset.id, track.asset);
    }
    for (const asset of files.values()) {
        await sourceFiles.setItem(`${targetKey}:${asset.id}`, await cutAssetBlob(asset, sourceKey));
    }
    await writeCutDraft(targetKey, cut);
}

export async function removeCutDraft(key: string) {
    await pendingWrites.get(key)?.catch(() => undefined);
    await drafts.removeItem(key);
    const prefix = `${key}:`;
    try {
        const keys = await sourceFiles.keys();
        await Promise.all(keys.filter((item) => item.startsWith(prefix)).map((item) => sourceFiles.removeItem(item).catch(() => undefined)));
    } catch {
        // 忽略清理异常，避免阻塞草稿删除。
    }
}

export async function importCutFile(file: File, key: string, signal?: AbortSignal, resourceId?: string): Promise<CutAsset> {
    const still = file.type.startsWith("image/");
    const durationMs = still ? 60_000 : await probeMediaDurationMs(file, signal);
    signal?.throwIfAborted();
    if (!durationMs) throw new Error(`无法读取「${file.name}」的时长`);
    // 同一画布重开后再次引用不可变资源，复用本机副本的位置，避免每次再存一份大文件。
    const id = resourceId ? `resource-${encodeURIComponent(resourceId)}` : createClientUUID();
    await sourceFiles.setItem(`${key}:${id}`, file);
    // 静帧默认占 3 秒，留出可拖长的范围，不在导入时预先编码整段视频。
    if (still) return { id, origin: "file", name: file.name, durationMs, contentDurationMs: 3000, still: true };
    return { id, origin: "file", name: file.name, durationMs };
}

export async function cutAssetBlob(asset: Pick<CutAsset, "origin" | "id" | "name">, key: string) {
    const blob = asset.origin === "file" ? await readCutSourceFile(`${key}:${asset.id}`) : await getCachedResourceBlob(`resource:${asset.id}`);
    if (!blob) throw new Error(`无法读取素材「${asset.name}」`);
    return blob;
}

const thumbnailJobs = new Map<string, Promise<{ timeMs: number; blob: Blob }[]>>();
const waveformJobs = new Map<string, Promise<number[]>>();
export function cutWaveform(asset: CutAsset, key: string) {
    const cacheKey = `${key}:${asset.origin}:${asset.id}:waveform`;
    const pending = waveformJobs.get(cacheKey);
    if (pending) return pending;
    const job = (async () => {
        const cached = await media.getItem<number[]>(cacheKey);
        if (cached) {
            void recordCutMediaUsage(cacheKey, estimateCutMediaBytes(cached));
            return cached;
        }
        const blob = await cutAssetBlob(asset, key);
        if (blob.size > MAX_CUT_WAVEFORM_DECODE_BYTES) return [];
        const audio = await decodeAudioBufferWithSharedContext(await blob.arrayBuffer());
        const peaks = computeWaveformPeaks(audio, 256);
        await putCutMediaItem(cacheKey, peaks);
        return peaks;
    })().finally(() => waveformJobs.delete(cacheKey));
    waveformJobs.set(cacheKey, job);
    return job;
}
export function cutLocalThumbnails(asset: CutAsset, key: string) {
    const cacheKey = `${key}:${asset.id}:thumbnails`;
    const pending = thumbnailJobs.get(cacheKey);
    if (pending) return pending;
    const job = (async () => {
        const cached = await media.getItem<{ timeMs: number; blob: Blob }[]>(cacheKey);
        if (cached) {
            void recordCutMediaUsage(cacheKey, estimateCutMediaBytes(cached));
            return cached;
        }
        const source = await cutAssetBlob(asset, key);
        if (asset.still) return [{ timeMs: 0, blob: source }];
        const { frames } = await captureVideoFrames(
            source,
            [0, 0.25, 0.5, 0.75].map((part) => part * asset.durationMs),
            144,
            { mimeType: "image/jpeg", quality: 0.78 },
        );
        const result = frames.map(({ timeMs, blob }) => ({ timeMs, blob }));
        await putCutMediaItem(cacheKey, result);
        return result;
    })().finally(() => thumbnailJobs.delete(cacheKey));
    thumbnailJobs.set(cacheKey, job);
    return job;
}

export async function cutAssetUrl(asset: Pick<CutAsset, "origin" | "id" | "name">, key: string) {
    if (asset.origin === "episode") {
        const access = await getResourceAccess(`resource:${asset.id}`, "display", "original");
        return { url: resolveResourceAccessURL(access.url), release: () => {} };
    }
    const blob = await readCutSourceFile(`${key}:${asset.id}`);
    if (!blob) throw new Error(`本机缺少素材「${asset.name}」`);
    const url = URL.createObjectURL(blob);
    return { url, release: () => URL.revokeObjectURL(url) };
}

export function downloadCutFile(blob: Blob, name: string) {
    const url = URL.createObjectURL(blob);
    const link = document.createElement("a");
    link.href = url;
    link.download = name;
    link.click();
    window.setTimeout(() => URL.revokeObjectURL(url), 5_000);
}

registerSessionCacheCleaner(() => {
    thumbnailJobs.clear();
    waveformJobs.clear();
});
