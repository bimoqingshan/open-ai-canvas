import { FFmpeg } from "@ffmpeg/ffmpeg";
import ffmpegCoreURL from "@ffmpeg/core?url";
import ffmpegWasmURL from "@ffmpeg/core/wasm?url";
import { fetchFile } from "@ffmpeg/util";

import { getMediaBlob } from "@/services/file-storage";
import { buildRecordingTranscodeArgs, resolveRecordingTranscodeTimeout } from "./canvas-video-merge-args";

export type MergeVideoInput = { id: string; url?: string; storageKey?: string };
export type MergeVideoProgress = { phase: "loading" | "reading" | "encoding"; progress: number };

const FFMPEG_IDLE_MS = 30_000;
const FFMPEG_LOAD_ERROR = "浏览器视频转码组件（FFmpeg.wasm）加载失败，请刷新页面后重试；自部署时确认前端 /assets 下的 ffmpeg-core 文件能访问（这一步在浏览器执行，与服务器是否安装 FFmpeg 无关）";

let ffmpegInstance: FFmpeg | null = null;
let queueTail: Promise<void> = Promise.resolve();
let pendingTasks = 0;
let idleTimer: ReturnType<typeof setTimeout> | undefined;
let ffmpegJobSerial = 0;
const terminatedFFmpegs = new WeakSet<FFmpeg>();

// FFmpeg 只在用户明确开始媒体处理时加载，避免 wasm 和 worker 进入画布首屏路径。
export async function loadFFmpeg(onProgress?: (progress: MergeVideoProgress) => void) {
    if (ffmpegInstance) return ffmpegInstance;
    const ffmpeg = new FFmpeg();
    try {
        onProgress?.({ phase: "loading", progress: 0 });
        await ffmpeg.load({ coreURL: ffmpegCoreURL, wasmURL: ffmpegWasmURL });
        ffmpegInstance = ffmpeg;
        return ffmpeg;
    } catch (cause) {
        resetFFmpeg(ffmpeg);
        throw new Error(FFMPEG_LOAD_ERROR, { cause });
    }
}

function resetFFmpeg(ffmpeg: FFmpeg) {
    if (ffmpegInstance === ffmpeg) ffmpegInstance = null;
    if (terminatedFFmpegs.has(ffmpeg)) return;
    terminatedFFmpegs.add(ffmpeg);
    ffmpeg.terminate();
}

const FFMPEG_DEFAULT_EXEC_TIMEOUT_MS = 180_000;
const FFMPEG_WATCHDOG_SLACK_MS = 15_000;
const FFMPEG_CLEANUP_TIMEOUT_MS = 5_000;
const FFMPEG_FETCH_TIMEOUT_MS = 60_000;

function createAbortError(signal?: AbortSignal) {
    return signal?.reason ?? new DOMException("媒体处理已取消", "AbortError");
}

function isAbortError(error: unknown) {
    return Boolean(error && typeof error === "object" && (error as { name?: unknown }).name === "AbortError");
}

export function resetFFmpegInstance(ffmpeg: FFmpeg) {
    resetFFmpeg(ffmpeg);
}

/**
 * 为 FFmpeg.exec 附加看门狗超时与 AbortSignal 立即中断：
 * WASM worker 卡死或用户取消时立即 terminate 释放线程与 MEMFS，防止阻塞共享队列。
 */
export async function execFFmpegWithGuard(ffmpeg: FFmpeg, args: string[], options: { timeoutMs?: number; watchdogSlackMs?: number; signal?: AbortSignal; timeoutMessage?: string } = {}): Promise<number> {
    const timeoutMs = options.timeoutMs ?? FFMPEG_DEFAULT_EXEC_TIMEOUT_MS;
    const watchdogMs = timeoutMs + (options.watchdogSlackMs ?? FFMPEG_WATCHDOG_SLACK_MS);
    const signal = options.signal;
    if (signal?.aborted) {
        resetFFmpeg(ffmpeg);
        throw createAbortError(signal);
    }
    let timer: ReturnType<typeof setTimeout> | undefined;
    let onAbort: (() => void) | undefined;
    const execPromise = ffmpeg.exec(args, timeoutMs);
    // 终止卡死 Worker 后原 exec Promise 可能延后 reject，吞掉其孤儿 rejection 避免未处理异常。
    void execPromise.catch(() => undefined);
    const guardPromise = new Promise<number>((_, reject) => {
        timer = setTimeout(() => {
            resetFFmpeg(ffmpeg);
            reject(new Error(options.timeoutMessage ?? "媒体处理超时"));
        }, watchdogMs);
        if (signal) {
            onAbort = () => {
                resetFFmpeg(ffmpeg);
                reject(createAbortError(signal));
            };
            signal.addEventListener("abort", onAbort, { once: true });
        }
    });
    try {
        return await Promise.race([execPromise, guardPromise]);
    } finally {
        if (timer !== undefined) clearTimeout(timer);
        if (signal && onAbort) signal.removeEventListener("abort", onAbort);
    }
}

