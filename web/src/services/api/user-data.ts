import type { Asset } from "@/stores/use-asset-store";
import type { CanvasProject } from "@/stores/canvas/use-canvas-store";
import { compactApiParams, http } from "@/services/api/request";

export type RemoteUserDataSummary = {
    id: string;
    folderId?: string;
    kind?: string;
    title: string;
    createdAt: string;
    updatedAt: string;
    revision?: number;
};

export type AssetFolder = {
    id: string;
    name: string;
    position: number;
    createdAt: string;
    updatedAt: string;
};

export type RemoteAssetPage = {
    assets: Asset[];
    kindCounts: Record<string, number>;
    categoryCounts: Record<string, number>;
    folderCounts: Record<string, number>;
    page: number;
    pageSize: number;
    total: number;
    hasMore: boolean;
};

export type RemoteUserDataSnapshot = {
    assets: Asset[];
    projects: CanvasProject[];
};

export type CanvasLibrarySummary = Pick<CanvasProject, "id" | "projectId" | "title" | "revision" | "createdAt" | "updatedAt"> & {
    nodeCount: number;
    previewNodes: CanvasProject["nodes"];
};

export type CanvasOperation =
    | { type: "create_canvas"; id: string; patch?: Record<string, unknown> }
    | { type: "create_node"; node: CanvasProject["nodes"][number] }
    | { type: "patch_node"; id: string; patch: Record<string, unknown>; before?: Record<string, unknown> }
    | { type: "remove_node"; id: string; expected?: CanvasProject["nodes"][number] }
    | { type: "create_connection"; connection: CanvasProject["connections"][number] }
    | { type: "update_connection"; id: string; connection: CanvasProject["connections"][number]; expected: CanvasProject["connections"][number] }
    | { type: "remove_connection"; id: string; expected?: CanvasProject["connections"][number] }
    | { type: "reorder_connections"; connectionIds: string[]; expectedConnectionIds: string[] }
    | { type: "set_field"; field: "title" | "projectId" | "chatSessions" | "activeChatId" | "starterMode" | "appearance" | "backgroundMode" | "showImageInfo" | "previsScenes" | "timeline"; value: unknown; beforeValue: unknown };

export type CanvasOperationsRequest = {
    mutationId: string;
    baseRevision?: number;
    operations: CanvasOperation[];
    editProofs?: CanvasEditProof[];
};

export type CanvasEditProof = { nodeId: string; sessionId: string; token: string };
export type CanvasEditLease = { nodeId: string; sessionId: string; expiresAt: string };
export type CanvasAgentActivity = { runId: string; status: string; cleanupPending: boolean };
export type CanvasSyncStatus = { revision: number; serverTime: string; leases: CanvasEditLease[]; agent?: CanvasAgentActivity | null };

export function getCanvasSyncStatus(id: string, signal?: AbortSignal) {
    return http.get<CanvasSyncStatus>(`/canvas-projects/${encodeURIComponent(id)}/sync-status`, { signal, timeout: 8000 });
}

export function changeCanvasEditLease(id: string, proof: CanvasEditProof, action: "acquire" | "renew" | "release") {
    return http.post<{ serverTime: string; lease?: CanvasEditLease; token?: string }>(`/canvas-projects/${encodeURIComponent(id)}/edit-lease`, { ...proof, action }, { timeout: 8000 });
}

export function listRemoteCanvasProjectsPage(options: { page: number; pageSize: number; projectId?: string; query?: string; sort?: string; signal?: AbortSignal }) {
    return http.get<{ projects: CanvasLibrarySummary[]; page: number; pageSize: number; total: number; hasMore: boolean }>("/canvas-projects", {
        signal: options.signal,
        params: compactApiParams({ page: options.page, pageSize: options.pageSize, projectId: options.projectId, q: options.query, sort: options.sort }),
    });
}

export function getRemoteUserDataSnapshot() {
    return http.get<RemoteUserDataSnapshot>("/user-data/snapshot", { timeout: 15_000 }).then((snapshot) => ({ ...snapshot, projects: snapshot.projects.map(normalizeRemoteCanvasProject) }));
}

async function readSummaries(url: string, field: "assets" | "projects") {
    const summaries: RemoteUserDataSummary[] = [];
    let after: string | undefined;
    do {
        const page: { assets?: RemoteUserDataSummary[]; projects?: RemoteUserDataSummary[]; next?: string } = await http.get(url, { params: after ? { after } : undefined });
        const batch = page[field];
        if (!Array.isArray(batch)) throw new Error("云端摘要响应无效");
        summaries.push(...batch);
        after = page.next;
    } while (after);
    return summaries;
}

