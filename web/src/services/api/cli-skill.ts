import { ApiError, apiBaseURL, http, type BackendEnvelope } from "@/services/api/request";

export type ExternalScope = "read" | "generate" | "assets" | "canvas" | "drama" | "skills";

export const EXTERNAL_SCOPE_OPTIONS: Array<{
    value: ExternalScope;
    label: string;
    description: string;
}> = [
    { value: "read", label: "基础读取 (read)", description: "查看账号状态、积分余额、模型目录和任务进度，查询及下载个人云端文件" },
    { value: "generate", label: "内容生成 (generate)", description: "发起图片、视频、文本、音频生成任务及取消任务" },
    { value: "assets", label: "素材管理 (assets)", description: "上传本地文件或导入远程 URL 到个人资源存储" },
    { value: "canvas", label: "画布与节点 (canvas)", description: "创建/读取画布项目，增删改节点与连线" },
    { value: "drama", label: "短剧项目 (drama)", description: "创建与管理短剧项目、分集、分镜镜头、角色场景设定与启停生产" },
    { value: "skills", label: "技能同步 (skills)", description: "搜索、读取并拉取平台技能库与个人技能包" },
];

export type ExternalAccessToken = {
    id: string;
    name: string;
    tokenPrefix: string;
    scopes: ExternalScope[];
    status: "active" | "revoked" | "expired";
    expiresAt?: string;
    lastUsedAt?: string;
    lastUsedIp?: string;
    revokedAt?: string;
    createdAt: string;
};

export type CreateExternalAccessTokenInput = {
    name: string;
    scopes: ExternalScope[];
    expiresInDays: number;
};

export type CreateExternalAccessTokenResult = {
    token: ExternalAccessToken;
    plainToken: string;
};

export type ExternalCLIWhoAmI = {
    user: {
        id: string;
        username: string;
        displayName: string;
        role: string;
    };
    wallet: {
        enabled: boolean;
        availableMicrocredits: number;
        reservedMicrocredits: number;
        availableCredits: string;
    };
    token?: ExternalAccessToken;
    authMode: "session" | "token";
    brandName: string;
    serverOrigin: string;
    apiBaseUrl: string;
    capabilities: ExternalScope[];
    modelCounts: Record<string, number>;
};

export type ExternalMCPVerifyResult = {
    protocolVersion: string;
    serverName: string;
    serverVersion: string;
    tools: Array<{ name: string; description: string }>;
};

export type ExternalCLIModelPriceTier = {
    id: string;
    selector?: Record<string, string>;
    resolution: string;
    videoSeconds: number;
    billingMode: string;
    priceCurrency: string;
    unitPriceMicrocredits: number;
    priceCredits?: string;
    inputTokenPriceMicrocredits: number;
    inputPriceCredits?: string;
    outputTokenPriceMicrocredits: number;
    outputPriceCredits?: string;
    cachedTokenPriceMicrocredits: number;
    cachedPriceCredits?: string;
    cacheWriteTokenPriceMicrocredits: number;
    cacheWritePriceCredits?: string;
    referenceVideoUnitPriceMicrocredits: number;
    referenceVideoPriceCredits?: string;
    referenceVideoOutputTokenPriceMicrocredits: number;
    referenceVideoOutputPriceCredits?: string;
    imagePricing?: {
        inputPriceMicrocredits: number;
        freeInputImages: number;
        outputTiers: Array<{
            maxPixels: number;
            unitPriceMicrocredits: number;
        }>;
    };
};

export type ExternalCLIModelItem = {
    id: string;
    channelId: string;
    channelName: string;
    modelKey: string;
    displayName: string;
    capability: string;
    description?: string;
    priceLabel?: string;
    pricingMode?: string;
    displayPrice?: number;
    displayPriceCredits?: string;
    referenceVideoBilling?: boolean;
    priceTiers: ExternalCLIModelPriceTier[];
    available: boolean;
};

export type ExternalCLIModelsResponse = {
    total: number;
    counts: Record<string, number>;
    pricingUnit: string;
    pricingScale: number;
    pricingGuidance: string;
    models: ExternalCLIModelItem[];
};

export function listExternalTokens(signal?: AbortSignal) {
    return http.get<{ items: ExternalAccessToken[] }>("/linghua/cli/tokens", { signal });
}

export function createExternalToken(input: CreateExternalAccessTokenInput) {
    return http.post<CreateExternalAccessTokenResult>("/linghua/cli/tokens", input);
}

export function revokeExternalToken(id: string) {
    return http.post<{ token: ExternalAccessToken }>(`/linghua/cli/tokens/${encodeURIComponent(id)}/revoke`);
}

export function deleteExternalToken(id: string) {
    return http.delete<{ deleted: boolean }>(`/linghua/cli/tokens/${encodeURIComponent(id)}`);
}

export function getExternalCLIWhoAmI(signal?: AbortSignal) {
    return http.get<ExternalCLIWhoAmI>("/linghua/cli/whoami", { signal });
}

export function getExternalCLIModels(type?: string, signal?: AbortSignal) {
    return http.get<ExternalCLIModelsResponse>("/linghua/cli/models", {
        params: type ? { type } : undefined,
        signal,
    });
}

const CLI_SKILL_FETCH_TIMEOUT_MS = 15_000;

function fetchSignalWithTimeout(signal?: AbortSignal, timeoutMs = CLI_SKILL_FETCH_TIMEOUT_MS): AbortSignal {
    const timeoutSignal = AbortSignal.timeout(timeoutMs);
    if (!signal) return timeoutSignal;
    if (typeof AbortSignal.any === "function") return AbortSignal.any([signal, timeoutSignal]);
    const controller = new AbortController();
    const abort = () => controller.abort();
    signal.addEventListener("abort", abort, { once: true });
    timeoutSignal.addEventListener("abort", abort, { once: true });
    if (signal.aborted || timeoutSignal.aborted) controller.abort();
    return controller.signal;
}

