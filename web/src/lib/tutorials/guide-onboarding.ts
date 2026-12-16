import { useSyncExternalStore } from "react";

import { CANVAS_BASICS_EPISODES, CANVAS_BASICS_ROUTE } from "@/lib/tutorials/canvas-basics";

const LEGACY_WATCHED_KEY = "linghua:canvas-basics:watched:v1";
const WATCHED_KEY_PREFIX = "linghua:canvas-basics:watched:v1:";
const MUTED_KEY_PREFIX = "linghua:guide-onboarding:muted:v1:";
const SESSION_DISMISSED_KEY_PREFIX = "linghua:guide-onboarding:session-dismissed:v1:";
const PENDING_KEY = "linghua:guide-onboarding:pending";
const PROGRESS_CHANGE_EVENT = "linghua:canvas-basics:progress-change";

const VALID_EPISODE_IDS = new Set(CANVAS_BASICS_EPISODES.map((ep) => ep.id));

function watchedStorageKey(userId?: string): string {
    return userId ? `${WATCHED_KEY_PREFIX}${userId}` : LEGACY_WATCHED_KEY;
}

function parseEpisodeList(raw: string | null): string[] {
    if (!raw) return [];
    try {
        const parsed = JSON.parse(raw);
        if (!Array.isArray(parsed)) return [];
        const unique = new Set<string>();
        for (const item of parsed) {
            if (typeof item === "string" && VALID_EPISODE_IDS.has(item)) {
                unique.add(item);
            }
        }
        return [...unique];
    } catch {
        return [];
    }
}

function notifyProgressChange() {
    if (typeof window === "undefined") return;
    const EventCtor = window.Event ?? Event;
    window.dispatchEvent(new EventCtor(PROGRESS_CHANGE_EVENT));
}

export function readWatchedEpisodeIds(userId?: string): string[] {
    if (typeof window === "undefined") return [];
    try {
        const primaryKey = watchedStorageKey(userId);
        const primaryRaw = window.localStorage.getItem(primaryKey);
        if (primaryRaw !== null) {
            return parseEpisodeList(primaryRaw);
        }
        if (userId) {
            // Inherit guest progress on first sign-in if the user watched episodes before logging in.
            return parseEpisodeList(window.localStorage.getItem(LEGACY_WATCHED_KEY));
        }
        return [];
    } catch {
        return [];
    }
}

export function markEpisodeWatched(episodeId: string, userId?: string): string[] {
    if (!VALID_EPISODE_IDS.has(episodeId)) return readWatchedEpisodeIds(userId);
    const current = readWatchedEpisodeIds(userId);
    if (current.includes(episodeId)) return current;
    const next = [...current, episodeId];
    if (typeof window !== "undefined") {
        try {
            window.localStorage.setItem(watchedStorageKey(userId), JSON.stringify(next));
        } catch {
            // Ignore storage quota / private browsing errors.
        }
        notifyProgressChange();
    }
    return next;
}

export function isCanvasBasicsCompleted(watchedIds: readonly string[]): boolean {
    if (watchedIds.length < CANVAS_BASICS_EPISODES.length) return false;
    const watched = new Set(watchedIds);
    return CANVAS_BASICS_EPISODES.every((ep) => watched.has(ep.id));
}

export function getNextUnwatchedEpisodeId(watchedIds: readonly string[]): string {
    const watched = new Set(watchedIds);
    return CANVAS_BASICS_EPISODES.find((ep) => !watched.has(ep.id))?.id || CANVAS_BASICS_EPISODES[0].id;
}

function subscribeProgress(callback: () => void) {
    if (typeof window === "undefined") return () => undefined;
    const onStorage = (event: StorageEvent) => {
        if (!event.key || event.key.startsWith(LEGACY_WATCHED_KEY) || event.key.startsWith(MUTED_KEY_PREFIX)) {
            callback();
        }
    };
    window.addEventListener(PROGRESS_CHANGE_EVENT, callback);
    window.addEventListener("storage", onStorage);
    return () => {
        window.removeEventListener(PROGRESS_CHANGE_EVENT, callback);
        window.removeEventListener("storage", onStorage);
    };
}

function readProgressSnapshotKey(userId?: string): string {
    return readWatchedEpisodeIds(userId).join(",");
}

export function useCanvasBasicsProgress(userId?: string) {
    const serialized = useSyncExternalStore(
        subscribeProgress,
        () => readProgressSnapshotKey(userId),
        () => "",
    );
    const watchedIds = serialized ? serialized.split(",") : [];
    const totalCount = CANVAS_BASICS_EPISODES.length;
    const watchedCount = watchedIds.length;
    const completed = isCanvasBasicsCompleted(watchedIds);
    const nextUnwatchedId = getNextUnwatchedEpisodeId(watchedIds);
    return { watchedIds, watchedCount, totalCount, completed, nextUnwatchedId };
}

export function markGuideOnboardingPending() {
    if (typeof window === "undefined") return;
    try {
        window.sessionStorage.setItem(PENDING_KEY, "1");
    } catch {
        // Ignore storage restrictions.
    }
    notifyProgressChange();
}

