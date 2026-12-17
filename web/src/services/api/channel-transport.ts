import axios from "axios";

import { createClientId } from "@/lib/client-id";
import { assertCurrentUserSession, captureUserSession } from "@/lib/user-scope";
import { channelRequest } from "@/services/api/custom-channel-relay";
import { isSystemProxyBaseUrl } from "@/stores/use-config-store";

export type ChannelScene = "image" | "video" | "audio";

export type ChannelTransportConfig = Parameters<typeof channelRequest>[0] & {
    apiKey?: string;
    baseUrl?: string;
};

export type ChannelCallOptions = {
    signal?: AbortSignal;
    headers?: Record<string, string>;
    timeout?: number;
};

export type ChannelTransport = {
    postJson: <T>(upstreamUrl: string, body: unknown, options?: ChannelCallOptions) => Promise<T>;
    postBlob: (upstreamUrl: string, body: unknown, options?: ChannelCallOptions) => Promise<Blob>;
    postForm: <T>(upstreamUrl: string, body: FormData, options?: ChannelCallOptions) => Promise<T>;
    get: <T>(upstreamUrl: string, options?: ChannelCallOptions) => Promise<T>;
    getBlob: (upstreamUrl: string, options?: ChannelCallOptions) => Promise<Blob>;
    getExternalBlob: (url: string, headers?: Record<string, string>, options?: ChannelCallOptions) => Promise<Blob>;
};

const DEFAULT_CHANNEL_RELAY_TIMEOUT_MS = 300_000;
const DEFAULT_EXTERNAL_BLOB_TIMEOUT_MS = 120_000;

function combineSessionSignal(snapshotSignal: AbortSignal, callerSignal?: AbortSignal) {
    const controller = new AbortController();
    const abort = () => controller.abort();
    snapshotSignal.addEventListener("abort", abort, { once: true });
    callerSignal?.addEventListener("abort", abort, { once: true });
    if (snapshotSignal.aborted || callerSignal?.aborted) abort();
    return {
        signal: controller.signal,
        cleanup: () => {
            snapshotSignal.removeEventListener("abort", abort);
            callerSignal?.removeEventListener("abort", abort);
        },
    };
}

function bindExpectedUserHeader(headers: Record<string, string>, snapshot: { scope: string; userId: string }) {
    const next: Record<string, string> = {};
    let expectedUser: string | undefined;
    for (const [name, value] of Object.entries(headers)) {
        if (name.toLowerCase() === "x-canvas-expected-user") {
            expectedUser = value;
            continue;
        }
        next[name] = value;
    }
    if (expectedUser && expectedUser !== snapshot.scope && expectedUser !== snapshot.userId) {
        throw new DOMException("请求所属账号已变化", "AbortError");
    }
    next["X-Canvas-Expected-User"] = snapshot.userId;
    return next;
}

/**
 * 自定义渠道的唯一 HTTP 边界。image / video / audio 只组协议 payload，不再各自 axios + channelRequest。
 */
export function createChannelTransport(config: ChannelTransportConfig, scene?: ChannelScene): ChannelTransport {
    const sceneHeaders = (contentType?: string, extra?: Record<string, string>) => ({
        ...(config.apiKey ? { Authorization: `Bearer ${config.apiKey}` } : {}),
        ...(contentType ? { "Content-Type": contentType } : {}),
        ...(scene && config.baseUrl && isSystemProxyBaseUrl(config.baseUrl) ? { "X-Canvas-Scene": scene, "X-Idempotency-Key": createClientId() } : {}),
        ...extra,
    });

    const send = async <T>(method: "get" | "post", upstreamUrl: string, body: unknown, options?: ChannelCallOptions & { contentType?: string; responseType?: "blob" }) => {
        const snapshot = captureUserSession();
        const request = channelRequest(config, upstreamUrl, sceneHeaders(options?.contentType, options?.headers));
        const headers = request.credentials === "include" ? bindExpectedUserHeader(request.headers, snapshot) : request.headers;
        const { signal, cleanup } = combineSessionSignal(snapshot.signal, options?.signal);
        try {
            const response = await axios.request<T>({
                method,
                url: request.url,
                data: method === "get" ? undefined : body,
                headers,
                withCredentials: request.credentials === "include",
                signal,
                timeout: options?.timeout ?? DEFAULT_CHANNEL_RELAY_TIMEOUT_MS,
                responseType: options?.responseType,
            });
            assertCurrentUserSession(snapshot);
            return response.data;
        } catch (error) {
            assertCurrentUserSession(snapshot);
            if (axios.isCancel(error) || (axios.isAxiosError(error) && error.code === "ERR_CANCELED")) {
                throw new DOMException("请求已取消", "AbortError");
            }
            throw error;
        } finally {
            cleanup();
        }
    };

    return {
        postJson: (upstreamUrl, body, options) => send("post", upstreamUrl, body, { ...options, contentType: "application/json" }),
        postBlob: (upstreamUrl, body, options) => send("post", upstreamUrl, body, { ...options, contentType: "application/json", responseType: "blob" }),
        postForm: (upstreamUrl, body, options) => send("post", upstreamUrl, body, options),
        get: (upstreamUrl, options) => send("get", upstreamUrl, undefined, options),
        getBlob: (upstreamUrl, options) => send("get", upstreamUrl, undefined, { ...options, responseType: "blob" }),
        getExternalBlob: async (url, headers, options) => {
            const snapshot = captureUserSession();
            const { signal, cleanup } = combineSessionSignal(snapshot.signal, options?.signal);
            try {
                const response = await axios.get<Blob>(url, {
                    headers,
                    responseType: "blob",
                    signal,
                    timeout: options?.timeout ?? DEFAULT_EXTERNAL_BLOB_TIMEOUT_MS,
                });
                assertCurrentUserSession(snapshot);
                return response.data;
            } catch (error) {
                assertCurrentUserSession(snapshot);
                if (axios.isCancel(error) || (axios.isAxiosError(error) && error.code === "ERR_CANCELED")) {
                    throw new DOMException("请求已取消", "AbortError");
                }
                throw error;
            } finally {
                cleanup();
            }
        },
    };
}