export async function listRemoteAssets() {
    return { assets: await readSummaries("/assets", "assets") };
}

export function listRemoteAssetsPage(options: { page: number; pageSize: number; kind?: string; category?: string; folderId?: string; uncategorized?: boolean; status?: string; query?: string; signal?: AbortSignal }) {
    return http.get<RemoteAssetPage>("/assets", {
        signal: options.signal,
        params: compactApiParams({
            page: options.page,
            pageSize: options.pageSize,
            kind: options.kind,
            category: options.category,
            folderId: options.folderId,
            uncategorized: options.uncategorized ? 1 : undefined,
            status: options.status,
            q: options.query,
        }),
    });
}

export function listAssetFolders(signal?: AbortSignal) {
    return http.get<{ folders: AssetFolder[] }>("/asset-folders", { signal });
}

export function createAssetFolder(name: string) {
    return http.post<{ folder: AssetFolder }>("/asset-folders", { name });
}

export function updateAssetFolder(id: string, name: string) {
    return http.patch<{ folder: AssetFolder }>(`/asset-folders/${encodeURIComponent(id)}`, { name });
}

export function deleteAssetFolder(id: string) {
    return http.delete<{ id: string }>(`/asset-folders/${encodeURIComponent(id)}`);
}

export function moveRemoteAssetsToFolder(assetIds: string[], folderId = "") {
    return http.patch<{ assetIds: string[]; folderId: string }>("/assets/folder", { assetIds, folderId });
}

export function getRemoteAsset(id: string) {
    return http.get<{ asset: Asset }>(`/assets/${encodeURIComponent(id)}`, { timeout: 15_000 });
}

export function getRemoteAssetsByIds(ids: string[]) {
    return http.post<{ assets: Asset[] }>("/assets/batch", { ids }, { timeout: 15_000 });
}

export function upsertRemoteAsset(asset: Asset) {
    return http.put<{ asset: RemoteUserDataSummary }>(`/assets/${encodeURIComponent(asset.id)}`, { asset }, { timeout: 15_000 });
}

export function deleteRemoteAsset(id: string) {
    return http.delete<{ id: string }>(`/assets/${encodeURIComponent(id)}`);
}

export function deleteRemoteAssets(ids: string[]) {
    return http.post<{ ids: string[] }>("/assets/batch-delete", ids);
}

export async function listRemoteCanvasProjects() {
    return { projects: await readSummaries("/canvas-projects", "projects") };
}

function normalizeRemoteCanvasProject(project: CanvasProject): CanvasProject {
    // API 创建及旧画布可省略空会话和预演场景，持久层和副本都使用数组。
    const { chatSessions = [], previsScenes = [] } = project;
    if (!Array.isArray(chatSessions)) throw new Error("画布会话数据格式无效，请重新读取或修复画布");
    if (!Array.isArray(previsScenes)) throw new Error("画布预演场景数据格式无效，请重新读取或修复画布");
    if (chatSessions === project.chatSessions && previsScenes === project.previsScenes) return project;
    return { ...project, chatSessions, previsScenes };
}

export function getRemoteCanvasProject(id: string, knownProject?: CanvasProject) {
    if (!knownProject || knownProject.id !== id || !Number.isSafeInteger(knownProject.revision)) {
        return http.get<{ project: CanvasProject }>(`/canvas-projects/${encodeURIComponent(id)}`, { timeout: 15_000 }).then((result) => ({ ...result, project: normalizeRemoteCanvasProject(result.project), notModified: false }));
    }
    const etag = `"canvas-${knownProject.revision}"`;
    return http
        .get<{ project: CanvasProject } | { notModified: true }>(`/canvas-projects/${encodeURIComponent(id)}`, {
            timeout: 15_000,
            headers: { "If-None-Match": etag },
            validateStatus: (status) => (status >= 200 && status < 300) || status === 304,
            allowNotModified: true,
        })
        .then((result) => ("notModified" in result ? { project: normalizeRemoteCanvasProject(knownProject), notModified: true } : { ...result, project: normalizeRemoteCanvasProject(result.project), notModified: false }));
}

export function applyRemoteCanvasOperations(id: string, request: CanvasOperationsRequest) {
    return http.patch<{ project: RemoteUserDataSummary & { revision: number; cleanLinearWrite?: boolean }; mutationId: string }>(`/canvas-projects/${encodeURIComponent(id)}/operations`, request, { timeout: 15_000 });
}

export function deleteRemoteCanvasProject(id: string) {
    return http.delete<{ id: string }>(`/canvas-projects/${encodeURIComponent(id)}`);
}
