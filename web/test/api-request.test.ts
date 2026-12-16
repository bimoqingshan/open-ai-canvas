import { describe, expect, test } from "bun:test";
import axios from "axios";

import { ApiError, apiClient, compactApiParams, DEFAULT_API_TIMEOUT_MS, http, request, serializeApiParams } from "../src/services/api/request";
import { channelRequest } from "../src/services/api/custom-channel-relay";
import { createChannelTransport } from "../src/services/api/channel-transport";
import { verifyExternalCLIToken } from "../src/services/api/cli-skill";

describe("backend API request error semantics", () => {
    test("unwraps a successful backend envelope", async () => {
        await expect(request(Promise.resolve({ data: { code: 0, data: { id: "task-1" }, msg: "ok" }, status: 200 }))).resolves.toEqual({ id: "task-1" });
    });

    test("preserves business code and reason from a non-zero envelope", async () => {
        const thrown = await request(Promise.resolve({ data: { code: 40901, data: null, msg: "任务状态已变化", reason: "conflict" }, status: 200 })).catch((error) => error);

        expect(thrown).toBeInstanceOf(ApiError);
        expect(thrown).toMatchObject({ name: "ApiError", status: 200, code: 40901, reason: "conflict", message: "任务状态已变化", retryable: false });
    });

    test("preserves HTTP status, backend code and retryability", async () => {
        const axiosError = {
            isAxiosError: true,
            message: "Request failed with status code 429",
            response: {
                status: 429,
                data: { code: 42901, data: null, msg: "请求过于频繁，请稍后重试", reason: "rate_limited" },
                headers: { "retry-after": "60" },
            },
        };
        const thrown = await request(Promise.reject(axiosError)).catch((error) => error);

        expect(thrown).toBeInstanceOf(ApiError);
        expect(thrown).toMatchObject({ status: 429, code: 42901, reason: "rate_limited", message: "请求过于频繁，请稍后重试", retryable: true, retryAfterMs: 60_000 });
        expect(thrown.cause).toBe(axiosError);
    });

    test("replaces a bare proxy 502 with a user-facing retry message", async () => {
        const axiosError = {
            isAxiosError: true,
            message: "Request failed with status code 502",
            response: { status: 502, data: "Bad Gateway", headers: {} },
        };
        const thrown = await request(Promise.reject(axiosError)).catch((error) => error);

        expect(thrown).toBeInstanceOf(ApiError);
        expect(thrown).toMatchObject({ status: 502, message: "后端服务暂时不可用，请稍后重试", retryable: true });
    });

    test("marks transport failures without an HTTP response as retryable", async () => {
        const axiosError = {
            isAxiosError: true,
            code: "ERR_NETWORK",
            message: "Network Error",
        };
        const thrown = await request(Promise.reject(axiosError)).catch((error) => error);

        expect(thrown).toBeInstanceOf(ApiError);
        expect(thrown).toMatchObject({ message: "Network Error", retryable: true });
        expect(thrown.cause).toBe(axiosError);
    });

    test("http.get unwraps the same backend envelope", async () => {
        const original = apiClient.request;
        apiClient.request = (async () => ({
            data: { code: 0, data: { id: "via-http" }, msg: "ok" },
            status: 200,
            headers: {},
        })) as typeof apiClient.request;
        try {
            await expect(http.get<{ id: string }>("/probe")).resolves.toEqual({ id: "via-http" });
        } finally {
            apiClient.request = original;
        }
    });

    test("http.get preserves a non-zero envelope as ApiError", async () => {
        const original = apiClient.request;
        apiClient.request = (async () => ({
            data: { code: 40901, data: null, msg: "任务状态已变化" },
            status: 200,
            headers: {},
        })) as typeof apiClient.request;
        try {
            const thrown = await http.get("/probe").catch((error) => error);
            expect(thrown).toBeInstanceOf(ApiError);
            expect(thrown).toMatchObject({ status: 200, code: 40901, message: "任务状态已变化" });
        } finally {
            apiClient.request = original;
        }
    });

    test("quota exceeded is not retryable", async () => {
        const thrown = await request(
            Promise.resolve({
                data: { code: 40301, data: null, msg: "账号素材数量已达到 100 个上限", reason: "quota_exceeded" },
                status: 403,
            }),
        ).catch((error) => error);

        expect(thrown).toBeInstanceOf(ApiError);
        expect(thrown).toMatchObject({ status: 403, code: 40301, reason: "quota_exceeded", retryable: false });
    });

    test("converts Axios cancellation to AbortError", async () => {
        const thrown = await request(Promise.reject({ __CANCEL__: true, code: "ERR_CANCELED" })).catch((error) => error);

        expect(thrown).toMatchObject({ name: "AbortError", message: "请求已取消" });
    });

    test("throws structured ApiError when response body is null or non-object", async () => {
        for (const body of [null, "<html>502</html>", [1, 2]]) {
            const thrown = await request(Promise.resolve({ data: body as never, status: 502 })).catch((error) => error);
            expect(thrown).toBeInstanceOf(ApiError);
            expect(thrown).toMatchObject({ status: 502, reason: "invalid_response", retryable: true });
        }
    });

    test("sets a sane default timeout on apiClient", () => {
        expect(apiClient.defaults.timeout).toBe(DEFAULT_API_TIMEOUT_MS);
        expect(DEFAULT_API_TIMEOUT_MS).toBe(60_000);
    });
});