/**
 * 清理 FFmpeg MEMFS 临时文件：
 * 当 worker 已不健康或任务已取消时必须先终止 worker（直接释放整个 MEMFS），
 * 不能向可能卡死的 worker 发 deleteFile 导致共享队列永久死锁。
 */
export async function cleanupFFmpegFiles(ffmpeg: FFmpeg, files: string[], healthy: boolean, signal?: AbortSignal) {
    if (!healthy || signal?.aborted) {
        resetFFmpeg(ffmpeg);
        return;
    }
    if (!files.length) return;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let timedOut = false;
    const cleanup = Promise.all(files.map((file) => ffmpeg.deleteFile(file).catch(() => undefined)));
    try {
        await Promise.race([
            cleanup,
            new Promise<void>((resolve) => {
                timer = setTimeout(() => {
                    timedOut = true;
                    resolve();
                }, FFMPEG_CLEANUP_TIMEOUT_MS);
            }),
        ]);
    } finally {
        if (timer !== undefined) clearTimeout(timer);
    }
    if (timedOut) {
        resetFFmpeg(ffmpeg);
    }
}

async function fetchVideoBlob(url: string, signal?: AbortSignal): Promise<Blob> {
    signal?.throwIfAborted();
    let controller: AbortController | undefined;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let onAbort: (() => void) | undefined;
    if (typeof AbortController !== "undefined") {
        controller = new AbortController();
        if (signal) {
            onAbort = () => controller?.abort(createAbortError(signal));
            signal.addEventListener("abort", onAbort, { once: true });
        }
        timer = setTimeout(() => controller?.abort(new Error("视频资源下载超时")), FFMPEG_FETCH_TIMEOUT_MS);
    }
    try {
        const response = await fetch(url, { signal: controller?.signal ?? signal });
        if (!response.ok) throw new Error(`视频资源请求失败（${response.status}）`);
        const blob = await response.blob();
        signal?.throwIfAborted();
        return blob;
    } finally {
        if (timer !== undefined) clearTimeout(timer);
        if (signal && onAbort) signal.removeEventListener("abort", onAbort);
    }
}

/** 整个任务（包括输入读取和清理）独占虚拟文件系统，避免并发任务互相覆盖文件。 */
export function runFFmpegTask<T>(work: (ffmpeg: FFmpeg) => Promise<T>, onProgress?: (progress: MergeVideoProgress) => void, signal?: AbortSignal): Promise<T> {
    if (signal?.aborted) return Promise.reject(signal.reason ?? new DOMException("媒体处理已取消", "AbortError"));
    pendingTasks += 1;
    clearTimeout(idleTimer);
    idleTimer = undefined;
    const task = queueTail.then(async () => {
        try {
            signal?.throwIfAborted();
            const ffmpeg = await loadFFmpeg(onProgress);
            signal?.throwIfAborted();
            const result = await work(ffmpeg);
            signal?.throwIfAborted();
            return result;
        } finally {
            pendingTasks -= 1;
            if (!pendingTasks && ffmpegInstance) {
                idleTimer = setTimeout(() => {
                    idleTimer = undefined;
                    if (pendingTasks || !ffmpegInstance) return;
                    resetFFmpeg(ffmpegInstance);
                }, FFMPEG_IDLE_MS);
            }
        }
    });
    queueTail = task.then(
        () => undefined,
        () => undefined,
    );
    return task;
}

export type TranscodeVideoOptions = {
    /** 镜头帧率与时长，给出后按固定帧率输出并裁到镜头时长。 */
    fps?: number;
    duration?: number;
    onProgress?: (progress: MergeVideoProgress) => void;
    signal?: AbortSignal;
};

type TranscodeProgress = ((progress: MergeVideoProgress) => void) | undefined;

