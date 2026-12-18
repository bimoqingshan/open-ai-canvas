export type CanvasDeviceEnvironment = {
    userAgent?: string;
    platform?: string;
    maxTouchPoints?: number;
    coarsePointer?: boolean;
    viewportWidth?: number;
};

export function readCanvasDeviceEnvironment(): CanvasDeviceEnvironment {
    const nav = typeof navigator !== "undefined" ? navigator : undefined;
    const win = typeof window !== "undefined" ? window : undefined;
    if (!nav && !win) return {};
    return {
        userAgent: nav?.userAgent,
        platform: nav?.platform,
        maxTouchPoints: nav?.maxTouchPoints,
        coarsePointer: typeof win?.matchMedia === "function" ? win.matchMedia("(pointer: coarse)").matches : undefined,
        viewportWidth: typeof win?.innerWidth === "number" ? win.innerWidth : undefined,
    };
}

export function isIOSWebKitEnvironment(env: CanvasDeviceEnvironment = readCanvasDeviceEnvironment()): boolean {
    const ua = env.userAgent || "";
    if (/iPhone|iPad|iPod/i.test(ua)) return true;
    return env.platform === "MacIntel" && (env.maxTouchPoints ?? 0) > 1;
}

export function isMobileCanvasEnvironment(env: CanvasDeviceEnvironment = readCanvasDeviceEnvironment()): boolean {
    if (isIOSWebKitEnvironment(env)) return true;
    const ua = env.userAgent || "";
    if (/Android|Mobile|HarmonyOS/i.test(ua)) return true;
    if (env.coarsePointer && ((env.viewportWidth ?? Number.POSITIVE_INFINITY) <= 1024 || (env.maxTouchPoints ?? 0) > 0)) {
        return true;
    }
    return false;
}

export function effectiveCanvasImageDpr(
    dpr = typeof globalThis !== "undefined" ? globalThis.devicePixelRatio || 1 : 1,
    mobile = isMobileCanvasEnvironment(),
): number {
    if (mobile) return 1;
    return Math.max(1, Number.isFinite(dpr) ? dpr : 1);
}

export function canvasGraphicsPixelRatio(
    dpr = typeof globalThis !== "undefined" ? globalThis.devicePixelRatio || 1 : 1,
    mobile = isMobileCanvasEnvironment(),
): number {
    const cap = mobile ? 2 : 3;
    return Math.min(cap, Math.max(1, Number.isFinite(dpr) ? dpr : 1));
}

export function canvasImageLoaderLimits(mobile = isMobileCanvasEnvironment()) {
    if (mobile) {
        return {
            maxActivePreparations: 2,
            maxCachedImages: 16,
            maxCachedPixels: 4_000_000,
        };
    }
    return {
        maxActivePreparations: 4,
        maxCachedImages: 48,
        maxCachedPixels: 16_000_000,
    };
}
