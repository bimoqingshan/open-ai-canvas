import type { PublicAppearance } from "@/services/api/appearance";

const publicApiBaseURL = (import.meta.env.VITE_CANVAS_BACKEND_URL || "/api").replace(/\/$/, "");

export async function fetchPublicAppearance(signal?: AbortSignal): Promise<PublicAppearance> {
    const response = await fetch(`${publicApiBaseURL}/public/appearance`, {
        method: "GET",
        credentials: "include",
        signal,
    });
    if (!response.ok) {
        throw new Error(`HTTP ${response.status}`);
    }
    const payload = (await response.json()) as {
        code?: number;
        msg?: string;
        data?: { appearance?: PublicAppearance };
    };
    if (payload?.code !== 0 || !payload.data?.appearance) {
        throw new Error(payload?.msg || "Failed to load public appearance");
    }
    return payload.data.appearance;
}
