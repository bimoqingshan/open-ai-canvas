import { afterAll, expect, spyOn, test } from "bun:test";
import localforage from "localforage";
import { Window } from "happy-dom";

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
            expect(dialog()?.textContent).toContain("不兼容");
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
            expect(preview()).toBeUndefined();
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
