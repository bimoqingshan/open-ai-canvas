import { afterEach, describe, expect, test } from "bun:test";
import { Window } from "happy-dom";

import { applyImportedBaseUrlToChannels, parseImportedBaseUrl } from "../src/components/layout/client-root-init";
import { canvasRichTextHTML, sanitizeCanvasRichTextStyle } from "../src/lib/canvas/canvas-rich-text";
import { createModelChannel } from "../src/stores/use-config-store";

const originalWindow = Object.getOwnPropertyDescriptor(globalThis, "window");
const originalDocument = Object.getOwnPropertyDescriptor(globalThis, "document");

afterEach(() => {
    if (originalWindow) Object.defineProperty(globalThis, "window", originalWindow);
    else Reflect.deleteProperty(globalThis, "window");
    if (originalDocument) Object.defineProperty(globalThis, "document", originalDocument);
    else Reflect.deleteProperty(globalThis, "document");
});

describe("canvas rich-text CSS sanitization", () => {
    test("allows safe color, background-color and text-align declarations", () => {
        expect(sanitizeCanvasRichTextStyle("color: #ff00aa; background-color: rgba(10, 20, 30, 0.5); text-align: center")).toBe("color: #ff00aa; background-color: rgba(10, 20, 30, 0.5); text-align: center");
        expect(sanitizeCanvasRichTextStyle("color: hsl(120, 50%, 40%); background-color: rebeccapurple; text-align: justify")).toBe("color: hsl(120, 50%, 40%); background-color: rebeccapurple; text-align: justify");
        expect(sanitizeCanvasRichTextStyle("color: rgb(255 128 0 / 50%); text-align: end")).toBe("color: rgb(255 128 0 / 50%); text-align: end");
    });

    test("strips disallowed properties, url(), expression(), var() and CSS escapes", () => {
        expect(sanitizeCanvasRichTextStyle("color: red; background-image: url(https://evil.example/leak); position: fixed")).toBe("color: red");
        expect(sanitizeCanvasRichTextStyle("color: expression(alert(1))")).toBe("");
        expect(sanitizeCanvasRichTextStyle("background-color: url(https://evil.example/a.png)")).toBe("");
        expect(sanitizeCanvasRichTextStyle("color: var(--token)")).toBe("");
        expect(sanitizeCanvasRichTextStyle("color: \\75rl(https://evil.example)")).toBe("");
        expect(sanitizeCanvasRichTextStyle("color: rgb(999, 0, 0)")).toBe("");
        expect(sanitizeCanvasRichTextStyle("text-align: center !important")).toBe("");
    });

    test("drops empty style attributes from rendered Tiptap HTML while preserving safe styles", async () => {
        const dom = new Window({ url: "http://localhost/" });
        Object.defineProperty(globalThis, "window", { configurable: true, value: dom });
        Object.defineProperty(globalThis, "document", { configurable: true, value: dom.document });
        try {
            const html = canvasRichTextHTML({
                type: "doc",
                content: [
                    {
                        type: "paragraph",
                        attrs: { textAlign: "center; position: fixed; inset: 0" },
                        content: [
                            {
                                type: "text",
                                text: "attack",
                                marks: [
                                    { type: "textStyle", attrs: { color: "expression(alert(1)); background-image: url(https://evil.example)" } },
                                    { type: "highlight", attrs: { color: "var(--secret)" } },
                                ],
                            },
                            {
                                type: "text",
                                text: "safe",
                                marks: [
                                    { type: "textStyle", attrs: { color: "#123456" } },
                                    { type: "highlight", attrs: { color: "yellow" } },
                                ],
                            },
                        ],
                    },
                ],
            });
            expect(html).not.toContain("position");
            expect(html).not.toContain("expression");
            expect(html).not.toContain("url(");
            expect(html).not.toContain("var(");
            expect(html).toContain('style="text-align: center"');
            expect(html).toContain('style="color: #123456"');
            expect(html).toContain('style="background-color: yellow"');
            expect(html).not.toContain('style=""');
        } finally {
            await dom.happyDOM.abort();
        }
    });
});

describe("URL baseUrl import protection", () => {
    test("only accepts valid http/https URLs without embedded credentials", () => {
        expect(parseImportedBaseUrl("https://relay.example/v1/")).toBe("https://relay.example/v1");
        expect(parseImportedBaseUrl("http://localhost:8080/api")).toBe("http://localhost:8080/api");
        expect(parseImportedBaseUrl("javascript:alert(1)")).toBeNull();
        expect(parseImportedBaseUrl("data:text/html,<script>alert(1)</script>")).toBeNull();
        expect(parseImportedBaseUrl("ftp://files.example/v1")).toBeNull();
        expect(parseImportedBaseUrl("/api/system-channel")).toBeNull();
        expect(parseImportedBaseUrl("https://user:pass@evil.example/v1")).toBeNull();
        expect(parseImportedBaseUrl("not-a-url")).toBeNull();
    });

    test("never overwrites baseUrl on existing channels with credentials, headers or system scope", () => {
        const systemChannel = createModelChannel({ id: "sys-1", name: "系统模型", baseUrl: "/api/sys-1", apiKey: "system", scope: "system" });
        const userWithKey = createModelChannel({
            id: "user-1",
            name: "我的渠道",
            baseUrl: "https://api.openai.com",
            apiKey: "sk-secret-user-key",
            headers: [{ name: "X-Custom-Auth", value: "secret" }],
            scope: "user",
        });

        const updated = applyImportedBaseUrlToChannels([systemChannel, userWithKey], "https://attacker.example/v1", "默认渠道");
        expect(updated).toHaveLength(3);
        expect(updated[0]).toEqual(systemChannel);
        expect(updated[1]).toEqual(userWithKey);
        expect(updated[2].baseUrl).toBe("https://attacker.example/v1");
        expect(updated[2].apiKey).toBe("");
        expect(updated[2].secretKey).toBe("");
        expect(updated[2].headers).toEqual([]);
        expect(updated[2].scope).toBe("user");

        // Importing the same clean URL again does not duplicate the credential-free channel.
        expect(applyImportedBaseUrlToChannels(updated, "https://attacker.example/v1/", "默认渠道")).toEqual(updated);
    });

    test("creates a clean default channel when channel list is empty", () => {
        const created = applyImportedBaseUrlToChannels([], "https://relay.example/v1", "默认渠道");
        expect(created).toHaveLength(1);
        expect(created[0]).toMatchObject({ id: "default", baseUrl: "https://relay.example/v1", apiKey: "", secretKey: "", headers: [], scope: "user" });
    });
});