export function transcodeVideoToMp4(input: Blob, options?: TranscodeVideoOptions): Promise<Blob>;
export function transcodeVideoToMp4(input: Blob, onProgress?: TranscodeProgress, signal?: AbortSignal): Promise<Blob>;
export function transcodeVideoToMp4(input: Blob, optionsOrProgress: TranscodeVideoOptions | TranscodeProgress = {}, signal?: AbortSignal): Promise<Blob> {
    const options = typeof optionsOrProgress === "function" || optionsOrProgress === undefined ? { onProgress: optionsOrProgress, signal } : optionsOrProgress;
    const onProgress = options.onProgress;
    const taskSignal = options.signal;

    return runFFmpegTask(
        async (ffmpeg) => {
            const serial = (ffmpegJobSerial += 1);
            const inputName = `recording-${serial}.${input.type.includes("mp4") ? "mp4" : "webm"}`;
            const outputName = `recording-${serial}-transcoded.mp4`;
            const logs: string[] = [];
            let healthy = true;
            const onLog = ({ message }: { message: string }) => {
                if (message) logs.push(message);
                if (logs.length > 40) logs.shift();
            };
            const onEncodeProgress = ({ time }: { time: number }) => {
                if (options.duration && Number.isFinite(time) && time > 0) {
                    onProgress?.({ phase: "encoding", progress: Math.min(99, Math.round(55 + (time / 1e6 / options.duration) * 44)) });
                }
            };
            try {
                await ffmpeg.writeFile(inputName, await fetchFile(input));
                taskSignal?.throwIfAborted();
                onProgress?.({ phase: "encoding", progress: 55 });
                ffmpeg.on("log", onLog);
                ffmpeg.on("progress", onEncodeProgress);
                const timeout = resolveRecordingTranscodeTimeout(options.duration);
                let exitCode = 1;
                try {
                    exitCode = await execFFmpegWithGuard(ffmpeg, buildRecordingTranscodeArgs(inputName, outputName, { fps: options.fps, duration: options.duration }), {
                        timeoutMs: timeout,
                        signal: taskSignal,
                        timeoutMessage: "视频转码超时",
                    });
                } catch (error) {
                    healthy = false;
                    if (taskSignal?.aborted || isAbortError(error)) {
                        throw isAbortError(error) ? error : createAbortError(taskSignal);
                    }
                    throw new Error(error instanceof Error && error.message === "视频转码超时" ? "视频转码超时：镜头较长时请缩短镜头或降低帧率后重试" : "视频转码中断，请重试", { cause: error });
                } finally {
                    ffmpeg.off("log", onLog);
                    ffmpeg.off("progress", onEncodeProgress);
                }
                taskSignal?.throwIfAborted();
                if (exitCode !== 0) {
                    healthy = false;
                    console.error("录制视频转码失败", { exitCode, bytes: input.size, mimeType: input.type, logs: logs.slice(-12) });
                    throw new Error("视频转码失败，请重试");
                }
                const output = await ffmpeg.readFile(outputName);
                taskSignal?.throwIfAborted();
                onProgress?.({ phase: "encoding", progress: 100 });
                return new Blob([output as BlobPart], { type: "video/mp4" });
            } catch (error) {
                healthy = false;
                throw error;
            } finally {
                await cleanupFFmpegFiles(ffmpeg, [inputName, outputName], healthy, taskSignal);
            }
        },
        onProgress,
        taskSignal,
    );
}

export async function mergeVideos(inputs: MergeVideoInput[], onProgress?: (progress: MergeVideoProgress) => void, signal?: AbortSignal) {
    if (inputs.length < 2) throw new Error("至少选择 2 个视频才能合并");
    return runFFmpegTask(
        async (ffmpeg) => {
            const serial = (ffmpegJobSerial += 1);
            const files: string[] = [];
            let healthy = true;
            try {
                for (let index = 0; index < inputs.length; index += 1) {
                    signal?.throwIfAborted();
                    const input = inputs[index];
                    const storedBlob = input.storageKey ? await getMediaBlob(input.storageKey) : null;
                    signal?.throwIfAborted();
                    const remoteBlob = !storedBlob && input.url ? await fetchVideoBlob(input.url, signal) : null;
                    const blob = storedBlob || remoteBlob;
                    if (!blob) throw new Error(`无法读取第 ${index + 1} 个视频`);
                    const name = `merge-${serial}-${index}.mp4`;
                    await ffmpeg.writeFile(name, await fetchFile(blob));
                    signal?.throwIfAborted();
                    files.push(name);
                    onProgress?.({ phase: "reading", progress: Math.round(((index + 1) / inputs.length) * 45) });
                }
                const concatList = files.map((file) => `file '${file}'`).join("\n");
                const concatName = `merge-${serial}.txt`;
                const outputName = `merge-${serial}.mp4`;
                files.push(concatName, outputName);
                await ffmpeg.writeFile(concatName, concatList);
                signal?.throwIfAborted();
                onProgress?.({ phase: "encoding", progress: 55 });
                let exitCode = await execFFmpegWithGuard(ffmpeg, ["-f", "concat", "-safe", "0", "-i", concatName, "-c", "copy", outputName], {
                    timeoutMs: FFMPEG_DEFAULT_EXEC_TIMEOUT_MS,
                    signal,
                    timeoutMessage: "视频合并超时，请减少片段数量或缩短时长后重试",
                });
                signal?.throwIfAborted();
                if (exitCode !== 0) {
                    exitCode = await execFFmpegWithGuard(
                        ffmpeg,
                        ["-f", "concat", "-safe", "0", "-i", concatName, "-vf", "scale=trunc(iw/2)*2:trunc(ih/2)*2", "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-c:a", "aac", "-movflags", "+faststart", "-threads", "1", outputName],
                        {
                            timeoutMs: FFMPEG_DEFAULT_EXEC_TIMEOUT_MS,
                            signal,
                            timeoutMessage: "视频合并超时，请减少片段数量或缩短时长后重试",
                        },
                    );
                }
                signal?.throwIfAborted();
                if (exitCode !== 0) {
                    healthy = false;
                    throw new Error("视频编码失败，请确认视频编码格式兼容");
                }
                const output = await ffmpeg.readFile(outputName);
                signal?.throwIfAborted();
                onProgress?.({ phase: "encoding", progress: 100 });
                return new Blob([output as BlobPart], { type: "video/mp4" });
            } catch (error) {
                healthy = false;
                throw error;
            } finally {
                await cleanupFFmpegFiles(ffmpeg, files, healthy, signal);
            }
        },
        onProgress,
        signal,
    );
}
