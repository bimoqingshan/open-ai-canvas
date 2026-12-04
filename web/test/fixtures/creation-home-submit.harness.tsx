import { expect, test } from "bun:test";
import { Window } from "happy-dom";
import type { CreateTaskInput } from "@/services/api/task-center";

const dom = new Window({ url: "http://localhost/" });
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

const { act, StrictMode } = await import("react");
const { createRoot } = await import("react-dom/client");
const { createMemoryRouter, RouterProvider } = await import("react-router");
const { QueryClient, QueryClientProvider } = await import("@tanstack/react-query");
const { App } = await import("antd");
const { apiClient } = await import("@/services/api/request");
const { setActiveUserScope } = await import("@/lib/user-scope");
const { useUserStore } = await import("@/stores/use-user-store");
const { useConfigStore, defaultConfig, createModelChannel } = await import("@/stores/use-config-store");
const { useCreationPreferencesStore } = await import("@/stores/use-creation-preferences-store");
const { useAuthDialogStore } = await import("@/stores/use-auth-dialog-store");
const { queueHomeCreation } = await import("@/pages/create/creation-home-launch");
const { default: StudioHomePage } = await import("@/pages/studio-home");
const { default: CreatePage } = await import("@/pages/create");

test("首页登录后可提交，浏览记录不重发，图片任务保留参数与参考图", async () => {
    const requests: CreateTaskInput[] = [];
    apiClient.defaults.adapter = async (config) => {
        let data: unknown = {};
        if (config.url?.includes("/linghua/community/works")) data = { works: [] };
        if (config.url === "/creation-conversations") data = { items: [], next: "" };
        if (config.url === "/tasks" && config.method === "post") {
            const input: CreateTaskInput = JSON.parse(config.data);
            const id = `queued-task-${requests.push(input)}`;
            data = { id, type: input.type, operation: input.operation, status: "queued", stage: "queued" };
        }
        const queuedTask = config.url?.match(/^\/tasks\/(queued-task-(\d+))$/);
        if (queuedTask) {
            const input = requests[Number(queuedTask[2]) - 1];
            data = { id: queuedTask[1], type: input.type, operation: input.operation, status: "queued", stage: "queued" };
        }
        return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data, msg: "" } };
    };
    useUserStore.setState({ user: null, hydrated: true });
    useConfigStore.setState({
        config: {
            ...defaultConfig,
            textModel: "demo::text-model",
            channels: [
                createModelChannel({ id: "demo", scope: "system", interfaceType: "chat-completion", models: ["text-model"], modelCosts: [{ model: "text-model", capability: "text", unitPriceMicrocredits: 0 }] }),
                createModelChannel({ id: "demo-image", scope: "system", interfaceType: "gemini-image", models: ["image-model"], modelCosts: [{ model: "image-model", capability: "image", unitPriceMicrocredits: 0 }] }),
            ],
        },
    });
    useCreationPreferencesStore.setState({ hydrated: true, preferences: { mode: "text" } });
    const router = createMemoryRouter([
        { path: "/", element: <StudioHomePage /> },
        { path: "/create", element: <CreatePage /> },
    ]);
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    try {
        await act(async () =>
            root.render(
                <StrictMode>
                    <QueryClientProvider client={queryClient}>
                        <App>
                            <RouterProvider router={router} />
                        </App>
                    </QueryClientProvider>
                </StrictMode>,
            ),
        );
        const editor = host.querySelector<HTMLTextAreaElement>(".creation-chat-mention-editor")!;
        const send = host.querySelector<HTMLButtonElement>(".creation-submit")!;
        expect(send.disabled).toBe(true);
        await act(async () => {
            editor.focus();
            editor.dispatchEvent(new dom.CompositionEvent("compositionstart", { bubbles: true }));
            Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(editor, "画一个月球基地");
            editor.dispatchEvent(new dom.CompositionEvent("compositionend", { bubbles: true, data: "画一个月球基地" }));
        });
        expect(host.querySelector<HTMLButtonElement>(".creation-submit")?.disabled, `${editor.outerHTML}\n${send.outerHTML}`).toBe(false);
        await act(async () => send.click());
        expect(useAuthDialogStore.getState()).toMatchObject({ open: true, view: "login" });
        expect(router.state.location.pathname).toBe("/");
        expect(editor.value).toBe("画一个月球基地");
        expect(requests).toHaveLength(0);

        await act(async () => {
            setActiveUserScope("test-user");
            useUserStore.setState({ user: { id: "test-user", username: "test-user", displayName: "Test User", role: "user", status: "active" } });
        });
        await act(async () => {
            send.click();
            send.click();
        });
        for (let attempt = 0; attempt < 30 && !requests.length; attempt++)
            await act(async () => {
                await Bun.sleep(10);
            });
        expect(router.state.location.pathname).toBe("/create");
        const conversationId = new URLSearchParams(router.state.location.search).get("conversation");
        expect(conversationId).toBeTruthy();
        expect(requests).toHaveLength(1);
        expect(requests[0]).toMatchObject({ type: "canvas_text", model: "demo::text-model", prompt: expect.stringContaining("画一个月球基地"), input: { metadata: { conversationId } } });
        expect(host.textContent).toContain("画一个月球基地");

        await act(async () => router.navigate(-1));
        await act(async () => router.navigate(1));
        expect(router.state.location.pathname).toBe("/create");
        expect(requests).toHaveLength(1);

        await act(async () => router.navigate(-1));
        await act(async () =>
            router.navigate("/create", {
                state: queueHomeCreation("test-user", {
                    prompt: "沿用参考图的构图",
                    mode: "image",
                    model: "demo-image::image-model",
                    attachments: [{ id: "asset:reference", name: "参考图", type: "image/png", url: "/reference.png", previewUrl: "/reference.png", storageKey: "resource:reference" }],
                    references: [],
                    settings: { ratio: "9:16", seconds: "6", quality: "auto", videoQuality: "720", count: "1", imageResolution: "auto", imageParameters: "{}" },
                    textStreaming: true,
                    textThinking: "off",
                }),
            }),
        );
        for (let attempt = 0; attempt < 30 && requests.length < 2; attempt++)
            await act(async () => {
                await Bun.sleep(10);
            });
        const imageConversationId = new URLSearchParams(router.state.location.search).get("conversation");
        expect(imageConversationId).toBeTruthy();
        expect(imageConversationId).not.toBe(conversationId);
        expect(requests).toHaveLength(2);
        expect(requests[1]).toMatchObject({ type: "canvas_image", model: "demo-image::image-model", input: { config: { size: "9:16" }, referenceImages: [{ storageKey: "resource:reference" }], metadata: { conversationId: imageConversationId } } });
    } finally {
        await act(async () => root.unmount());
        queryClient.clear();
        await dom.happyDOM.abort();
    }
});
