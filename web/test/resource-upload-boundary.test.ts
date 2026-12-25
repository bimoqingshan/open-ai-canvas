import { describe, expect, test } from "bun:test";
import axios from "axios";

import { resourceAccessLocalForage } from "@/lib/localforage-storage";
import { apiClient } from "@/services/api/request";
import { clearResourceAccessCache, getResourceAccess, importResourceFromUrl, isResourceUrl, playbackVariantUrl, resourceFileUrl, ResourceUploadError, uploadResourceFile } from "@/services/api/resources";

type AdapterResult = { status: number; body: unknown };

// 直传失败的分类是这条边界的全部价值：permanent 决定调用方是当场报错还是退回本机等待重传。
async function uploadWith(result: AdapterResult | Error) {
    const previous = apiClient.defaults.adapter;
    apiClient.defaults.adapter = async (config) => {
        if (result instanceof Error) throw result;
        if (result.status >= 400) {
            throw new axios.AxiosError(`Request failed with status code ${result.status}`, "ERR_BAD_REQUEST", config, undefined, {
                data: result.body,
                status: result.status,
                statusText: "Error",
                headers: {},
                config,
            });
        }
        return { data: result.body, status: result.status, statusText: "OK", headers: {}, config };
    };
    try {
        return await uploadResourceFile(new Blob(["x"], { type: "image/png" }), "image", { fileName: "x.png" });
    } finally {
        apiClient.defaults.adapter = previous;
    }
}

async function uploadFailure(result: AdapterResult | Error) {
    try {
        await uploadWith(result);
    } catch (error) {
        return error;
    }
    throw new Error("上传本应失败");
}

