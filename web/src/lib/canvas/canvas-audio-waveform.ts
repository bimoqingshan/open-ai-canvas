import { registerSessionCacheCleaner } from "@/lib/session-cache-registry";
import { getResourceBlob, isResourceUrl, resourceIdFromStorageKey } from "@/services/api/resources";
import { getCachedResourceBlob } from "@/services/resource-blob-cache";
import { resolveAudioSource, type CanvasAudioSource } from "@/services/canvas-audio-playback";

const waveformMemoryCache = new Map<string, number[]>();
const waveformInFlight = new Map<string, Promise<number[]>>();
const MAX_WAVEFORM_CACHE_ENTRIES = 128;
const MAX_CONCURRENT_AUDIO_DECODES = 2;
let activeAudioDecodes = 0;
const audioDecodeQueue: Array<() => void> = [];

function runWithAudioDecodeSlot<T>(task: () => Promise<T>): Promise<T> {
    return new Promise<T>((resolve, reject) => {
        const execute = () => {
            activeAudioDecodes += 1;
            task()
                .then(resolve, reject)
                .finally(() => {
                    activeAudioDecodes = Math.max(0, activeAudioDecodes - 1);
                    const next = audioDecodeQueue.shift();
                    if (next) next();
                    else if (activeAudioDecodes === 0) scheduleAudioContextIdleSuspend();
                });
        };
        if (activeAudioDecodes < MAX_CONCURRENT_AUDIO_DECODES) execute();
        else audioDecodeQueue.push(execute);
    });
}

function setWaveformMemoryCache(key: string, peaks: number[]) {
    if (waveformMemoryCache.has(key)) waveformMemoryCache.delete(key);
    waveformMemoryCache.set(key, peaks);
    while (waveformMemoryCache.size > MAX_WAVEFORM_CACHE_ENTRIES) {
        const oldest = waveformMemoryCache.keys().next().value;
        if (oldest === undefined) break;
        waveformMemoryCache.delete(oldest);
    }
}

export const AUDIO_WAVEFORM_BARS = 64;

/**
 * 从已解码的 AudioBuffer 中提取指定柱数的归一化波形峰值（静音为 0，有声范围 0.12 ~ 1.0）。
 * 结合峰值（捕捉瞬态辅音/鼓点）与 RMS（反映感知响度），采用非线性动态范围缩放，
 * 静音段沉降贴平中心虚线，有声段对称伸展，呈现精细真实的声波形态。
 */
export function computeWaveformPeaks(buffer: AudioBuffer, barCount = AUDIO_WAVEFORM_BARS): number[] {
    const channelCount = buffer.numberOfChannels;
    const length = buffer.length;
    if (length === 0 || barCount <= 0) return Array(barCount).fill(0);

    const c0 = buffer.getChannelData(0);
    const c1 = channelCount > 1 ? buffer.getChannelData(1) : null;
    const blockSize = Math.max(1, Math.floor(length / barCount));
    const rawPeaks: number[] = [];

    for (let i = 0; i < barCount; i++) {
        const start = i * blockSize;
        const end = Math.min(start + blockSize, length);
        if (start >= length) {
            rawPeaks.push(0);
            continue;
        }
        let peak = 0;
        let sumSquares = 0;
        let sampleCount = 0;
        // 单个采样块限制最多采样 2000 点，大幅加速长音频解析，避免卡顿
        const step = Math.max(1, Math.floor((end - start) / 2000));
        for (let j = start; j < end; j += step) {
            const val = c1 ? (Math.abs(c0[j]) + Math.abs(c1[j])) * 0.5 : Math.abs(c0[j]);
            if (val > peak) peak = val;
            sumSquares += val * val;
            sampleCount++;
        }
        const rms = sampleCount > 0 ? Math.sqrt(sumSquares / sampleCount) : 0;
        // RMS 占比 65%，Peak 占比 35%，让持续发音与过渡音的能量反差显著增强
        rawPeaks.push(peak * 0.35 + rms * 0.65);
    }

    const maxPeak = Math.max(...rawPeaks, 0.0001);

    return rawPeaks.map((val) => {
        const ratio = val / maxPeak;
        // 采用 1.8 幂次展开动态范围，低响度/底噪迅速压低，重音与高潮充分拔高，对比极鲜明
        const powered = Math.pow(Math.max(0, ratio), 1.8);
        if (powered < 0.015) return 0; // 静音/微弱底噪沉降为 0（露出中心基准虚线）
        const clamped = 0.05 + 0.95 * powered;
        return Math.round(clamped * 1000) / 1000;
    });
}

const AUDIO_CONTEXT_IDLE_SUSPEND_MS = 15_000;
let sharedDecodeAudioContext: AudioContext | null = null;
let audioContextIdleTimer: ReturnType<typeof setTimeout> | null = null;