export function isGuideOnboardingPending(): boolean {
    if (typeof window === "undefined") return false;
    try {
        return window.sessionStorage.getItem(PENDING_KEY) === "1";
    } catch {
        return false;
    }
}

export function isGuideOnboardingMuted(userId: string): boolean {
    if (typeof window === "undefined" || !userId) return true;
    try {
        return window.localStorage.getItem(`${MUTED_KEY_PREFIX}${userId}`) === "1";
    } catch {
        return true;
    }
}

export function markGuideOnboardingMuted(userId: string) {
    if (typeof window === "undefined") return;
    try {
        if (userId) {
            window.localStorage.setItem(`${MUTED_KEY_PREFIX}${userId}`, "1");
            window.sessionStorage.setItem(`${SESSION_DISMISSED_KEY_PREFIX}${userId}`, "1");
        }
        window.sessionStorage.removeItem(PENDING_KEY);
    } catch {
        // Ignore storage restrictions.
    }
    notifyProgressChange();
}

export function isGuideOnboardingDismissedForSession(userId: string): boolean {
    if (typeof window === "undefined" || !userId) return true;
    try {
        return window.sessionStorage.getItem(`${SESSION_DISMISSED_KEY_PREFIX}${userId}`) === "1";
    } catch {
        return true;
    }
}

export function markGuideOnboardingDismissedForSession(userId: string) {
    if (typeof window === "undefined") return;
    try {
        if (userId) window.sessionStorage.setItem(`${SESSION_DISMISSED_KEY_PREFIX}${userId}`, "1");
        window.sessionStorage.removeItem(PENDING_KEY);
    } catch {
        // Ignore storage restrictions.
    }
    notifyProgressChange();
}

export function isGuideOnboardingEligiblePath(pathname: string): boolean {
    if (!pathname) return false;
    if (pathname === CANVAS_BASICS_ROUTE || pathname.startsWith(`${CANVAS_BASICS_ROUTE}/`)) return false;
    if (pathname.startsWith("/admin") || pathname.startsWith("/login") || pathname.startsWith("/register") || pathname.startsWith("/forgot-password")) return false;
    if (/^\/canvas\/[^/]+/.test(pathname)) return false;
    return true;
}

export function shouldShowGuideOnboarding(userId: string | undefined, pathname: string, watchedIds?: readonly string[]): boolean {
    if (!userId || !isGuideOnboardingEligiblePath(pathname)) return false;
    const progress = watchedIds ?? readWatchedEpisodeIds(userId);
    if (isCanvasBasicsCompleted(progress)) return false;
    if (isGuideOnboardingMuted(userId)) return false;
    if (isGuideOnboardingPending()) return true;
    return !isGuideOnboardingDismissedForSession(userId);
}

export type GuideAnchorRect = {
    top: number;
    left: number;
    width: number;
    height: number;
    right: number;
    bottom: number;
};

export const GUIDE_POPOVER_WIDTH = 360;
export const GUIDE_POPOVER_HEIGHT_ESTIMATE = 350;
export const GUIDE_SPOTLIGHT_PADDING = 5;
export const GUIDE_VIEWPORT_EDGE_MARGIN = 16;

export function computeGuidePopoverLayout(anchorRect: GuideAnchorRect | null, viewport: { width: number; height: number }, topSafeInset = GUIDE_VIEWPORT_EDGE_MARGIN) {
    const hasAnchor = Boolean(anchorRect && anchorRect.right + GUIDE_POPOVER_WIDTH + 28 <= viewport.width);
    if (!hasAnchor || !anchorRect) {
        return {
            hasAnchor: false,
            spotlightStyle: undefined,
            popoverTop: undefined,
            popoverLeft: undefined,
            arrowOffset: 48,
        };
    }

    const minTop = Math.max(GUIDE_VIEWPORT_EDGE_MARGIN, topSafeInset);
    const maxTop = Math.max(minTop, viewport.height - GUIDE_POPOVER_HEIGHT_ESTIMATE - GUIDE_VIEWPORT_EDGE_MARGIN);
    const popoverTop = Math.min(Math.max(minTop, anchorRect.top + anchorRect.height / 2 - 78), maxTop);
    const popoverLeft = anchorRect.right + 18;
    const arrowOffset = Math.min(Math.max(24, anchorRect.top + anchorRect.height / 2 - popoverTop), GUIDE_POPOVER_HEIGHT_ESTIMATE - 28);

    return {
        hasAnchor: true,
        spotlightStyle: {
            top: anchorRect.top - GUIDE_SPOTLIGHT_PADDING,
            left: anchorRect.left - GUIDE_SPOTLIGHT_PADDING,
            width: anchorRect.width + GUIDE_SPOTLIGHT_PADDING * 2,
            height: anchorRect.height + GUIDE_SPOTLIGHT_PADDING * 2,
        },
        popoverTop,
        popoverLeft,
        arrowOffset,
    };
}