describe("资源直传失败分类", () => {
    test("鉴权、越权与体积超限属于重试不会自愈的永久失败", async () => {
        for (const status of [400, 401, 403, 404, 413, 415]) {
            const error = await uploadFailure({ status, body: { code: status, data: null, msg: "" } });
            expect(error).toBeInstanceOf(ResourceUploadError);
            expect((error as ResourceUploadError).permanent).toBe(true);
            expect((error as ResourceUploadError).status).toBe(status);
        }
    });

    test("限流与服务端故障属于瞬时失败，允许退回本机后重传", async () => {
        for (const status of [429, 500, 502, 503]) {
            const error = await uploadFailure({ status, body: { code: status, data: null, msg: "" } });
            expect(error).toBeInstanceOf(ResourceUploadError);
            expect((error as ResourceUploadError).permanent).toBe(false);
        }
    });

    test("断网等非 HTTP 失败按瞬时处理", async () => {
        const error = await uploadFailure(new Error("Network Error"));
        expect(error).toBeInstanceOf(ResourceUploadError);
        expect((error as ResourceUploadError).permanent).toBe(false);
    });

    test("保留后端可读文案，并把 multipart 超限翻译成中文", async () => {
        const quota = await uploadFailure({ status: 403, body: { code: 403, data: null, msg: "存储配额不足" } });
        expect((quota as ResourceUploadError).message).toBe("存储配额不足");

        const oversize = await uploadFailure({ status: 400, body: { code: 400, data: null, msg: "http: request body too large" } });
        expect((oversize as ResourceUploadError).message).toContain("文件过大");
        expect((oversize as ResourceUploadError).permanent).toBe(true);
    });

    test("成功响应仍返回后端资源本身", async () => {
        const resource = await uploadWith({
            status: 200,
            body: { code: 0, msg: "", data: { resource: { id: "res-1", kind: "image", status: "ready", publicUrl: "", size: 1 } } },
        });
        expect(resource.id).toBe("res-1");
    });

    test("isResourceUrl 同时匹配个人与团队工作区路径，playbackVariantUrl 复用 resourceFileUrl", () => {
        expect(isResourceUrl("/api/resources/abc123/file")).toBe(true);
        expect(isResourceUrl("/api/resources/abc123/file?variant=playback")).toBe(true);
        expect(isResourceUrl("/api/teams/team-9/workspace/resources/abc123/file")).toBe(true);
        expect(isResourceUrl("/api/teams/team-9/workspace/resources/abc123/file?variant=thumbnail")).toBe(true);
        expect(isResourceUrl("/api/resources//file")).toBe(false);
        expect(isResourceUrl("https://evil.example/api/resources/abc123/file")).toBe(false);
        expect(playbackVariantUrl("res-42")).toBe(`${resourceFileUrl("res-42")}?variant=playback`);
    });

    test("importResourceFromUrl 校验并透传 expectedUserId 与 signal", async () => {
        const previous = apiClient.defaults.adapter;
        let capturedHeaders: Record<string, unknown> | undefined;
        apiClient.defaults.adapter = async (config) => {
            capturedHeaders = config.headers as Record<string, unknown>;
            return {
                data: { code: 0, msg: "", data: { resource: { id: "imp-1", kind: "image", status: "ready", publicUrl: "", size: 10 } } },
                status: 200,
                statusText: "OK",
                headers: {},
                config,
            };
        };
        try {
            await expect(importResourceFromUrl("https://cdn.example/a.png", "image", { expectedUserId: "other-user" })).rejects.toMatchObject({ name: "AbortError" });
            const resource = await importResourceFromUrl("https://cdn.example/a.png", "image", { expectedUserId: "guest", idempotencyKey: "idem-1" });
            expect(resource.id).toBe("imp-1");
            expect(capturedHeaders?.["X-Canvas-Expected-User"]).toBe("guest");
            expect(capturedHeaders?.["X-Idempotency-Key"]).toBe("idem-1");
        } finally {
            apiClient.defaults.adapter = previous;
            clearResourceAccessCache();
        }
    });

    test("server-chunks 单片瞬时失败时先片内退避重试，不立即中止整个会话", async () => {
        const previous = apiClient.defaults.adapter;
        const size = 3 * 1024 * 1024;
        let chunkAttempts = 0;
        let aborts = 0;
        apiClient.defaults.adapter = async (config) => {
            if (config.method === "delete" && config.url?.includes("/resources/uploads/")) {
                aborts += 1;
                return { data: { code: 0, msg: "", data: {} }, status: 200, statusText: "OK", headers: {}, config };
            }
            if (config.url === "/resources/uploads") {
                return { data: { code: 0, msg: "", data: { uploadId: "up-retry", mode: "server-chunks", chunkSize: size, chunkCount: 1 } }, status: 200, statusText: "OK", headers: {}, config };
            }
            if (config.url?.includes("/chunks/0")) {
                chunkAttempts += 1;
                if (chunkAttempts === 1) {
                    throw new axios.AxiosError("Request failed with status code 503", "ERR_BAD_RESPONSE", config, undefined, {
                        data: { code: 503, msg: "busy" },
                        status: 503,
                        statusText: "Service Unavailable",
                        headers: {},
                        config,
                    });
                }
                return { data: { code: 0, msg: "", data: { index: 0 } }, status: 200, statusText: "OK", headers: {}, config };
            }
            if (config.url?.endsWith("/complete")) {
                return { data: { code: 0, msg: "", data: { resource: { id: "chunk-ok", kind: "video", status: "ready", publicUrl: "", size } } }, status: 200, statusText: "OK", headers: {}, config };
            }
            throw new Error(`Unexpected request: ${config.method} ${config.url}`);
        };
        try {
            const resource = await uploadResourceFile(new Blob([new Uint8Array(size)]), "video", { fileName: "clip.mp4" });
            expect(resource.id).toBe("chunk-ok");
            expect(chunkAttempts).toBe(2);
            expect(aborts).toBe(0);
        } finally {
            apiClient.defaults.adapter = previous;
        }
    });

    test("direct-s3 探测超时或已传部分字节后断网触发回落 server-chunks，multipart /complete 按片数放大超时", async () => {
        const previousAdapter = apiClient.defaults.adapter;
        const originalXHR = globalThis.XMLHttpRequest;
        const size = 3 * 1024 * 1024;
        const requestedModes: boolean[] = [];
        let completeTimeoutSeen = 0;

        class FakeTimeoutXHR {
            timeout = 0;
            status = 0;
            upload: { onprogress?: (event: { lengthComputable: boolean; loaded: number }) => void } = {};
            onload: (() => void) | null = null;
            onerror: (() => void) | null = null;
            ontimeout: (() => void) | null = null;
            onabort: (() => void) | null = null;
            open() {}
            setRequestHeader() {}
            getResponseHeader() {
                return "";
            }
            abort() {
                this.onabort?.();
            }
            send() {
                queueMicrotask(() => {
                    this.upload.onprogress?.({ lengthComputable: true, loaded: 1024 });
                    this.ontimeout?.();
                });
            }
        }
        Object.defineProperty(globalThis, "XMLHttpRequest", { configurable: true, writable: true, value: FakeTimeoutXHR });
        apiClient.defaults.adapter = async (config) => {
            if (config.method === "delete") {
                return { data: { code: 0, msg: "", data: {} }, status: 200, statusText: "OK", headers: {}, config };
            }
            if (config.url === "/resources/uploads") {
                const body = JSON.parse(String(config.data)) as { directPreferred?: boolean };
                requestedModes.push(Boolean(body.directPreferred));
                if (body.directPreferred) {
                    return {
                        data: {
                            code: 0,
                            msg: "",
                            data: {
                                uploadId: "up-direct",
                                mode: "direct-s3",
                                chunkSize: size,
                                chunkCount: 1,
                                direct: { multipart: false, partSize: size, partCount: 1, concurrency: 1, putUrl: "https://s3.example/put" },
                            },
                        },
                        status: 200,
                        statusText: "OK",
                        headers: {},
                        config,
                    };
                }
                return { data: { code: 0, msg: "", data: { uploadId: "up-fallback", mode: "server-chunks", chunkSize: size, chunkCount: 1 } }, status: 200, statusText: "OK", headers: {}, config };
            }
            if (config.url?.includes("/chunks/0")) {
                return { data: { code: 0, msg: "", data: { index: 0 } }, status: 200, statusText: "OK", headers: {}, config };
            }
            if (config.url?.endsWith("/complete")) {
                return { data: { code: 0, msg: "", data: { resource: { id: "fallback-ok", kind: "video", status: "ready", publicUrl: "", size } } }, status: 200, statusText: "OK", headers: {}, config };
            }
            throw new Error(`Unexpected request: ${config.method} ${config.url}`);
        };
        try {
            const fallbackRes = await uploadResourceFile(new Blob([new Uint8Array(size)]), "video", { fileName: "fallback.mp4" });
            expect(fallbackRes.id).toBe("fallback-ok");
            expect(requestedModes).toEqual([true, false]);

            class FakeSuccessXHR extends FakeTimeoutXHR {
                override getResponseHeader() {
                    return '"etag-part"';
                }
                override send() {
                    queueMicrotask(() => {
                        this.status = 200;
                        this.onload?.();
                    });
                }
            }
            Object.defineProperty(globalThis, "XMLHttpRequest", { configurable: true, writable: true, value: FakeSuccessXHR });
            const partCount = 60;
            apiClient.defaults.adapter = async (config) => {
                if (config.url === "/resources/uploads") {
                    return {
                        data: {
                            code: 0,
                            msg: "",
                            data: {
                                uploadId: "up-mp",
                                mode: "direct-s3",
                                chunkSize: 64 * 1024,
                                chunkCount: partCount,
                                direct: {
                                    multipart: true,
                                    partSize: 64 * 1024,
                                    partCount,
                                    concurrency: 4,
                                    partUrls: Array.from({ length: partCount }, (_, i) => `https://s3.example/part-${i}`),
                                },
                            },
                        },
                        status: 200,
                        statusText: "OK",
                        headers: {},
                        config,
                    };
                }
                if (config.url?.endsWith("/complete")) {
                    completeTimeoutSeen = Number(config.timeout || 0);
                    return { data: { code: 0, msg: "", data: { resource: { id: "mp-ok", kind: "video", status: "ready", publicUrl: "", size } } }, status: 200, statusText: "OK", headers: {}, config };
                }
                throw new Error(`Unexpected request: ${config.method} ${config.url}`);
            };
            const mpRes = await uploadResourceFile(new Blob([new Uint8Array(size)]), "video", { fileName: "mp.mp4" });
            expect(mpRes.id).toBe("mp-ok");
            expect(completeTimeoutSeen).toBe(180_000);
        } finally {
            Object.defineProperty(globalThis, "XMLHttpRequest", { configurable: true, writable: true, value: originalXHR });
            apiClient.defaults.adapter = previousAdapter;
        }
    });

    test("getResourceAccess({ forceRefresh: true }) 不合并到进行中的非强制 IndexedDB 读取，且跳过持久化缓存", async () => {
        clearResourceAccessCache();
        const previousAdapter = apiClient.defaults.adapter;
        const originalWindow = Object.getOwnPropertyDescriptor(globalThis, "window");
        const originalGet = resourceAccessLocalForage.getItem;
        const originalSet = resourceAccessLocalForage.setItem;
        const originalRemove = resourceAccessLocalForage.removeItem;
        const originalKeys = resourceAccessLocalForage.keys;
        const storage = new Map<string, string>();
        Object.defineProperty(globalThis, "window", {
            configurable: true,
            value: {
                localStorage: {
                    getItem: (key: string) => storage.get(key) ?? null,
                    setItem: (key: string, value: string) => void storage.set(key, value),
                    removeItem: (key: string) => void storage.delete(key),
                },
            },
        });
        let releasePersistedRead!: (raw: string) => void;
        let persistedGetCalls = 0;
        let networkCalls = 0;
        const staleEntry = JSON.stringify({
            value: {
                resourceId: "res-force",
                requestedVariant: "original",
                actualVariant: "original",
                url: "https://cdn.example/stale.png",
                delivery: "cdn",
                issuedAt: new Date().toISOString(),
                refreshAt: new Date(Date.now() + 60_000).toISOString(),
                revision: "1",
            },
            expiresAt: Date.now() + 60_000,
        });
        resourceAccessLocalForage.getItem = (async () => {
            persistedGetCalls += 1;
            return await new Promise<string>((resolve) => {
                releasePersistedRead = resolve;
            });
        }) as typeof resourceAccessLocalForage.getItem;
        resourceAccessLocalForage.setItem = (async (_k: string, v: unknown) => v) as typeof resourceAccessLocalForage.setItem;
        resourceAccessLocalForage.removeItem = async () => {};
        resourceAccessLocalForage.keys = async () => [];
        apiClient.defaults.adapter = async (config) => {
            networkCalls += 1;
            return {
                data: {
                    code: 0,
                    msg: "",
                    data: {
                        items: [
                            {
                                resourceId: "res-force",
                                access: {
                                    resourceId: "res-force",
                                    requestedVariant: "original",
                                    actualVariant: "original",
                                    url: "https://cdn.example/fresh.png",
                                    delivery: "cdn",
                                    issuedAt: new Date().toISOString(),
                                    refreshAt: new Date(Date.now() + 60_000).toISOString(),
                                    revision: "2",
                                },
                            },
                        ],
                    },
                },
                status: 200,
                statusText: "OK",
                headers: {},
                config,
            };
        };
        try {
            const normalPromise = getResourceAccess("resource:res-force", "display", "original");
            await new Promise((resolve) => setTimeout(resolve, 0));
            const forcedPromise = getResourceAccess("resource:res-force", "display", "original", "", { forceRefresh: true });
            const forced = await forcedPromise;
            expect(forced.url).toBe("https://cdn.example/fresh.png");
            expect(networkCalls).toBe(1);
            expect(persistedGetCalls).toBe(1);

            releasePersistedRead(staleEntry);
            const normal = await normalPromise;
            expect(normal.url).toBe("https://cdn.example/fresh.png");
        } finally {
            resourceAccessLocalForage.getItem = originalGet;
            resourceAccessLocalForage.setItem = originalSet;
            resourceAccessLocalForage.removeItem = originalRemove;
            resourceAccessLocalForage.keys = originalKeys;
            if (originalWindow) Object.defineProperty(globalThis, "window", originalWindow);
            else Reflect.deleteProperty(globalThis, "window");
            apiClient.defaults.adapter = previousAdapter;
            clearResourceAccessCache();
        }
    });

    test("getResourceAccess 透传 AbortSignal：唯一等待者取消时不出队发网，多等待者只取消其一不影响另一方", async () => {
        clearResourceAccessCache();
        const previousAdapter = apiClient.defaults.adapter;
        const originalGet = resourceAccessLocalForage.getItem;
        const originalSet = resourceAccessLocalForage.setItem;
        resourceAccessLocalForage.getItem = async () => null;
        resourceAccessLocalForage.setItem = async (key, value) => value;
        const requestedIds: string[] = [];
        apiClient.defaults.adapter = async (config) => {
            const payload = JSON.parse(String(config.data || "[]")) as Array<{ resourceId: string }>;
            const ids = (Array.isArray(payload) ? payload : []).map((item) => item.resourceId);
            requestedIds.push(...ids);
            return {
                data: {
                    code: 0,
                    msg: "",
                    data: {
                        items: ids.map((id) => ({
                            resourceId: id,
                            access: {
                                resourceId: id,
                                requestedVariant: "original",
                                actualVariant: "original",
                                url: `https://cdn.example/${id}.png`,
                                delivery: "cdn",
                                issuedAt: new Date().toISOString(),
                                expiresAt: new Date(Date.now() + 60_000).toISOString(),
                                refreshAt: new Date(Date.now() + 30_000).toISOString(),
                                revision: "v1",
                            },
                        })),
                    },
                },
                status: 200,
                statusText: "OK",
                headers: {},
                config,
            };
        };
        try {
            const solo = new AbortController();
            const soloPromise = getResourceAccess("resource:res-solo", "display", "original", "", { signal: solo.signal });
            solo.abort();
            await expect(soloPromise).rejects.toThrow();

            const first = new AbortController();
            const second = new AbortController();
            const p1 = getResourceAccess("resource:res-shared", "display", "original", "", { signal: first.signal });
            const p2 = getResourceAccess("resource:res-shared", "display", "original", "", { signal: second.signal });
            first.abort();
            await expect(p1).rejects.toThrow();
            const resolved = await p2;
            expect(resolved.url).toBe("https://cdn.example/res-shared.png");
            await new Promise((resolve) => setTimeout(resolve, 30));
            expect(requestedIds).toEqual(["res-shared"]);
        } finally {
            resourceAccessLocalForage.getItem = originalGet;
            resourceAccessLocalForage.setItem = originalSet;
            apiClient.defaults.adapter = previousAdapter;
            clearResourceAccessCache();
        }
    });

    test("POST /resources/uploads 返回 429 时不自动重试，直传降级期间触发 429 会中止待清理会话", async () => {
        const previousAdapter = apiClient.defaults.adapter;
        const originalXHR = globalThis.XMLHttpRequest;
        const size = 3 * 1024 * 1024;
        let postCalls = 0;
        const abortedIds: string[] = [];

        apiClient.defaults.adapter = async (config) => {
            if (config.method === "delete" && config.url?.includes("/resources/uploads/")) {
                abortedIds.push(config.url.split("/").pop() || "");
                return { data: { code: 0, msg: "", data: {} }, status: 200, statusText: "OK", headers: {}, config };
            }
            if (config.url === "/resources/uploads") {
                postCalls += 1;
                throw new axios.AxiosError("Request failed with status code 429", "ERR_BAD_REQUEST", config, undefined, {
                    data: { code: 42901, msg: "请求次数已达上限，请在 85327 秒后重试", reason: "rate_limited" },
                    status: 429,
                    statusText: "Too Many Requests",
                    headers: {},
                    config,
                });
            }
            throw new Error(`Unexpected request: ${config.method} ${config.url}`);
        };
        try {
            let caught: unknown;
            try {
                await uploadResourceFile(new Blob([new Uint8Array(size)]), "video", {
                    fileName: "work.mp4",
                    purpose: "community_work_video",
                    canvasProjectId: "canvas-1",
                });
            } catch (error) {
                caught = error;
            }
            expect(caught).toBeInstanceOf(ResourceUploadError);
            expect((caught as ResourceUploadError).status).toBe(429);
            expect((caught as ResourceUploadError).permanent).toBe(false);
            expect(postCalls).toBe(1);

            postCalls = 0;
            class FakeTimeoutXHR {
                timeout = 0;
                status = 0;
                upload: { onprogress?: (event: { lengthComputable: boolean; loaded: number }) => void } = {};
                onload: (() => void) | null = null;
                onerror: (() => void) | null = null;
                ontimeout: (() => void) | null = null;
                onabort: (() => void) | null = null;
                open() {}
                setRequestHeader() {}
                getResponseHeader() {
                    return "";
                }
                abort() {
                    this.onabort?.();
                }
                send() {
                    queueMicrotask(() => {
                        this.ontimeout?.();
                    });
                }
            }
            Object.defineProperty(globalThis, "XMLHttpRequest", { configurable: true, writable: true, value: FakeTimeoutXHR });
            apiClient.defaults.adapter = async (config) => {
                if (config.method === "delete" && config.url?.includes("/resources/uploads/")) {
                    abortedIds.push(config.url.split("/").pop() || "");
                    return { data: { code: 0, msg: "", data: {} }, status: 200, statusText: "OK", headers: {}, config };
                }
                if (config.url === "/resources/uploads") {
                    postCalls += 1;
                    const body = JSON.parse(String(config.data)) as { directPreferred?: boolean };
                    if (body.directPreferred) {
                        return {
                            data: {
                                code: 0,
                                msg: "",
                                data: {
                                    uploadId: "up-direct-429",
                                    mode: "direct-s3",
                                    chunkSize: size,
                                    chunkCount: 1,
                                    direct: { multipart: false, partSize: size, partCount: 1, concurrency: 1, putUrl: "https://s3.example/put" },
                                },
                            },
                            status: 200,
                            statusText: "OK",
                            headers: {},
                            config,
                        };
                    }
                    throw new axios.AxiosError("Request failed with status code 429", "ERR_BAD_REQUEST", config, undefined, {
                        data: { code: 429, msg: "同时进行中的上传过多，请稍后重试", reason: "rate_limited" },
                        status: 429,
                        statusText: "Too Many Requests",
                        headers: {},
                        config,
                    });
                }
                throw new Error(`Unexpected request: ${config.method} ${config.url}`);
            };
            let fallbackCaught: unknown;
            try {
                await uploadResourceFile(new Blob([new Uint8Array(size)]), "video", {
                    fileName: "work-fallback.mp4",
                    purpose: "community_work_video",
                    canvasProjectId: "canvas-1",
                });
            } catch (error) {
                fallbackCaught = error;
            }
            expect(fallbackCaught).toBeInstanceOf(ResourceUploadError);
            expect((fallbackCaught as ResourceUploadError).status).toBe(429);
            expect((fallbackCaught as ResourceUploadError).permanent).toBe(false);
            expect(postCalls).toBe(2);
            expect(abortedIds).toEqual(["up-direct-429"]);
        } finally {
            Object.defineProperty(globalThis, "XMLHttpRequest", { configurable: true, writable: true, value: originalXHR });
            apiClient.defaults.adapter = previousAdapter;
        }
    });
});
