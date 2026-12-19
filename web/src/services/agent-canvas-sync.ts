import type { AgentEvent } from "@/services/api/agent";
import type { AgentCanvasPatch } from "@/lib/canvas/agent-canvas-patch";

type Options = {
    canvasId: string;
    applyPatches: (patches: AgentCanvasPatch[]) => Promise<unknown>;
    refresh: () => Promise<unknown>;
    onError: (error: unknown) => void;
    batchMs?: number;
    refreshIntervalMs?: number;
};

/** Batch SSE bursts; only missing/out-of-order deltas need a rate-limited snapshot. */
export function createAgentCanvasSync(options: Options) {
    let patches: AgentCanvasPatch[] = [];
    let needsRefresh = false;
    let disposed = false;
    let running = false;
    let lastRefresh = -Infinity;
    let refreshFailureCount = 0;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const currentRetryDelay = () => {
        const baseInterval = options.refreshIntervalMs ?? 1000;
        return refreshFailureCount > 0 ? Math.min(30_000, baseInterval * 2 ** Math.min(refreshFailureCount, 5)) : baseInterval;
    };
    const schedule = () => {
        if (disposed || running || timer || (!patches.length && !needsRefresh)) return;
        const retryDelay = currentRetryDelay();
        const wait = patches.length ? (options.batchMs ?? 40) : Math.max(options.batchMs ?? 40, retryDelay - (Date.now() - lastRefresh));
        timer = setTimeout(() => {
            timer = undefined;
            void flush();
        }, wait);
    };
    const flush = async () => {
        if (disposed || running) return;
        running = true;
        const batch = patches;
        patches = [];
        try {
            if (batch.length) {
                try {
                    await options.applyPatches(batch);
                } catch {
                    needsRefresh = true;
                }
            }
            if (!disposed && needsRefresh && Date.now() - lastRefresh >= currentRetryDelay()) {
                needsRefresh = false;
                lastRefresh = Date.now();
                try {
                    await options.refresh();
                    refreshFailureCount = 0;
                } catch (error) {
                    needsRefresh = true;
                    refreshFailureCount += 1;
                    throw error;
                }
            }
        } catch (error) {
            if (!disposed) options.onError(error);
        } finally {
            running = false;
            schedule();
        }
    };
    return {
        receive(event: AgentEvent) {
            if (disposed || (event.payload.canvasId && event.payload.canvasId !== options.canvasId)) return;
            const patch = event.payload.canvasPatch as AgentCanvasPatch | undefined;
            if (patch && patch.canvasId === options.canvasId) {
                patches.push(patch);
            } else if (event.type === "canvas_undone" || event.type === "canvas_updated" || event.type === "canvas_created" || event.type === "generation_task_created" || event.payload.requiresRefresh === true) {
                // Explicit invalidation/undo events must never be dropped just because
                // a delta patch landed in the same batch window.
                needsRefresh = true;
            } else if (
                !patches.length &&
                (event.type === "tool_failed" ||
                    event.type === "run_failed" ||
                    (event.type === "tool_completed" && ["canvas_apply_ops", "canvas_build_board", "generate_media", "generate_media_batch", "media_batch_control"].includes(String(event.payload.toolName))))
            ) {
                needsRefresh = true;
            }
            schedule();
        },
        reconcile() {
            if (!disposed) {
                needsRefresh = true;
                schedule();
            }
        },
        dispose() {
            disposed = true;
            if (timer) {
                clearTimeout(timer);
                timer = undefined;
            }
            patches = [];
            needsRefresh = false;
        },
    };
}
