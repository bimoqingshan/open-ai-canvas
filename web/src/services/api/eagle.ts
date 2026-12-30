import { ApiError, http, apiBaseURL } from "@/services/api/request";

export type EagleFolder = {
    id: string;
    name: string;
    parentId?: string;
};

export type EagleLibrary = {
    applicationVersion: string;
    libraryName: string;
    folders: EagleFolder[];
};

export type EagleItem = {
    id: string;
    name: string;
    size: number;
    extension: string;
    tags: string[];
    folderIds: string[];
    url: string;
    annotation: string;
    modificationTime: number;
    width?: number;
    height?: number;
    deleted: boolean;
};

export type EagleAddItemInput = {
    url: string;
    name: string;
    folderId?: string;
    tags?: string[];
    annotation?: string;
    website?: string;
    modificationTime?: number;
};

export async function getEagleLibrary(baseUrl: string, signal?: AbortSignal) {
    return http.get<{ library: EagleLibrary }>("/plugins/eagle/library", { params: { baseUrl }, signal });
}

export async function listEagleItems(input: { baseUrl: string; folderId?: string; keyword?: string; limit?: number; offset?: number; signal?: AbortSignal }) {
    return http.get<{ items: EagleItem[] }>("/plugins/eagle/items", {
        signal: input.signal,
        params: {
            baseUrl: input.baseUrl,
            folderId: input.folderId || undefined,
            keyword: input.keyword || undefined,
            limit: input.limit,
            offset: input.offset,
        },
    });
}

export function eagleItemThumbnailUrl(itemId: string, baseUrl: string) {
    return `${String(apiBaseURL).replace(/\/+$/, "")}/plugins/eagle/items/${encodeURIComponent(itemId)}/thumbnail?baseUrl=${encodeURIComponent(baseUrl)}`;
}

export function eagleItemFileUrl(itemId: string, baseUrl: string) {
    return String(apiBaseURL).replace(/\/+$/, "") + "/plugins/eagle/items/" + encodeURIComponent(itemId) + "/file?baseUrl=" + encodeURIComponent(baseUrl);
}

export async function downloadEagleItem(itemId: string, baseUrl: string, signal?: AbortSignal) {
    try {
        const response = await http.raw<Blob>({ method: "get", url: `/plugins/eagle/items/${encodeURIComponent(itemId)}/file`, params: { baseUrl }, responseType: "blob", signal, timeout: 0 });
        return response.data;
    } catch (error) {
        if (!(error instanceof ApiError)) throw error;
        const blob = (error.cause as { response?: { data?: unknown } } | undefined)?.response?.data;
        if (!(blob instanceof Blob)) throw error;
        let message = "读取 Eagle 素材失败";
        try {
            const body = JSON.parse(await blob.text());
            if (typeof body?.msg === "string" && body.msg) message = body.msg;
        } catch {
            // 保留通用错误，避免把 HTML 或服务器内部信息展示给用户。
        }
        throw new ApiError(message, { status: error.status, cause: error });
    }
}

export async function addEagleItem(baseUrl: string, input: EagleAddItemInput, signal?: AbortSignal) {
    return http.post<{ item: { id?: string } }>(`/plugins/eagle/items?baseUrl=${encodeURIComponent(baseUrl)}`, input, { signal });
}

export async function createEagleFolder(baseUrl: string, input: { name: string; parentId?: string }) {
    return http.post<{ created: boolean }>(`/plugins/eagle/folders?baseUrl=${encodeURIComponent(baseUrl)}`, input);
}
