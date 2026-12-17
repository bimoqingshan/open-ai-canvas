import { assertCurrentUserSession, captureUserSession, type UserSessionSnapshot } from "@/lib/user-scope";
import { channelRequest, type ChannelRequest } from "@/services/api/custom-channel-relay";
import type { ChatCompletionPayload, ChatCompletionStreamState, GeminiPayload, GeminiStreamState, RequestOptions, ResponseApiPayload, ResponseStreamState, ToolResponseResult } from "@/services/api/image-contracts";
import type { AiConfig } from "@/stores/use-config-store";
import {
    consumeChatCompletionStreamText,
    consumeGeminiStreamText,
    consumeResponseStreamText,
    parseChatCompletionPayload,
    parseGeminiToolResponse,
    parseToolResponse,
    readFetchError,
    readJsonPayload,
    validateResponsePayload,
} from "@/services/api/image-response";
import { aiApiUrl, aiHeaders, geminiApiUrl, geminiHeaders } from "@/services/api/image-transport";

const STREAM_HEADER_TIMEOUT_MS = 60_000;
const STREAM_INACTIVITY_TIMEOUT_MS = 60_000;

async function fetchSessionStream(request: ChannelRequest, body: string, callerSignal?: AbortSignal) {
    const session = captureUserSession();
    const requestController = new AbortController();
    const combinedCallerSignal = callerSignal ? AbortSignal.any([session.signal, callerSignal]) : session.signal;
    const forwardAbort = () => requestController.abort();
    if (combinedCallerSignal.aborted) {
        requestController.abort();
    } else {
        combinedCallerSignal.addEventListener("abort", forwardAbort, { once: true });
    }
    let headerTimedOut = false;
    const headerTimer = setTimeout(() => {
        headerTimedOut = true;
        requestController.abort();
    }, STREAM_HEADER_TIMEOUT_MS);
    const headers = request.credentials === "include" ? { ...request.headers, "X-Canvas-Expected-User": session.userId } : request.headers;
    try {
        const response = await fetch(request.url, {
            method: "POST",
            headers,
            body,
            signal: requestController.signal,
            credentials: request.credentials,
        });
        clearTimeout(headerTimer);
        assertCurrentUserSession(session);
        return {
            response,
            session,
            signal: requestController.signal,
            abortRequest: () => requestController.abort(),
            cleanup: () => combinedCallerSignal.removeEventListener("abort", forwardAbort),
        };
    } catch (error) {
        clearTimeout(headerTimer);
        combinedCallerSignal.removeEventListener("abort", forwardAbort);
        if (headerTimedOut && !combinedCallerSignal.aborted) {
            throw new Error("等待流式响应头超时，连接已中断");
        }
        throw error;
    }
}

async function readSessionTextStream(body: ReadableStream<Uint8Array>, signal: AbortSignal, session: UserSessionSnapshot, onChunk: (chunk: string, final: boolean) => void, abortRequest?: () => void) {
    const reader = body.getReader();
    const decoder = new TextDecoder();
    let timedOut = false;
    let inactivityTimer: ReturnType<typeof setTimeout> | undefined;
    const cancelReader = () => {
        void reader.cancel().catch(() => undefined);
    };
    const resetInactivityTimer = () => {
        if (inactivityTimer !== undefined) clearTimeout(inactivityTimer);
        inactivityTimer = setTimeout(() => {
            timedOut = true;
            abortRequest?.();
            cancelReader();
        }, STREAM_INACTIVITY_TIMEOUT_MS);
    };
    signal.addEventListener("abort", cancelReader, { once: true });
    try {
        if (signal.aborted) {
            if (timedOut) throw new Error("流式响应长时间无数据，连接已超时");
            throw new DOMException("请求已取消", "AbortError");
        }
        for (;;) {
            resetInactivityTimer();
            const { done, value } = await reader.read();
            if (timedOut) throw new Error("流式响应长时间无数据，连接已超时");
            assertCurrentUserSession(session);
            if (signal.aborted) throw new DOMException("请求已取消", "AbortError");
            if (done) break;
            onChunk(decoder.decode(value, { stream: true }), false);
        }
        if (timedOut) throw new Error("流式响应长时间无数据，连接已超时");
        assertCurrentUserSession(session);
        if (signal.aborted) throw new DOMException("请求已取消", "AbortError");
        onChunk(decoder.decode(), true);
    } catch (error) {
        if (timedOut) throw new Error("流式响应长时间无数据，连接已超时");
        if (signal.aborted) throw new DOMException("请求已取消", "AbortError");
        throw error;
    } finally {
        if (inactivityTimer !== undefined) clearTimeout(inactivityTimer);
        signal.removeEventListener("abort", cancelReader);
        await reader.cancel().catch(() => undefined);
        reader.releaseLock();
    }
}

