import { afterAll, expect, spyOn, test } from "bun:test";
import localforage from "localforage";
import { Window } from "happy-dom";
import type { CreationConversation } from "@/pages/create/creation-types";

const dom = new Window({ url: "http://localhost/create" });
Reflect.deleteProperty(dom.Element.prototype, "animate");
for (const key of [
    "document",
    "navigator",
    "localStorage",
    "sessionStorage",
    "HTMLElement",
    "HTMLAnchorElement",
    "HTMLInputElement",
    "HTMLTextAreaElement",
    "SVGElement",
    "ShadowRoot",
    "Element",
    "Node",
    "Event",
    "CustomEvent",
    "KeyboardEvent",
    "MutationObserver",
    "ResizeObserver",
]) {
    Object.defineProperty(globalThis, key, { configurable: true, value: dom[key as keyof Window] });
}
Object.assign(globalThis, {
    window: dom,
    getComputedStyle: dom.getComputedStyle.bind(dom),
    requestAnimationFrame: dom.requestAnimationFrame.bind(dom),
    cancelAnimationFrame: dom.cancelAnimationFrame.bind(dom),
    IS_REACT_ACT_ENVIRONMENT: true,
});

const disk = new Map<string, unknown>();
let historyWriteCount = 0;
localforage.getItem = (async (key: string) => structuredClone(disk.get(key) ?? null)) as typeof localforage.getItem;
localforage.setItem = (async (key: string, value: unknown) => {
    if (key.includes("creation-history-sync") && !key.includes(":part:")) historyWriteCount += 1;
    disk.set(key, structuredClone(value));
    return value;
}) as typeof localforage.setItem;
localforage.removeItem = (async (key: string) => {
    disk.delete(key);
}) as typeof localforage.removeItem;

const unhandledRejections: unknown[] = [];
const onUnhandled = (reason: unknown) => {
    unhandledRejections.push(reason);
};
process.on("unhandledRejection", onUnhandled);

const { act } = await import("react");
const { createRoot } = await import("react-dom/client");
const { createMemoryRouter, RouterProvider } = await import("react-router");
const { QueryClient, QueryClientProvider } = await import("@tanstack/react-query");
const { App } = await import("antd");
const { apiClient } = await import("@/services/api/request");
const { setActiveUserScope } = await import("@/lib/user-scope");
const { useUserStore } = await import("@/stores/use-user-store");
const { useConfigStore, defaultConfig, createModelChannel } = await import("@/stores/use-config-store");
const { useCreationPreferencesStore } = await import("@/stores/use-creation-preferences-store");
const { default: CreatePage } = await import("@/pages/create");

const originalFetch = globalThis.fetch;

afterAll(async () => {
    process.off("unhandledRejection", onUnhandled);
    globalThis.fetch = originalFetch;
    await dom.happyDOM.abort();
});

