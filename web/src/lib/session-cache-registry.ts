const sessionCacheCleaners = new Set<() => void>();

export function registerSessionCacheCleaner(cleaner: () => void) {
    sessionCacheCleaners.add(cleaner);
}

export function runSessionCacheCleaners() {
    for (const cleaner of sessionCacheCleaners) {
        cleaner();
    }
}