export async function requestStreamingResponse(config: AiConfig, body: Record<string, unknown>, onDelta?: (text: string) => void, options?: RequestOptions): Promise<ToolResponseResult> {
    const request = channelRequest(config, aiApiUrl(config, "/responses"), { ...aiHeaders(config, "application/json"), Accept: "text/event-stream" });
    const { response, session, signal, abortRequest, cleanup } = await fetchSessionStream(request, JSON.stringify({ ...body, stream: true }), options?.signal);
    try {
        if (!response.ok) {
            const errorText = await readFetchError(response, "请求失败");
            assertCurrentUserSession(session);
            throw new Error(errorText);
        }
        const contentType = (response.headers.get("content-type") || "").toLowerCase();
        if (!response.body || !contentType.includes("text/event-stream")) {
            const payload = await readJsonPayload<ResponseApiPayload>(response, "请求失败");
            assertCurrentUserSession(session);
            validateResponsePayload(payload);
            const result = parseToolResponse(payload);
            if (result.reasoning) options?.onReasoning?.(result.reasoning);
            return result;
        }

        const state: ResponseStreamState = { buffer: "", text: "", reasoning: "" };
        await readSessionTextStream(
            response.body,
            signal,
            session,
            (chunk, final) => {
                consumeResponseStreamText(state, chunk, onDelta, options?.onReasoning, final);
                if (state.error) throw new Error(state.error);
            },
            abortRequest,
        );
        if (!state.payload) return { content: state.text, toolCalls: [], ...(state.reasoning ? { reasoning: state.reasoning } : {}) };
        validateResponsePayload(state.payload);
        const result = parseToolResponse(state.payload);
        return { ...result, content: state.text || result.content, ...(state.reasoning ? { reasoning: state.reasoning } : {}) };
    } finally {
        cleanup();
    }
}

export async function requestStreamingChatCompletion(config: AiConfig, body: Record<string, unknown>, onDelta?: (text: string) => void, options?: RequestOptions): Promise<ToolResponseResult> {
    const request = channelRequest(config, aiApiUrl(config, "/chat/completions"), { ...aiHeaders(config, "application/json"), Accept: "text/event-stream" });
    const { response, session, signal, abortRequest, cleanup } = await fetchSessionStream(request, JSON.stringify({ ...body, stream: true }), options?.signal);
    try {
        if (!response.ok) {
            const errorText = await readFetchError(response, "请求失败");
            assertCurrentUserSession(session);
            throw new Error(errorText);
        }
        const contentType = (response.headers.get("content-type") || "").toLowerCase();
        if (!response.body || !contentType.includes("text/event-stream")) {
            const result = parseChatCompletionPayload(await readJsonPayload<ChatCompletionPayload>(response, "请求失败"));
            assertCurrentUserSession(session);
            if (result.reasoning) options?.onReasoning?.(result.reasoning);
            return result;
        }

        const state: ChatCompletionStreamState = { buffer: "", text: "", reasoning: "", toolCalls: new Map() };
        await readSessionTextStream(
            response.body,
            signal,
            session,
            (chunk, final) => {
                consumeChatCompletionStreamText(state, chunk, onDelta, options?.onReasoning, final);
                if (state.error) throw new Error(state.error);
            },
            abortRequest,
        );
        const toolCalls = Array.from(state.toolCalls.entries())
            .sort(([left], [right]) => left - right)
            .map(([, call]) => ({ id: call.id, type: "function" as const, function: { name: call.name, arguments: call.arguments || "{}" } }))
            .filter((call) => call.id && call.function.name);
        return { content: state.text, toolCalls, ...(state.reasoning ? { reasoning: state.reasoning } : {}) };
    } finally {
        cleanup();
    }
}