test.each(["站内恢复未发送的图文，换号清除草稿", "上传中拒绝覆盖，确认后才切换模式或改写草稿"])("灵感模式优先于迟到的偏好，%s", async (scenario) => {
    disk.clear();
    dom.localStorage.clear();
    setActiveUserScope("p0-11-mode-user");
    useUserStore.setState({
        user: { id: "p0-11-mode-user", username: "p0-11-mode-user", displayName: "Mode User", role: "user", status: "active" },
        hydrated: true,
    });
    useConfigStore.setState({
        config: {
            ...defaultConfig,
            textModel: "demo::text-model",
            imageModel: "demo-image::image-model",
            channels: [
                createModelChannel({ id: "demo", scope: "system", interfaceType: "chat-completion", models: ["text-model"], modelCosts: [{ model: "text-model", capability: "text", unitPriceMicrocredits: 0 }] }),
                createModelChannel({ id: "demo-image", scope: "system", interfaceType: "gemini-image", models: ["image-model"], modelCosts: [{ model: "image-model", capability: "image", unitPriceMicrocredits: 0 }] }),
            ],
        },
    });
    // Start with preferences not yet hydrated, then hydrate with saved mode "text" while launch requests "image".
    useCreationPreferencesStore.setState({ hydrated: false, preferences: {} });
    apiClient.defaults.adapter = async (config) => ({
        config,
        status: 200,
        statusText: "OK",
        headers: {},
        data: { code: 0, data: config.url === "/creation-conversations" ? { items: [], next: "" } : {}, msg: "" },
    });

    const router = createMemoryRouter(
        [
            { path: "/create", element: <CreatePage /> },
            { path: "/other", element: <div /> },
        ],
        {
            initialEntries: [{ pathname: "/create", state: { inspirationMode: "image", inspirationPrompt: "赛博城市" } }],
        },
    );
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    try {
        await act(async () => {
            root.render(
                <QueryClientProvider client={queryClient}>
                    <App>
                        <RouterProvider router={router} />
                    </App>
                </QueryClientProvider>,
            );
        });
        await act(async () => {
            await Bun.sleep(20);
        });
        // Preferences hydrate asynchronously with saved mode "text" — must NOT overwrite inspirationMode "image"!
        await act(async () => {
            useCreationPreferencesStore.setState({ hydrated: true, preferences: { mode: "text" } });
            await Bun.sleep(20);
        });
        const textarea = host.querySelector<HTMLTextAreaElement>(".creation-chat-mention-editor");
        expect(textarea?.value).toBe("赛博城市");
        // Mode dropdown should still show image mode, not text mode.
        expect(host.textContent).toContain("图片");
        expect(host.querySelector("[data-mode='image'], .creation-mode-trigger")?.textContent || host.textContent).not.toContain("demo::text-model");
        const pending = Promise.withResolvers<void>();
        const upload = spyOn(await import("@/services/image-storage"), "uploadImage").mockImplementation(async () => {
            await pending.promise;
            return { url: "/draft.png", storageKey: "resource:draft", mimeType: "image/png", width: 20, height: 20, bytes: 3 };
        });
        const pick = async (index: number) => act(async () => host.querySelectorAll<HTMLButtonElement>(".creation-empty-suggest .suggest-card")[index].click());
        const dialog = () => document.querySelector<HTMLElement>('[role="dialog"]');
        const choose = async (label: string) => {
            const button = Array.from(dialog()!.querySelectorAll("button")).find((item) => item.textContent?.replace(/\s/g, "") === label);
            expect(button).toBeDefined();
            await act(async () => button!.click());
        };
        const preview = () => host.querySelector(".creation-reference-card-preview")?.getAttribute("title");
        try {
            const file = new File(["png"], "draft.png", { type: "image/png" });
            const drop = new dom.Event("drop", { bubbles: true, cancelable: true });
            Object.defineProperty(drop, "dataTransfer", { value: { types: ["Files"], files: [file], items: [{ kind: "file", type: file.type, getAsFile: () => file }], getData: () => "" } });
            await act(async () => textarea!.dispatchEvent(drop as unknown as Event));
            if (scenario.startsWith("上传中")) {
                expect(upload).toHaveBeenCalledTimes(1);
                await pick(2);
                expect(dialog()).toBeNull();
                expect(textarea!.value).toBe("赛博城市");
                expect(document.body.textContent).toContain("上传完成后");
            }
            await act(async () => pending.resolve());
            for (let attempt = 0; !preview() && attempt < 30; attempt++) await act(async () => Bun.sleep(10));
            expect(preview()).toBe("draft.png");
        } finally {
            pending.resolve();
            upload.mockRestore();
        }
        const prompt = () => {
            const editor = host.querySelector<HTMLElement>(".creation-chat-mention-editor");
            return editor instanceof HTMLTextAreaElement ? editor.value : editor?.textContent;
        };
        if (scenario.startsWith("上传中")) {
            const mode = () => host.querySelector(".creation-mode-dropdown-trigger")?.textContent;
            await pick(2);
            expect(dialog()?.textContent).toContain("帮我续写");
            expect(dialog()?.textContent).toContain("会保留参考素材");
            await choose("取消");
            expect(mode()).toContain("图片");
            expect(prompt()).toBe("赛博城市");
            expect(preview()).toBe("draft.png");
            await pick(2);
            await choose("追加");
            expect(mode()).toContain("文本");
            expect(prompt()).toContain("赛博城市\n\n帮我续写");
            expect(preview()).toBe("draft.png");
            await pick(1);
            expect(dialog()?.textContent).toContain("切换到图片");
            expect(dialog()?.textContent).not.toContain("追加");
            await choose("取消");
            expect(mode()).toContain("文本");
            await pick(0);
            await choose("替换");
            expect(mode()).toContain("视频");
            expect(prompt()).toStartWith("雨夜天台");
            expect(preview()).toBe("draft.png");
            expect(host.querySelector<HTMLButtonElement>(".creation-submit")?.disabled).toBe(true);
            expect(host.querySelector(".creation-media-notice-copy")?.textContent).toContain("1/0");
            await pick(0);
            expect(dialog()).toBeNull();
            return;
        }
        await act(async () => router.navigate("/other"));
        await act(async () => router.navigate("/create"));
        await act(async () => Bun.sleep(30));
        expect(prompt()).toBe("赛博城市");
        expect(preview()).toBe("draft.png");
        await act(async () => router.navigate("/other"));
        await act(async () => router.navigate("/create", { state: { inspirationMode: "video", inspirationPrompt: "来自灵感大厅的新镜头" } }));
        await act(async () => Bun.sleep(30));
        expect(dialog()?.textContent).toContain("来自灵感大厅的新镜头");
        expect(prompt()).toBe("赛博城市");
        expect(preview()).toBe("draft.png");
        await choose("取消");
        expect(prompt()).toBe("赛博城市");
        expect(preview()).toBe("draft.png");
        await pick(2);
        expect(dialog()).not.toBeNull();
        for (const id of ["other-user", "p0-11-mode-user"]) {
            await act(async () => {
                setActiveUserScope(id);
                useUserStore.setState({ user: { id, username: id, displayName: id, role: "user", status: "active" } });
            });
            await act(async () => Bun.sleep(20));
            expect(prompt()).toBe("");
            expect(preview()).toBeUndefined();
            expect(dialog()).toBeNull();
        }
    } finally {
        await act(async () => root.unmount());
        host.remove();
        queryClient.clear();
    }
});

