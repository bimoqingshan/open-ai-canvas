import { http, apiBaseURL, compactApiParams } from "@/services/api/request";
import type { ResourceAccess } from "@/services/api/resources";

export type AdminStorageResource = {
    id: string;
    userId: string;
    userName: string;
    kind: "image" | "video" | "audio" | "file" | string;
    status: "pending" | "ready" | "failed" | "deleted" | string;
    provider: string;
    bucket?: string;
    objectKey: string;
    mimeType: string;
    size: number;
    physicalBytes: number;
    width: number;
    height: number;
    durationMs: number;
    fileUrl: string;
    createdAt: string;
    updatedAt: string;
};

export type AdminResourcePage = {
    items: AdminStorageResource[];
    total: number;
    page: number;
    pageSize: number;
};

export type AdminStorageDimensionStat = {
    count: number;
    logicalBytes: number;
    physicalBytes: number;
};

export type AdminStorageStats = {
    resourceCount: number;
    readyCount: number;
    logicalBytes: number;
    physicalBytes: number;
    localBytes: number;
    remoteBytes: number;
    byKind: Array<AdminStorageDimensionStat & { kind: string }>;
    byProvider: Array<AdminStorageDimensionStat & { provider: string }>;
    /** 对象存储写入失败后先保存到服务器、等待补传的生成作品。 */
    offload: AdminStorageOffloadSummary;
};
export type AdminStorageOffloadSummary = {
    pending: number;
    pendingBytes: number;
    failed: number;
    oldestPending?: string;
    lastErrorCode?: string;
};

export type AdminResourceQuery = {
    keyword?: string;
    kind?: string;
    status?: string;
    provider?: string;
    user?: string;
    userId?: string;
    page?: number;
    pageSize?: number;
};

export type AdminResourceReference = {
    kind: string;
    id: string;
    title: string;
};

export type AdminResourceDeleteBlocked = {
    id: string;
    reason: string;
    references: AdminResourceReference[];
};

export type AdminResourceDeleteResult = {
    deleted: string[];
    blocked: AdminResourceDeleteBlocked[];
};

export async function listAdminResources(query: AdminResourceQuery, signal?: AbortSignal) {
    return http.get<AdminResourcePage>("/admin/resources", { params: compactApiParams(query), signal });
}

export async function getAdminStorageStats(signal?: AbortSignal) {
    const result = await http.get<{ stats: AdminStorageStats }>("/admin/storage/stats", { signal });
    return result.stats;
}

export function deleteAdminResources(resourceIds: string[]) {
    return http.post<AdminResourceDeleteResult>("/admin/resources/delete", { resourceIds });
}

function adminResourceFilePath(id: string) {
    return `/admin/resources/${encodeURIComponent(id)}/file`;
}

export function adminResourceFileUrl(id: string) {
    const base = String(apiBaseURL).replace(/\/+$/, "");
    return `${base}${adminResourceFilePath(id)}`;
}

export async function getAdminResourceDownloadUrl(id: string) {
    const { access } = await http.get<{ access: ResourceAccess }>(adminResourceFilePath(id), { params: { access: 1, download: 1 } });
    // Platform delivery uses the admin route so it checks the session and serves an attachment.
    return access.delivery === "origin" || access.delivery === "cdn" ? access.url : `${adminResourceFileUrl(id)}?download=1`;
}