/**
 * 使用纯 Bearer Token（不携带浏览器 Cookie）真实校验外部接入密钥。
 */
export async function verifyExternalCLIToken(plainToken: string, signal?: AbortSignal): Promise<ExternalCLIWhoAmI> {
    const trimmed = plainToken.trim();
    if (!trimmed) {
        throw new ApiError("请输入以 lhtv_ 开头的接入密钥", { status: 400 });
    }
    const base = apiBaseURL.replace(/\/+$/, "");
    const response = await fetch(`${base}/linghua/cli/whoami`, {
        method: "GET",
        credentials: "omit",
        headers: {
            Authorization: `Bearer ${trimmed}`,
        },
        signal: fetchSignalWithTimeout(signal),
    });
    const text = await response.text();
    let envelope: BackendEnvelope<ExternalCLIWhoAmI> | undefined;
    try {
        envelope = JSON.parse(text) as BackendEnvelope<ExternalCLIWhoAmI>;
    } catch {
        throw new ApiError(`服务端返回非 JSON 响应 (HTTP ${response.status})`, { status: response.status });
    }
    if (!envelope || typeof envelope !== "object" || Array.isArray(envelope)) {
        throw new ApiError(`服务端返回格式异常 (HTTP ${response.status})`, { status: response.status });
    }
    if (!response.ok || envelope.code !== 0) {
        throw new ApiError(envelope.msg || `验证失败 (HTTP ${response.status})`, {
            status: response.status,
            code: envelope.code,
            reason: envelope.reason,
        });
    }
    return envelope.data;
}

/**
 * 使用纯 Bearer Token 向 Streamable HTTP MCP 端点发送 initialize + tools/list，验证 MCP Server 连通性与已解锁工具。
 */
export async function verifyExternalMCPEndpoint(plainToken: string, signal?: AbortSignal): Promise<ExternalMCPVerifyResult> {
    const trimmed = plainToken.trim();
    if (!trimmed) {
        throw new ApiError("请输入以 lhtv_ 开头的接入密钥", { status: 400 });
    }
    const base = apiBaseURL.replace(/\/+$/, "");
    const endpoint = `${base}/linghua/mcp`;
    const headers = {
        Authorization: `Bearer ${trimmed}`,
        "Content-Type": "application/json",
    };

    const initResp = await fetch(endpoint, {
        method: "POST",
        credentials: "omit",
        headers,
        body: JSON.stringify({
            jsonrpc: "2.0",
            id: 1,
            method: "initialize",
            params: { protocolVersion: "2025-03-26", capabilities: {}, clientInfo: { name: "linghua-web-tester", version: "1.0.0" } },
        }),
        signal: fetchSignalWithTimeout(signal),
    });
    const initJson = (await initResp.json().catch(() => null)) as {
        result?: { protocolVersion?: string; serverInfo?: { name?: string; version?: string } };
        error?: { message?: string };
    } | null;
    if (!initResp.ok || !initJson?.result) {
        throw new ApiError(initJson?.error?.message || `MCP initialize 失败 (HTTP ${initResp.status})`, { status: initResp.status });
    }

    const listResp = await fetch(endpoint, {
        method: "POST",
        credentials: "omit",
        headers,
        body: JSON.stringify({ jsonrpc: "2.0", id: 2, method: "tools/list", params: {} }),
        signal: fetchSignalWithTimeout(signal),
    });
    const listJson = (await listResp.json().catch(() => null)) as {
        result?: { tools?: Array<{ name: string; description: string }> };
        error?: { message?: string };
    } | null;
    if (!listResp.ok || !listJson?.result) {
        throw new ApiError(listJson?.error?.message || `MCP tools/list 失败 (HTTP ${listResp.status})`, { status: listResp.status });
    }

    return {
        protocolVersion: initJson.result.protocolVersion || "2025-03-26",
        serverName: initJson.result.serverInfo?.name || "linghua-tv",
        serverVersion: initJson.result.serverInfo?.version || "1.0.0",
        tools: listJson.result.tools || [],
    };
}

export async function fetchSkillMarkdownPreview(signal?: AbortSignal): Promise<string> {
    const base = apiBaseURL.replace(/\/+$/, "");
    const response = await fetch(`${base}/linghua/cli/download/skill.md`, {
        method: "GET",
        credentials: "include",
        signal: fetchSignalWithTimeout(signal),
    });
    if (!response.ok) {
        throw new ApiError(`加载 SKILL.md 失败 (HTTP ${response.status})`, { status: response.status });
    }
    return response.text();
}

export function externalCLIDownloadUrls(origin: string) {
    const configuredBase = String(apiBaseURL || "/api")
        .trim()
        .replace(/\/+$/, "");
    const apiRoot = /^https?:\/\//i.test(configuredBase) ? configuredBase : `${origin.replace(/\/+$/, "")}${configuredBase.startsWith("/") ? configuredBase : `/${configuredBase}`}`;
    return {
        mcpEndpoint: `${apiRoot}/linghua/mcp`,
        installSh: `${apiRoot}/linghua/cli/download/install.sh`,
        installPs1: `${apiRoot}/linghua/cli/download/install.ps1`,
        cliMjs: `${apiRoot}/linghua/cli/download/cli.mjs`,
        skillMd: `${apiRoot}/linghua/cli/download/skill.md`,
        skillMdDownload: `${apiRoot}/linghua/cli/download/skill.md?download=1`,
        apiMd: `${apiRoot}/linghua/cli/download/api.md`,
        skillBundleZip: `${apiRoot}/linghua/cli/download/skill-bundle.zip`,
    };
}