test("编辑旧消息恢复原始附件引用、固定技能、模型与生成设置并保留后续对话", async () => {
    disk.clear();
    dom.localStorage.clear();
    const userId = "history-editor";
    setActiveUserScope(userId);
    useUserStore.setState({ user: { id: userId, username: userId, displayName: userId, role: "user", status: "active" }, hydrated: true });
    const models = ["default-image", "previous-image"];
    useConfigStore.setState({
        config: {
            ...defaultConfig,
            textModel: "demo::text-model",
            imageModel: "image::default-image",
            channels: [
                createModelChannel({ id: "demo", scope: "system", interfaceType: "chat-completion", models: ["text-model"], modelCosts: [{ model: "text-model", capability: "text", unitPriceMicrocredits: 0 }] }),
                createModelChannel({ id: "image", scope: "system", interfaceType: "gemini-image", models, modelCosts: models.map((model) => ({ model, capability: "image", unitPriceMicrocredits: 0 })) }),
            ],
        },
    });
    useCreationPreferencesStore.setState({ hydrated: true, preferences: { mode: "text" } });
    const { historyMessagePayload } = await import("@/services/creation-history-payload");
    const { CREATION_HISTORY_SYNC_KEY } = await import("@/services/creation-history-sync");
    const { localForageStorageForScope } = await import("@/lib/localforage-storage");
    const { buildCreationMentionReferences } = await import("@/pages/create/creation-references");
    const { newConversation, newMessage } = await import("@/pages/create/creation-conversations");
    const photo = { id: "photo", name: "雨夜街角.png", type: "image/png", storageKey: "resource:corner", dataUrl: "/corner.png", previewUrl: "/corner.png", width: 640, height: 480, bytes: 3 };
    const skill = { skillId: "storyboard", skillName: "分镜设计", versionId: "v1", isAdded: true };
    const history: CreationConversation = {
        ...newConversation(),
        title: "雨夜",
        messages: [
            newMessage("user", "参考 @[attachment:photo] 画出雨夜", {
                mode: "image",
                model: "image::previous-image",
                attachments: [photo],
                references: [...buildCreationMentionReferences([], [photo]), { id: "skill:storyboard", nodeId: "skill:storyboard", label: skill.skillName, title: skill.skillName, kind: "skill", active: true, pinned: true }],
                settings: { ratio: "16:9", quality: "2k", count: "2", seconds: "5", videoQuality: "720" },
            }),
            newMessage("assistant", "第一版", { status: "done", mode: "text" }),
            newMessage("user", "继续写人物对白", { mode: "text" }),
            newMessage("assistant", "别忘了带伞", { status: "done", mode: "text" }),
        ],
    };
    const summary = { id: history.id, title: history.title, updatedAt: history.updatedAt, revision: 1, metadataRevision: 1, deleted: false };
    const detail = { ...summary, messages: history.messages.map((message) => ({ id: message.id, revision: 1, data: historyMessagePayload(message) })), conflicts: [] };
    const storage = localForageStorageForScope(userId);
    await storage.setItem(CREATION_HISTORY_SYNC_KEY, JSON.stringify({ version: 1, conversations: [{ ...history, messages: detail.messages.map((item) => item.data) }], bases: { [history.id]: detail }, deleted: [], removedMessages: {}, conflicts: [] }));
    const writes: string[] = [];
    apiClient.defaults.adapter = async (config) => {
        let data: unknown = {};
        if (config.url === "/resources/access") data = { items: JSON.parse(config.data).map(({ resourceId }: { resourceId: string }) => ({ resourceId, access: { url: `https://media.example.test/${resourceId}`, delivery: "origin" } })) };
        else if (config.url === "/creation-conversations") data = { items: [summary], next: "" };
        else if (config.url === "/skills/added") data = { skills: [skill] };
        else if (config.method !== "get") writes.push(config.url || "");
        return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data, msg: "" } };
    };
    const router = createMemoryRouter([{ path: "/create", element: <CreatePage /> }], { initialEntries: [`/create?conversation=${history.id}`] });
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const edits = () => host.querySelectorAll<HTMLButtonElement>(".creation-user-message-edit");
    try {
        await act(async () =>
            root.render(
                <QueryClientProvider client={queryClient}>
                    <App>
                        <RouterProvider router={router} />
                    </App>
                </QueryClientProvider>,
            ),
        );
        for (let attempt = 0; !edits().length && attempt < 50; attempt++) await act(async () => Bun.sleep(10));
        expect(edits()).toHaveLength(2);
        expect(host.querySelector(".creation-mode-dropdown-trigger")?.textContent).toContain("文本");
        expect(host.querySelector(".creation-reference-card-preview")).toBeNull();
        await act(async () => edits()[0].click());
        await act(async () => Bun.sleep(30));
        expect(host.querySelector(".creation-mode-dropdown-trigger")?.textContent).toContain("图片");
        expect(host.querySelector(".creation-reference-card-preview")?.getAttribute("title")).toBe(photo.name);
        const editor = host.querySelector(".creation-chat-mention-editor")!;
        expect(editor.textContent).toContain("画出雨夜");
        expect(editor.querySelector('[data-mention-reference-id="upload:photo"] .canvas-resource-inline-label')?.textContent).toBe(photo.name);
        expect(host.querySelector(".creation-model-picker")?.textContent).toContain("previous-image");
        expect(host.querySelector('button[aria-label^="生成设置"]')?.getAttribute("aria-label")).toContain("16:9");
        expect(useCreationPreferencesStore.getState().preferences.image).toMatchObject({ ratio: "16:9", quality: "2k", count: "2" });
        expect(host.querySelector('button[aria-label="移除技能 分镜设计"]')?.textContent).toContain("分镜设计");
        await act(async () => edits()[1].click());
        expect(host.querySelector(".creation-mode-dropdown-trigger")?.textContent).toContain("文本");
        expect(host.querySelector(".creation-reference-card-preview")).toBeNull();
        expect(host.querySelector('button[aria-label="移除技能 分镜设计"]')).toBeNull();
        expect(edits()).toHaveLength(2);
        expect(host.textContent).toContain("继续写人物对白");
        expect(host.textContent).toContain("别忘了带伞");
        expect(writes).toEqual([]);
    } finally {
        await act(async () => root.unmount());
        host.remove();
        queryClient.clear();
    }
});

