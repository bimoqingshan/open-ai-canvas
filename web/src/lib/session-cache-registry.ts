const sessionCacheCleaners = new Set<() => void>();
const sessionCacheFlushers = new Set<() => Promise<void>>();
const sessionMemoryResetters = new Set<() => void>();

export function registerSessionCacheCleaner(cleaner: () => void) {
    sessionCacheCleaners.add(cleaner);
}

export function registerSessionCacheFlusher(flusher: () => Promise<void>) {
    sessionCacheFlushers.add(flusher);
}

export function registerSessionMemoryResetter(resetter: () => void) {
    sessionMemoryResetters.add(resetter);
}

export function runSessionCacheCleaners() {
    for (const cleaner of sessionCacheCleaners) {
        try {
            cleaner();
        } catch (error) {
            console.warn("清理会话缓存失败", error);
        }
    }
}

export function runSessionMemoryResetters() {
    for (const resetter of sessionMemoryResetters) {
        try {
            resetter();
        } catch (error) {
            console.warn("重置会话内存状态失败", error);
        }
    }
}

export async function runSessionCacheFlushers(): Promise<PromiseSettledResult<void>[]> {
    return Promise.allSettled([...sessionCacheFlushers].map((flusher) => flusher()));
}