export async function requestStreamingClaude(config: AiConfig, body: Record<string, unknown>, onDelta?: (text: string) => void, options?: RequestOptions): Promise<ToolResponseResult> {
    const request = channelRequest(config, aiApiUrl(config, "/messages"), { ...aiHeaders(config, "application/json"), Accept: "text/event-stream" });
    const { response, session, signal, abortRequest, cleanup } = await fetchSessionStream(request, JSON.stringify({ ...body, stream: true }), options?.signal);
    try {
        if (!response.ok) {
            const errorText = await readFetchError(response, "Claude 请求失败");
            assertCurrentUserSession(session);
            throw new Error(errorText);
        }
        if (!response.body || !(response.headers.get("content-type") || "").toLowerCase().includes("text/event-stream")) {
            const payload = (await readJsonPayload<Record<string, unknown>>(response, "Claude 请求失败")) as Record<string, unknown>;
            assertCurrentUserSession(session);
            return parseClaudeResult(payload);
        }
        let buffer = "";
        let text = "";
        const toolCalls = new Map<number, { id: string; name: string; arguments: string }>();
        let blockIndex = -1;
        const consume = (chunk: string, final = false) => {
            buffer += chunk;
            const frames = buffer.split(/\r?\n\r?\n/);
            buffer = final ? "" : frames.pop() || "";
            for (const frame of frames) {
                const event = frame.match(/^event:\s*(.+)$/m)?.[1]?.trim() || "";
                const dataLines: string[] = [];
                for (const line of frame.split(/\r?\n/)) {
                    if (!line.startsWith("data:")) continue;
                    const value = line.slice(5);
                    dataLines.push(value.startsWith(" ") ? value.slice(1) : value);
                }
                const raw = dataLines.join("\n").trim();
                if (!raw || raw === "[DONE]") continue;
                let payload: Record<string, unknown>;
                try {
                    payload = JSON.parse(raw) as Record<string, unknown>;
                } catch {
                    throw new Error("Claude 流式响应格式无效");
                }
                if (event === "error" || payload.type === "error") throw new Error(String((payload.error as Record<string, unknown> | undefined)?.message || "Claude 上游返回失败"));
                if (payload.type === "content_block_start") {
                    const contentBlock = payload.content_block as Record<string, unknown> | undefined;
                    if (contentBlock?.type === "tool_use") {
                        const index = typeof payload.index === "number" && Number.isFinite(payload.index) ? payload.index : toolCalls.size;
                        blockIndex = index;
                        toolCalls.set(index, { id: String(contentBlock.id || ""), name: String(contentBlock.name || ""), arguments: "" });
                    }
                } else if (payload.type === "content_block_delta") {
                    const delta = payload.delta as Record<string, unknown> | undefined;
                    if (delta?.type === "text_delta" && typeof delta.text === "string") {
                        text += delta.text;
                        onDelta?.(delta.text);
                    }
                    if (delta?.type === "input_json_delta") {
                        const targetIndex = typeof payload.index === "number" && Number.isFinite(payload.index) ? payload.index : blockIndex;
                        const targetToolCall = targetIndex >= 0 ? toolCalls.get(targetIndex) : undefined;
                        if (targetToolCall) targetToolCall.arguments += String(delta.partial_json || "");
                    }
                }
            }
        };
        await readSessionTextStream(response.body, signal, session, consume, abortRequest);
        return {
            content: text,
            toolCalls: Array.from(toolCalls.entries())
                .sort(([left], [right]) => left - right)
                .map(([, call]) => call)
                .filter((call) => call.id && call.name)
                .map((call) => ({ id: call.id, type: "function" as const, function: { name: call.name, arguments: call.arguments || "{}" } })),
        };
    } finally {
        cleanup();
    }
}

function parseClaudeResult(payload: Record<string, unknown>): ToolResponseResult {
    const content = Array.isArray(payload.content) ? payload.content : [];
    let text = "";
    const toolCalls: ToolResponseResult["toolCalls"] = [];
    for (const item of content) {
        const block = item as Record<string, unknown>;
        if (block.type === "text") text += String(block.text || "");
        if (block.type === "tool_use") toolCalls.push({ id: String(block.id || ""), type: "function", function: { name: String(block.name || ""), arguments: JSON.stringify(block.input || {}) } });
    }
    if (!text && !toolCalls.length) throw new Error("Claude 接口没有返回内容");
    return { content: text, toolCalls };
}

export async function requestGeminiStreamingResponse(config: AiConfig, body: Record<string, unknown>, onDelta?: (text: string) => void, options?: RequestOptions): Promise<ToolResponseResult> {
    const request = channelRequest(config, `${geminiApiUrl(config, "streamGenerateContent")}?alt=sse`, geminiHeaders(config));
    const { response, session, signal, abortRequest, cleanup } = await fetchSessionStream(request, JSON.stringify(body), options?.signal);
    try {
        if (!response.ok) {
            const errorText = await readFetchError(response, "请求失败");
            assertCurrentUserSession(session);
            throw new Error(errorText);
        }
        const contentType = (response.headers.get("content-type") || "").toLowerCase();
        if (!response.body || !contentType.includes("text/event-stream")) {
            const payload = await readJsonPayload<GeminiPayload>(response, "请求失败");
            assertCurrentUserSession(session);
            const result = parseGeminiToolResponse(payload);
            if (result.reasoning) options?.onReasoning?.(result.reasoning);
            return result;
        }

        const state: GeminiStreamState = { buffer: "", text: "", reasoning: "", toolCalls: [] };
        await readSessionTextStream(
            response.body,
            signal,
            session,
            (chunk, final) => {
                consumeGeminiStreamText(state, chunk, onDelta, options?.onReasoning, final);
                if (state.error) throw new Error(state.error);
            },
            abortRequest,
        );
        return { content: state.text, toolCalls: state.toolCalls, ...(state.reasoning ? { reasoning: state.reasoning } : {}) };
    } finally {
        cleanup();
    }
}