test("streaming tokens debounce IndexedDB writes and unmount aborts active bound tasks without unhandled rejections", async () => {
    disk.clear();
    dom.localStorage.clear();
    historyWriteCount = 0;
    unhandledRejections.length = 0;
    dom.localStorage.setItem("creation.composer.text-streaming", "1");
    setActiveUserScope("p0-11-stream-user");
    useUserStore.setState({
        user: { id: "p0-11-stream-user", username: "p0-11-stream-user", displayName: "Stream User", role: "user", status: "active" },
        hydrated: true,
    });
    useConfigStore.setState({
        config: {
            ...defaultConfig,
            textModel: "demo::text-model",
            channels: [createModelChannel({ id: "demo", scope: "system", interfaceType: "chat-completion", models: ["text-model"], modelCosts: [{ model: "text-model", capability: "text", unitPriceMicrocredits: 0 }] })],
        },
    });
    useCreationPreferencesStore.setState({ hydrated: true, preferences: { mode: "text" } });

    apiClient.defaults.adapter = async (config) => {
        let data: unknown = {};
        if (config.url === "/creation-conversations") data = { items: [], next: "" };
        if (config.url === "/tasks" && config.method === "post") {
            data = { id: "stream-task-1", type: "canvas_text", operation: "text", status: "running", stage: "running" };
        }
        return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data, msg: "" } };
    };

    let streamSignal: AbortSignal | undefined;
    let streamController: ReadableStreamDefaultController<Uint8Array> | undefined;
    let streamAborted = false;
    const encoder = new TextEncoder();
    globalThis.fetch = (async (input: string | URL | Request, init?: RequestInit) => {
        const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
        if (url.includes("/tasks/stream-task-1/text-events")) {
            streamSignal = init?.signal ?? undefined;
            streamSignal?.addEventListener("abort", () => {
                streamAborted = true;
            });
            const body = new ReadableStream<Uint8Array>({
                start(controller) {
                    streamController = controller;
                },
            });
            return new Response(body, { status: 200, headers: { "Content-Type": "text/event-stream" } });
        }
        return new Response(JSON.stringify({ code: 0, data: {} }), { status: 200, headers: { "Content-Type": "application/json" } });
    }) as typeof fetch;

    const router = createMemoryRouter([{ path: "/create", element: <CreatePage /> }], { initialEntries: ["/create"] });
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const waitFor = async (condition: () => boolean) => {
        for (let attempt = 0; attempt < 50 && !condition(); attempt++) {
            await act(async () => {
                await Bun.sleep(10);
            });
        }
    };
    try {
        await act(async () => {
            root.render(
                <QueryClientProvider client={queryClient}>
                    <App>
                        <RouterProvider router={router} />
                    </App>
                </QueryClientProvider>,
            );
        });
        await waitFor(() => Boolean(host.querySelector<HTMLTextAreaElement>(".creation-chat-mention-editor")));
        const editor = host.querySelector<HTMLTextAreaElement>(".creation-chat-mention-editor")!;
        await act(async () => {
            editor.focus();
            editor.dispatchEvent(new dom.CompositionEvent("compositionstart", { bubbles: true }));
            Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(editor, "写一段流式输出");
            editor.dispatchEvent(new dom.CompositionEvent("compositionend", { bubbles: true, data: "写一段流式输出" }));
        });

        await act(async () => {
            host.querySelector<HTMLButtonElement>(".creation-submit")!.click();
        });
        await waitFor(() => Boolean(streamController));
        const writesBeforeStream = historyWriteCount;

        // Emit 10 streaming deltas quickly within the 500ms debounce window.
        await act(async () => {
            for (let seq = 1; seq <= 10; seq++) {
                streamController!.enqueue(encoder.encode(`id: ${seq}\nevent: delta\ndata: ${JSON.stringify({ sequence: seq, content: `t${seq}` })}\n\n`));
            }
            await Bun.sleep(30);
        });
        expect(host.textContent).toContain("t1t2t3t4t5t6t7t8t9t10");
        // No per-token IndexedDB writes during streaming debounce window (before fix this was >= 20 writes!).
        expect(historyWriteCount - writesBeforeStream).toBe(0);

        // Unmount while the bound task stream is still open: bindTask released busy,
        // but activeAbortControllersRef must still abort the open SSE stream!
        await act(async () => {
            root.unmount();
            await Bun.sleep(30);
        });
        expect(streamSignal?.aborted).toBe(true);
        expect(streamAborted).toBe(true);
        // Unmount flushes pending debounced conversations cleanly once without unhandled rejections.
        expect(historyWriteCount - writesBeforeStream).toBe(1);
        expect(unhandledRejections).toEqual([]);
    } finally {
        host.remove();
        queryClient.clear();
    }
});