describe("custom channel relay, transport and cli-skill guards", () => {
    test("channelRequest omits Authorization instead of sending Bearer undefined when API key is missing or blank", () => {
        const blank = channelRequest({ baseUrl: "https://api.example.com/v1", apiKey: "   ", apiFormat: "openai" }, "https://api.example.com/v1/images/generations");
        expect(blank.headers.authorization).toBeUndefined();
        expect(blank.headers.Authorization).toBeUndefined();

        const missing = channelRequest({ baseUrl: "https://api.example.com/v1", apiKey: undefined as unknown as string, apiFormat: "openai" }, "https://api.example.com/v1/images/generations");
        expect(missing.headers.authorization).toBeUndefined();
        expect(missing.headers.Authorization).toBeUndefined();

        const valid = channelRequest({ baseUrl: "https://api.example.com/v1", apiKey: "  sk-test  ", apiFormat: "openai" }, "https://api.example.com/v1/images/generations");
        expect(valid.headers.authorization).toBe("Bearer sk-test");
    });

    test("createChannelTransport binds expected user header and sane default timeouts", async () => {
        const originalRequest = axios.request;
        const originalGet = axios.get;
        const relayCalls: Array<{ headers?: Record<string, string>; timeout?: number; signal?: AbortSignal }> = [];
        const externalCalls: Array<{ headers?: Record<string, string>; timeout?: number; signal?: AbortSignal }> = [];
        axios.request = (async (config: { headers?: Record<string, string>; timeout?: number; signal?: AbortSignal }) => {
            relayCalls.push({ headers: config.headers, timeout: config.timeout, signal: config.signal });
            return { data: { ok: true } };
        }) as typeof axios.request;
        axios.get = (async (_url: string, config?: { headers?: Record<string, string>; timeout?: number; signal?: AbortSignal }) => {
            externalCalls.push({ headers: config?.headers, timeout: config?.timeout, signal: config?.signal });
            return { data: new Blob(["ok"]) };
        }) as typeof axios.get;
        try {
            const transport = createChannelTransport({ baseUrl: "https://api.example.com/v1", apiKey: "sk-test", apiFormat: "openai" }, "image");
            await transport.postJson("https://api.example.com/v1/images/generations", { prompt: "hi" });
            await transport.getExternalBlob("https://cdn.example.com/out.png");

            expect(relayCalls).toHaveLength(1);
            expect(relayCalls[0].headers?.["X-Canvas-Expected-User"]).toBeTruthy();
            expect(relayCalls[0].timeout).toBe(300_000);
            expect(relayCalls[0].signal).toBeInstanceOf(AbortSignal);

            expect(externalCalls).toHaveLength(1);
            expect(externalCalls[0].headers?.["X-Canvas-Expected-User"]).toBeUndefined();
            expect(externalCalls[0].timeout).toBe(120_000);
            expect(externalCalls[0].signal).toBeInstanceOf(AbortSignal);
        } finally {
            axios.request = originalRequest;
            axios.get = originalGet;
        }
    });

    test("verifyExternalCLIToken rejects non-object JSON envelopes with structured ApiError and passes timeout signal", async () => {
        const originalFetch = globalThis.fetch;
        let receivedSignal: AbortSignal | null | undefined;
        globalThis.fetch = (async (_input: RequestInfo | URL, init?: RequestInit) => {
            receivedSignal = init?.signal;
            return new Response("null", { status: 200, headers: { "Content-Type": "application/json" } });
        }) as typeof globalThis.fetch;
        try {
            const thrown = await verifyExternalCLIToken("lhtv_test_token").catch((error) => error);
            expect(thrown).toBeInstanceOf(ApiError);
            expect((thrown as ApiError).status).toBe(200);
            expect(receivedSignal).toBeInstanceOf(AbortSignal);
        } finally {
            globalThis.fetch = originalFetch;
        }
    });
});

describe("backend API list query params", () => {
    test("serializes pagination filters as camelCase pageSize keys", () => {
        const query = serializeApiParams(
            compactApiParams({
                page: 2,
                pageSize: 40,
                projectId: "project-1",
                folderId: "folder-1",
                mediaType: "image",
                unitId: "unit-1",
                q: "夜戏",
            }),
        );

        expect(query.get("page")).toBe("2");
        expect(query.get("pageSize")).toBe("40");
        expect(query.get("projectId")).toBe("project-1");
        expect(query.get("folderId")).toBe("folder-1");
        expect(query.get("mediaType")).toBe("image");
        expect(query.get("unitId")).toBe("unit-1");
        expect(query.get("q")).toBe("夜戏");
        expect(query.has("page_size")).toBe(false);
        expect(query.has("project_id")).toBe(false);
        expect(query.has("folder_id")).toBe(false);
        expect(query.has("limit")).toBe(false);
    });
});