function cancelAudioContextIdleSuspend() {
    if (audioContextIdleTimer !== null) {
        clearTimeout(audioContextIdleTimer);
        audioContextIdleTimer = null;
    }
}

function scheduleAudioContextIdleSuspend() {
    cancelAudioContextIdleSuspend();
    if (!sharedDecodeAudioContext || sharedDecodeAudioContext.state === "closed" || activeAudioDecodes > 0) return;
    audioContextIdleTimer = setTimeout(() => {
        audioContextIdleTimer = null;
        if (activeAudioDecodes > 0) return;
        const ctx = sharedDecodeAudioContext;
        if (ctx && ctx.state === "running" && typeof ctx.suspend === "function") {
            void ctx.suspend().catch(() => undefined);
        }
    }, AUDIO_CONTEXT_IDLE_SUSPEND_MS);
}

function getSharedDecodeAudioContext(): AudioContext {
    cancelAudioContextIdleSuspend();
    if (sharedDecodeAudioContext && sharedDecodeAudioContext.state !== "closed") {
        if (sharedDecodeAudioContext.state === "suspended" && typeof sharedDecodeAudioContext.resume === "function") {
            void sharedDecodeAudioContext.resume().catch(() => undefined);
        }
        return sharedDecodeAudioContext;
    }
    const AudioContextClass = typeof window !== "undefined" ? window.AudioContext || (window as unknown as { webkitAudioContext: typeof AudioContext }).webkitAudioContext : undefined;
    if (!AudioContextClass) throw new Error("当前环境不支持 Web Audio API");
    sharedDecodeAudioContext = new AudioContextClass();
    return sharedDecodeAudioContext;
}

export async function decodeAudioBufferWithSharedContext(arrayBuffer: ArrayBuffer): Promise<AudioBuffer> {
    return runWithAudioDecodeSlot(async () => {
        const ctx = getSharedDecodeAudioContext();
        return await new Promise<AudioBuffer>((resolve, reject) => {
            ctx.decodeAudioData(arrayBuffer, resolve, reject);
        });
    });
}

export function clearWaveformMemoryCache() {
    waveformMemoryCache.clear();
    cancelAudioContextIdleSuspend();
    const ctx = sharedDecodeAudioContext;
    sharedDecodeAudioContext = null;
    if (ctx && ctx.state !== "closed" && typeof ctx.close === "function") {
        void ctx.close().catch(() => undefined);
    }
}

/**
 * 优先从本地 IndexedDB 缓存或网络拉取音频，并通过 Web Audio API 解码得到真实声波轮廓。
 */
export async function loadAudioWaveform(source: CanvasAudioSource, barCount = AUDIO_WAVEFORM_BARS): Promise<number[]> {
    const rawKey = source.storageKey || source.content;
    if (!rawKey) return [];
    const key = `${rawKey}#bars=${barCount}`;
    if (waveformMemoryCache.has(key)) return waveformMemoryCache.get(key)!;
    const inFlight = waveformInFlight.get(key);
    if (inFlight) return inFlight;

    const promise = runWithAudioDecodeSlot(async () => {
        let arrayBuffer: ArrayBuffer | null = null;
        if (source.storageKey) {
            try {
                const blob = await getCachedResourceBlob(source.storageKey);
                if (blob) arrayBuffer = await blob.arrayBuffer();
            } catch {
                // fall back to network fetch
            }
        }
        if (!arrayBuffer && source.storageKey && resourceIdFromStorageKey(source.storageKey)) {
            try {
                // 使用按交付方式自动选择 credentials 的 getResourceBlob，避免对 ACAO:* 的 CDN/OSS 签名地址强带 Cookie 触发 CORS 报错。
                const blob = await getResourceBlob(source.storageKey, "browser-process");
                if (blob) arrayBuffer = await blob.arrayBuffer();
            } catch {
                // 回落至下方播放地址解析
            }
        }
        if (!arrayBuffer) {
            const url = await resolveAudioSource(source);
            if (!url) throw new Error("缺少音频播放地址");
            const sameOrigin = typeof window !== "undefined" && new URL(url, window.location.origin).origin === window.location.origin;
            const credentials: RequestCredentials = isResourceUrl(url) || sameOrigin ? "include" : "omit";
            const response = await fetch(url, { credentials });
            if (!response.ok) throw new Error(`音频读取失败 (${response.status})`);
            arrayBuffer = await response.arrayBuffer();
        }

        const ctx = getSharedDecodeAudioContext();
        const buffer = await new Promise<AudioBuffer>((resolve, reject) => {
            ctx.decodeAudioData(arrayBuffer!, resolve, reject);
        });
        const peaks = computeWaveformPeaks(buffer, barCount);
        setWaveformMemoryCache(key, peaks);
        return peaks;
    }).finally(() => {
        waveformInFlight.delete(key);
    });

    waveformInFlight.set(key, promise);
    return promise;
}

registerSessionCacheCleaner(clearWaveformMemoryCache);
