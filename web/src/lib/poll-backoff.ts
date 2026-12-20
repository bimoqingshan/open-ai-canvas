import { ApiError } from "@/services/api/request";

/** Returns true for auth/not-found errors where continued polling cannot recover. */
export function isTerminalPollError(error: unknown): boolean {
    return error instanceof ApiError && (error.status === 401 || error.status === 403 || error.status === 404);
}

/** Returns true for auth errors (401/403) where polling must stop immediately. */
export function isAuthPollError(error: unknown): boolean {
    return error instanceof ApiError && (error.status === 401 || error.status === 403);
}

/** Exponential backoff clamped to maxMs for transient polling errors. */
export function nextPollBackoffMs(failures: number, baseMs: number, maxMs = 60_000): number {
    if (failures <= 0) return baseMs;
    return Math.min(maxMs, baseMs * 2 ** Math.min(failures, 5));
}
