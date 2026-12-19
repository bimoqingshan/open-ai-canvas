import type { CanvasProject } from "@/stores/canvas/use-canvas-store";
import { http } from "@/services/api/request";
import type { ResourceAccess } from "@/services/api/resources";

export type PublicCanvasShareProject = CanvasProject;

export type CanvasShareStatus = {
    enabled: boolean;
    token?: string;
    expiresAt?: string;
    createdAt?: string;
};

export type PublicCanvasShare = {
    project: CanvasProject;
    expiresAt?: string;
};

export function getCanvasShare(projectId: string) {
    return http.get<{ share: CanvasShareStatus }>(`/canvas-projects/${encodeURIComponent(projectId)}/share`);
}

export function createCanvasShare(projectId: string, params: { expiresDays: number; rotate?: boolean }) {
    return http.post<{ share: CanvasShareStatus }>(`/canvas-projects/${encodeURIComponent(projectId)}/share`, params);
}

export function deleteCanvasShare(projectId: string) {
    return http.delete<{ id: string }>(`/canvas-projects/${encodeURIComponent(projectId)}/share`);
}

export function getPublicCanvasShare(token: string, options?: { signal?: AbortSignal }) {
    return http.get<PublicCanvasShare>(`/public/canvas-shares/${encodeURIComponent(token)}`, options?.signal ? { signal: options.signal } : undefined);
}

export function publicCanvasResourcePath(content: string) {
    return /^\/api\/public\/canvas-shares\/[\w-]+\/resources\/[\w-]+\/file$/.test(content) ? content : "";
}

export async function getPublicCanvasThumbnailAccess(path: string, signal: AbortSignal) {
    const { access } = await http.get<{ access: ResourceAccess }>(path.slice("/api".length), { params: { variant: "thumbnail", access: "1" }, session: "public", signal });
    return access;
}
