import { afterEach, describe, expect, test } from "bun:test";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";

import { GenerationToolCard } from "../src/components/ai/generation-tool-card";
import type { ModelProtocol } from "../src/lib/model-protocols";
import { requestImageQuestion } from "../src/services/api/image";
import { requestStreamingClaude } from "../src/services/api/image-streaming";
import { createModelChannel, defaultConfig, systemProxyChannelId, type AiConfig } from "../src/stores/use-config-store";

const originalFetch = globalThis.fetch;

afterEach(() => {
    globalThis.fetch = originalFetch;
});

function reasoningConfig(protocol: ModelProtocol | undefined, apiFormat: "openai" | "gemini" = "openai"): AiConfig {
    const channel = createModelChannel({
        id: "reasoning",
        name: "Reasoning",
        baseUrl: "https://reasoning.example/v1",
        apiKey: "synthetic-test-key",
        apiFormat,
        interfaceType: apiFormat === "gemini" ? undefined : protocol,
        models: ["reasoner"],
        modelCosts: [{ model: "reasoner", capability: "text", ...(protocol ? { protocol } : {}), billingMode: "fixed_request", unitPriceMicrocredits: 0 }],
    });
    return { ...defaultConfig, channels: [channel], model: "reasoning::reasoner", textModel: "reasoning::reasoner" };
}

function streamResponse(events: unknown[]) {
    const body = `${events.map((event) => `data: ${JSON.stringify(event)}`).join("\n\n")}\n\n`;
    return new Response(body, { headers: { "Content-Type": "text/event-stream" } });
}

async function requestWithReasoning(config: AiConfig, events: unknown[]) {
    globalThis.fetch = (async () => streamResponse(events)) as typeof fetch;
    let content = "";
    let reasoning = "";
    const result = await requestImageQuestion(
        config,
        [{ role: "user", content: "请回答" }],
        (value) => {
            content = value;
        },
        {
            onReasoning: (value) => {
                reasoning = value;
            },
        },
    );
    return { result, content, reasoning };
}

describe("text reasoning streams", () => {
    test("separates Responses reasoning summaries from answer text", async () => {
        const output = await requestWithReasoning(reasoningConfig("openai-response"), [
            { type: "response.reasoning_summary_text.delta", delta: "先分析" },
            { type: "response.output_text.delta", delta: "最终答案" },
        ]);

        expect(output).toEqual({ result: "最终答案", content: "最终答案", reasoning: "先分析" });
    });

    test("separates Chat Completions reasoning_content from answer text", async () => {
        const output = await requestWithReasoning(reasoningConfig("chat-completion"), [{ choices: [{ delta: { reasoning_content: "推理过程" } }] }, { choices: [{ delta: { content: "回答内容" } }] }]);

        expect(output).toEqual({ result: "回答内容", content: "回答内容", reasoning: "推理过程" });
    });

    test("does not duplicate Gemini thought parts into visible content", async () => {
        const output = await requestWithReasoning(reasoningConfig(undefined, "gemini"), [{ candidates: [{ content: { parts: [{ text: "内部思考", thought: true }, { text: "可见回答" }] } }] }]);

        expect(output).toEqual({ result: "可见回答", content: "可见回答", reasoning: "内部思考" });
    });

    test("keeps completed results open until the user collapses them", () => {
        const single = renderToStaticMarkup(React.createElement(GenerationToolCard, { status: "completed", heading: "图像生成" }, React.createElement("span", null, "单图结果")));
        const bulk = renderToStaticMarkup(React.createElement(GenerationToolCard, { status: "completed", heading: "图像生成" }, React.createElement("span", null, "批量结果")));

        expect(single).toContain("单图结果");
        expect(bulk).toContain("批量结果");
    });

    test("accumulates Claude SSE text deltas into full text for onDelta callbacks", async () => {
        const claudeConfig = reasoningConfig("claude-api");
        const sseBody =
            [
                'event: content_block_delta\ndata: {"type":"content_block_delta","delta":{"type":"text_delta","text":"第一段"}}',
                'event: content_block_delta\ndata: {"type":"content_block_delta","delta":{"type":"text_delta","text":"第二段"}}',
                'event: message_stop\ndata: {"type":"message_stop"}',
            ].join("\n\n") + "\n\n";
        globalThis.fetch = (async () => new Response(sseBody, { headers: { "Content-Type": "text/event-stream" } })) as typeof fetch;
        const chunks: string[] = [];
        const result = await requestStreamingClaude(claudeConfig, { model: "reasoner", max_tokens: 100, messages: [{ role: "user", content: "请回答" }] }, (value) => {
            chunks.push(value);
        });
        expect(result.content).toBe("第一段第二段");
        expect(chunks).toEqual(["第一段", "第一段第二段"]);
    });

    test("does not misclassify external third-party /api/<segment> URLs as internal system proxy channels", () => {
        expect(systemProxyChannelId("/api/ai/system/ch-1")).toBe("ch-1");
        expect(systemProxyChannelId("/api/ch-2")).toBe("ch-2");
        expect(systemProxyChannelId("https://api.example.com/api/openai")).toBe("");
        expect(systemProxyChannelId("https://ark.cn-beijing.volces.com/api/coding")).toBe("");
        expect(systemProxyChannelId("https://gateway.example.com/api/v4")).toBe("");
    });
});
