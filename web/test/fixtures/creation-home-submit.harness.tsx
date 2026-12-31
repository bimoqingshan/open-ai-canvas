import { expect, spyOn, test } from "bun:test";
import { Window } from "happy-dom";
import type { SiteTrafficEvent } from "@/services/api/site-traffic";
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

const { act, StrictMode } = await import("react");
const { createRoot } = await import("react-dom/client");
const { createMemoryRouter, RouterProvider } = await import("react-router");
const { QueryClient, QueryClientProvider } = await import("@tanstack/react-query");
const { App } = await import("antd");
const { apiClient } = await import("@/services/api/request");
const { installSiteTrafficCollector } = await import("@/services/site-traffic");
const { setActiveUserScope } = await import("@/lib/user-scope");
const { useUserStore } = await import("@/stores/use-user-store");
const { useConfigStore, defaultConfig, createModelChannel } = await import("@/stores/use-config-store");
const { useCreationPreferencesStore } = await import("@/stores/use-creation-preferences-store");
const { useAuthDialogStore } = await import("@/stores/use-auth-dialog-store");
const { queueHomeCreation } = await import("@/pages/create/creation-home-launch");
const { default: StudioHomePage } = await import("@/pages/studio-home");
const { default: CreatePage } = await import("@/pages/create");

test("首页交接与创作页提交保留请求参数，且仅显式提交计入埋点", async () => {
    const requests: CreateTaskInput[] = [];
    const assetSearches: string[] = [];
    let installedSkills: { skillId: string; skillName: string; versionId: string; version: string; isAdded: boolean }[] = [];
    const traffic: SiteTrafficEvent[] = [];
    const submissionActions = () => traffic.flatMap((event) => (event.type === "action" && event.action.startsWith("creation_submit_") ? [event.action] : []));
    apiClient.defaults.adapter = async (config) => {
        let data: unknown = {};
        if (config.url === "/skills/added") data = { skills: installedSkills };
        if (config.url === "/assets") {
            const query = config.params?.q || "";
            assetSearches.push(query);
            const remote = {
                id: "remote-frame",
                title: "云端定妆",
                kind: "image",
                category: "other",
                status: "confirmed",
                coverUrl: "",
                tags: [],
                createdAt: "",
                updatedAt: "",
                data: { storageKey: "resource:remote-frame", dataUrl: "/frame.png", width: 32, height: 32, mimeType: "image/png", bytes: 5 },
            };
            const page = Number(config.params?.page);
            data = { assets: query === "云端" ? [page === 1 ? { ...remote, id: "remote-set", title: "云端场景" } : remote] : [], page, hasMore: page === 1 && query === "云端" };
        }
        if (config.url === "/skills/storyboard/file") data = { file: { file: { path: "SKILL.md" }, content: "按镜头拆解画面。", binary: false } };
        if (config.url === "/skills/storyboard/files") data = { files: [] };
        if (config.url?.includes("/linghua/community/works")) data = { works: [] };
        if (config.url === "/creation-conversations") data = { items: [], next: "" };
        if (config.url === "/traffic/events") {
            const { events } = JSON.parse(config.data) as { events: SiteTrafficEvent[] };
            traffic.push(...events);
            data = { accepted: events.length };
        }
        if (config.url === "/tasks" && config.method === "post") {
            const input: CreateTaskInput = JSON.parse(config.data);
            const id = `queued-task-${requests.push(input)}`;
            data = { id, type: input.type, operation: input.operation, status: "queued", stage: "queued" };
        }
        const queuedTask = config.url?.match(/^\/tasks\/(queued-task-(\d+))$/);
        if (queuedTask) {
            const input = requests[Number(queuedTask[2]) - 1];
            const result =
                input.type === "canvas_text"
                    ? input.prompt.includes("按钮提交测试") && !input.input?.metadata?.retryOf
                        ? { status: "failed", stage: "failed", error: "测试任务失败" }
                        : { status: "succeeded", stage: "completed", resultJson: JSON.stringify({ text: "测试回复" }) }
                    : { status: "queued", stage: "queued" };
            data = { id: queuedTask[1], type: input.type, operation: input.operation, ...result };
        }
        return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data, msg: "" } };
    };
    const trafficInterceptor = apiClient.interceptors.request.use((config) => {
        if (config.url === "/traffic/events") config.adapter = apiClient.defaults.adapter;
        return config;
    });
    localStorage.setItem("creation.composer.text-streaming", "0");
    localStorage.setItem("creation.composer.text-thinking", "off");
    localStorage.setItem("creation.composer.text-thinking-levels", JSON.stringify({ "demo::text-model": "medium" }));
    useUserStore.setState({ user: null, hydrated: true });
    useConfigStore.setState({
        config: {
            ...defaultConfig,
            textModel: "demo::text-model",
            channels: [
                createModelChannel({ id: "demo", scope: "system", interfaceType: "chat-completion", models: ["text-model"], modelCosts: [{ model: "text-model", capability: "text", unitPriceMicrocredits: 0 }] }),
                createModelChannel({ id: "demo-image", scope: "system", interfaceType: "gemini-image", models: ["image-model"], modelCosts: [{ model: "image-model", capability: "image", unitPriceMicrocredits: 0 }] }),
                createModelChannel({ id: "demo-ark-video", scope: "system", interfaceType: "volcengine-ark-video", models: ["seedance-2.0"], modelCosts: [{ model: "seedance-2.0", capability: "video", unitPriceMicrocredits: 0 }] }),
                createModelChannel({ id: "demo-veo-video", scope: "system", interfaceType: "gemini-veo", models: ["veo-3"], modelCosts: [{ model: "veo-3", capability: "video", unitPriceMicrocredits: 0 }] }),
            ],
        },
    });
    useCreationPreferencesStore.setState({ hydrated: true, preferences: { mode: "text" } });
    const router = createMemoryRouter([
        { path: "/", element: <StudioHomePage /> },
        { path: "/create", element: <CreatePage /> },
        { path: "/other", element: <div /> },
    ]);
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const stopTraffic = installSiteTrafficCollector(router);
    const enterPrompt = (text: string) =>
        act(async () => {
            const editor = host.querySelector<HTMLTextAreaElement>(".creation-chat-mention-editor")!;
            editor.focus();
            editor.dispatchEvent(new dom.CompositionEvent("compositionstart", { bubbles: true }));
            Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(editor, text);
            editor.dispatchEvent(new dom.CompositionEvent("compositionend", { bubbles: true, data: text }));
        });
    const waitFor = async (condition: () => boolean) => {
        for (let attempt = 0; attempt < 30 && !condition(); attempt++)
            await act(async () => {
                await Bun.sleep(10);
            });
    };
    const flushTraffic = () =>
        act(async () => {
            await Bun.sleep(0);
            dom.dispatchEvent(new dom.Event("pagehide"));
        });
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
        expect(host.querySelector<HTMLButtonElement>(".creation-submit")!.disabled).toBe(true);
        await enterPrompt("画一个月球基地");
        await act(async () => router.navigate("/other"));
        await act(async () => router.navigate(-1));
        const editor = host.querySelector<HTMLTextAreaElement>(".creation-chat-mention-editor")!;
        const send = host.querySelector<HTMLButtonElement>(".creation-submit")!;
        expect(editor.value).toBe("画一个月球基地");
        expect(host.querySelector<HTMLButtonElement>(".creation-submit")?.disabled, `${editor.outerHTML}\n${send.outerHTML}`).toBe(false);
        await act(async () => send.click());
        expect(useAuthDialogStore.getState()).toMatchObject({ open: true, view: "login" });
        expect(router.state.location.pathname).toBe("/");
        expect(editor.value).toBe("画一个月球基地");
        expect(requests).toHaveLength(0);
        await flushTraffic();
        expect(submissionActions()).toEqual([]);

        await act(async () => {
            setActiveUserScope("test-user");
            useUserStore.setState({ user: { id: "test-user", username: "test-user", displayName: "Test User", role: "user", status: "active" } });
        });
        await act(async () => {
            send.click();
            send.click();
        });
        await waitFor(() => host.textContent?.includes("测试回复") === true);
        expect(router.state.location.pathname).toBe("/create");
        const conversationId = new URLSearchParams(router.state.location.search).get("conversation");
        expect(conversationId).toBeTruthy();
        expect(requests).toHaveLength(1);
        expect(requests[0]).toMatchObject({ type: "canvas_text", model: "demo::text-model", prompt: expect.stringContaining("画一个月球基地"), input: { textOptions: { thinkingLevel: "off" }, metadata: { conversationId } } });
        expect(host.textContent).toContain("测试回复");
        await flushTraffic();
        expect(submissionActions()).toEqual(["creation_submit_text"]);

        const composer = () => host.querySelector<HTMLTextAreaElement>(".creation-chat-mention-editor")!;
        await act(async () => router.navigate(-1));
        expect(router.state.location.pathname).toBe("/");
        expect(composer().value).toBe("");
        await enterPrompt("首页未发送草稿");
        await act(async () => router.navigate(1));
        await enterPrompt("当前会话未发送草稿");
        await act(async () => router.navigate(-1));
        expect(composer().value).toBe("首页未发送草稿");
        await act(async () => router.navigate(1));
        await waitFor(() => host.textContent?.includes("测试回复") === true);
        expect(composer().value).toBe("当前会话未发送草稿");
        expect(router.state.location.pathname).toBe("/create");
        expect(requests).toHaveLength(1);

        await enterPrompt("按钮提交测试");
        expect(host.querySelector<HTMLButtonElement>(".creation-submit")?.disabled, host.querySelector(".creation-chat-mention-editor")?.outerHTML).toBe(false);
        await act(async () => host.querySelector<HTMLButtonElement>(".creation-submit")!.click());
        await waitFor(() => Boolean(host.querySelector(".creation-message-error button")));
        expect(requests, host.textContent || "").toHaveLength(2);
        expect(requests[1].input).toMatchObject({ textOptions: { thinkingLevel: "medium" } });
        expect(requests[1].input?.metadata).not.toHaveProperty("retryOf");
        await flushTraffic();
        expect(submissionActions()).toEqual(["creation_submit_text", "creation_submit_text"]);

        await act(async () => host.querySelector<HTMLButtonElement>(".creation-message-error button")!.click());
        await waitFor(() => requests.length === 3 && !host.querySelector(".creation-message-error button"));
        expect(requests).toHaveLength(3);
        expect(requests[2].input).toMatchObject({ textOptions: { thinkingLevel: "medium" }, metadata: { retryOf: "queued-task-2" } });
        await flushTraffic();
        expect(submissionActions()).toEqual(["creation_submit_text", "creation_submit_text"]);

        await enterPrompt("键盘提交测试");
        await act(async () => host.querySelector(".creation-chat-mention-editor")!.dispatchEvent(new dom.KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })));
        await waitFor(() => requests.length === 4);
        expect(requests).toHaveLength(4);
        expect(requests[3]).toMatchObject({ prompt: expect.stringContaining("键盘提交测试"), input: { textOptions: { thinkingLevel: "medium" } } });
        await flushTraffic();
        expect(submissionActions()).toEqual(["creation_submit_text", "creation_submit_text", "creation_submit_text"]);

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
        await waitFor(() => requests.length === 5);
        const imageConversationId = new URLSearchParams(router.state.location.search).get("conversation");
        expect(imageConversationId).toBeTruthy();
        expect(imageConversationId).not.toBe(conversationId);
        expect(requests).toHaveLength(5);
        expect(requests[4]).toMatchObject({ type: "canvas_image", model: "demo-image::image-model", input: { config: { size: "9:16" }, referenceImages: [{ storageKey: "resource:reference" }], metadata: { conversationId: imageConversationId } } });
        await flushTraffic();
        expect(submissionActions()).toEqual(["creation_submit_text", "creation_submit_text", "creation_submit_text", "creation_submit_image"]);

        await act(async () => router.navigate(-1));
        await act(async () =>
            router.navigate("/create", {
                state: queueHomeCreation("test-user", {
                    prompt: "参考角色图片生成视频",
                    mode: "video",
                    model: "demo-ark-video::seedance-2.0",
                    attachments: [{ id: "asset:video-ref", name: "参考图", type: "image/png", url: "/reference.png", previewUrl: "/reference.png", storageKey: "resource:video-ref" }],
                    references: [],
                    settings: { ratio: "16:9", seconds: "5", quality: "auto", videoQuality: "720", count: "1", imageResolution: "auto", imageParameters: "{}" },
                    textStreaming: true,
                    textThinking: "off",
                }),
            }),
        );
        await waitFor(() => requests.length === 6);
        expect(requests[5]).toMatchObject({
            type: "canvas_video",
            operation: "reference_to_video",
            model: "demo-ark-video::seedance-2.0",
            input: {
                referenceImages: [{ storageKey: "resource:video-ref" }],
                metadata: { videoEditOperation: "reference_to_video" },
            },
        });
        expect(requests[5].input?.referenceImages?.[0]?.role).not.toBe("first_frame");

        await act(async () => router.navigate(-1));
        await act(async () =>
            router.navigate("/create", {
                state: queueHomeCreation("test-user", {
                    prompt: "仅支持图生视频的模型回退",
                    mode: "video",
                    model: "demo-veo-video::veo-3",
                    attachments: [{ id: "asset:veo-ref", name: "参考图", type: "image/png", url: "/reference.png", previewUrl: "/reference.png", storageKey: "resource:veo-ref" }],
                    references: [],
                    settings: { ratio: "16:9", seconds: "6", quality: "auto", videoQuality: "720", count: "1", imageResolution: "auto", imageParameters: "{}" },
                    textStreaming: true,
                    textThinking: "off",
                }),
            }),
        );
        await waitFor(() => requests.length === 7);
        expect(requests[6]).toMatchObject({
            type: "canvas_video",
            operation: "image_to_video",
            model: "demo-veo-video::veo-3",
            input: {
                referenceImages: [{ storageKey: "resource:veo-ref" }],
                metadata: { videoEditOperation: "image_to_video" },
            },
        });

        await act(async () => router.navigate(-1));
        installedSkills = [{ skillId: "storyboard", skillName: "分镜", versionId: "v1", version: "1", isAdded: true }];
        (await import("@/services/api/skills")).invalidateAddedSkillsCache();
        const frame = (id: string) => ({ id, name: id + ".png", type: "image/png", dataUrl: "", previewUrl: "/" + id + ".png", storageKey: "resource:" + id });
        await act(async () =>
            router.navigate("/create", {
                state: queueHomeCreation("test-user", {
                    prompt: "@[skill:storyboard] 镜头从街道推向窗台",
                    mode: "video",
                    model: "demo-ark-video::seedance-2.0",
                    attachments: [frame("street"), frame("window")],
                    references: [{ id: "skill:storyboard", nodeId: "skill:storyboard", kind: "skill", label: "分镜", title: "分镜", active: true, pinned: true, mentionToken: "@[skill:storyboard]" }],
                    settings: { ratio: "16:9", seconds: "5", quality: "auto", videoQuality: "720", count: "1", imageResolution: "auto", imageParameters: "{}", videoReferenceMode: "frames" },
                    textStreaming: true,
                    textThinking: "off",
                }),
            }),
        );
        await waitFor(() => requests.length === 8);
        expect(requests[7]).toMatchObject({
            operation: "image_to_video",
            input: { referenceImages: [{ id: "street" }, { id: "window" }], metadata: { videoEditOperation: "image_to_video", videoStartFrameNodeId: "street", videoEndFrameNodeId: "window", skillIds: ["storyboard"] } },
        });
        expect(requests[7].input?.metadata?.skillIds).toEqual(["storyboard"]);
        expect(requests[7].prompt.match(/按镜头拆解画面。/g)).toHaveLength(1);
        const clickButton = async (label: string) => {
            const button = host.querySelector<HTMLButtonElement>(`button[aria-label="${label}"]`)!;
            expect(button?.disabled, label).toBe(false);
            await act(async () => button.click());
        };
        await clickButton("编辑提示词");
        const previews = () => Array.from(host.querySelectorAll(".creation-frame-slot .creation-reference-card-preview"), (node) => node.getAttribute("title"));
        expect(previews()).toEqual(["street.png", "window.png"]);
        await clickButton("互换首尾帧");
        expect(previews()).toEqual(["window.png", "street.png"]);
        await act(async () => host.querySelector<HTMLButtonElement>(".creation-submit")!.click());
        await waitFor(() => requests.length === 9);
        expect(requests[8]).toMatchObject({
            operation: "image_to_video",
            input: { referenceImages: [{ id: "window" }, { id: "street" }], metadata: { videoStartFrameNodeId: "window", videoEndFrameNodeId: "street" } },
        });
        expect(host.querySelectorAll(".creation-user-message-edit")).toHaveLength(2);
        await clickButton("编辑提示词");
        await act(async () => host.querySelector<HTMLButtonElement>(".creation-frame-slot .creation-reference-card-remove")!.click());
        expect(previews()).toEqual(["window.png"]);
        expect(host.querySelector<HTMLButtonElement>(".creation-submit")!.disabled).toBe(true);
        expect(host.querySelector(".creation-media-notice-copy")?.textContent).toContain("请先选择首帧");
        const upload = spyOn(await import("@/services/image-storage"), "uploadImage").mockImplementation(async (file) => ({
            url: "/" + file.name,
            storageKey: "resource:" + file.name,
            mimeType: "image/png",
            width: 64,
            height: 64,
            bytes: 3,
        }));
        const uploadMedia = spyOn(await import("@/services/file-storage"), "uploadMediaFile").mockImplementation(async (file) => ({
            url: "/scene.mp4",
            storageKey: "resource:scene",
            mimeType: file.type,
            width: 1280,
            height: 720,
            durationMs: 4000,
            bytes: file.size,
        }));
        try {
            const dropFrame = async (slot: number | "composer", ...names: string[]) => {
                const files = names.map((name) => new File(["media"], name, { type: name.endsWith(".mp4") ? "video/mp4" : "image/png" }));
                const event = new dom.Event("drop", { bubbles: true, cancelable: true });
                Object.defineProperty(event, "dataTransfer", { value: { types: ["Files"], files, getData: () => "" } });
                const target = slot === "composer" ? host.querySelector(".creation-chat-composer")! : host.querySelectorAll(".creation-frame-slot")[slot];
                await act(async () => target.dispatchEvent(event as unknown as Event));
                await waitFor(() => !host.querySelector(".creation-reference-drop-hint"));
            };
            await dropFrame(0, "dawn.png", "extra.png");
            expect(upload).not.toHaveBeenCalled();
            await dropFrame(0, "dawn.png");
            expect(previews()).toEqual(["dawn.png", "window.png"]);
            await dropFrame(1, "dusk.png");
            expect(previews()).toEqual(["dawn.png", "dusk.png"]);
            expect(upload).toHaveBeenCalledTimes(2);
            expect(host.querySelector<HTMLButtonElement>(".creation-submit")!.disabled).toBe(false);

            installedSkills = [];
            (await import("@/services/api/skills")).invalidateAddedSkillsCache();
            await act(async () => {
                useCreationPreferencesStore.setState({ preferences: { mode: "video" } });
                useConfigStore.getState().updateConfig("videoModel", "demo-ark-video::seedance-2.0");
                await router.navigate("/");
            });
            await enterPrompt("从日出到日落");
            await clickButton("视频参考模式");
            const framesMode = Array.from(document.querySelectorAll<HTMLElement>('[role="menuitem"]')).find((item) => item.textContent?.includes("首尾帧"));
            expect(framesMode).toBeDefined();
            await act(async () => framesMode!.click());
            await dropFrame(1, "sunset.png");
            expect(host.querySelector<HTMLButtonElement>(".creation-submit")!.disabled).toBe(true);
            await dropFrame("composer", "sunrise.png");
            expect(previews()).toEqual(["sunrise.png", "sunset.png"]);
            await act(async () => host.querySelector<HTMLButtonElement>(".creation-submit")!.click());
            await waitFor(() => requests.length === 10);
            expect(requests[9]).toMatchObject({
                operation: "image_to_video",
                input: { referenceImages: [{ storageKey: "resource:sunrise.png" }, { storageKey: "resource:sunset.png" }] },
            });

            await act(async () => {
                useConfigStore.getState().updateConfig("videoModel", "demo-veo-video::veo-3");
                await router.navigate("/");
            });
            await enterPrompt("按参考视频的节奏剪辑");
            await dropFrame("composer", "scene.mp4");
            const sendCurrent = () => host.querySelector<HTMLButtonElement>(".creation-submit")!;
            const mediaTitles = () => Array.from(host.querySelectorAll(".creation-chat-composer .creation-reference-card-preview"), (node) => node.getAttribute("title"));
            expect(mediaTitles()).toEqual(["scene.mp4"]);
            expect(host.querySelector(".creation-media-notice-copy")?.textContent).toContain("1/0");
            expect(sendCurrent().disabled).toBe(true);
            await dropFrame("composer", "reference.png");
            expect(mediaTitles()).toEqual(["scene.mp4", "reference.png"]);
            await act(async () => composer().dispatchEvent(new dom.KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })));
            expect(requests).toHaveLength(10);
            expect(router.state.location.pathname).toBe("/");
            await act(async () => useConfigStore.getState().updateConfig("videoModel", "demo-ark-video::seedance-2.0"));
            expect(sendCurrent().disabled).toBe(false);
            await act(async () => sendCurrent().click());
            await waitFor(() => requests.length === 11);
            expect(requests[10]).toMatchObject({
                operation: "reference_to_video",
                input: { referenceImages: [{ storageKey: "resource:reference.png" }], referenceVideos: [{ storageKey: "resource:scene" }] },
            });

            await act(async () => useConfigStore.getState().updateConfig("videoModel", "demo-veo-video::veo-3"));
            await enterPrompt("保留视频继续创作");
            await dropFrame("composer", "scene.mp4");
            expect(mediaTitles()).toEqual(["scene.mp4"]);
            expect(sendCurrent().disabled).toBe(true);
            await act(async () => composer().dispatchEvent(new dom.KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })));
            expect(requests).toHaveLength(11);
            await act(async () => useConfigStore.getState().updateConfig("videoModel", "demo-ark-video::seedance-2.0"));
            expect(sendCurrent().disabled).toBe(false);
            expect(mediaTitles()).toEqual(["scene.mp4"]);
            await act(async () => host.querySelector<HTMLButtonElement>(".creation-chat-composer .creation-reference-card-remove")!.click());
            await act(async () => useConfigStore.getState().updateConfig("videoModel", "demo-veo-video::veo-3"));
            await dropFrame("composer", "1.png", "2.png", "3.png");
            expect(mediaTitles()).toEqual(["1.png", "2.png", "3.png"]);
            expect(sendCurrent().disabled).toBe(true);
            await act(async () => useConfigStore.getState().updateConfig("videoModel", "demo-ark-video::seedance-2.0"));
            expect(sendCurrent().disabled).toBe(false);
            expect(mediaTitles()).toEqual(["1.png", "2.png", "3.png"]);
            expect(assetSearches).toEqual([]);
            await clickButton("输入 @ 引用素材或技能");
            const search = document.querySelector<HTMLInputElement>(".canvas-resource-mention-search input")!;
            await act(async () => {
                Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(search, "云端");
                search.dispatchEvent(new dom.InputEvent("input", { bubbles: true }));
                await Bun.sleep(260);
            });
            const nextPage = () => Array.from(document.querySelectorAll<HTMLButtonElement>("[data-canvas-resource-mention-menu] button")).find((item) => item.textContent?.includes("加载更多"));
            await waitFor(() => !!nextPage());
            expect(assetSearches).toContain("云端");
            expect(nextPage()).toBeDefined();
            await act(async () => nextPage()!.click());
            const remoteResult = () => Array.from(document.querySelectorAll<HTMLButtonElement>(".canvas-resource-mention-item")).find((item) => item.textContent?.includes("云端定妆"));
            await waitFor(() => !!remoteResult());
            expect(remoteResult()).toBeDefined();
            await act(async () => remoteResult()!.dispatchEvent(new dom.PointerEvent("pointerdown", { bubbles: true, cancelable: true })));
            expect(mediaTitles()).toEqual(["1.png", "2.png", "3.png", "云端定妆"]);
            await act(async () => sendCurrent().click());
            await waitFor(() => requests.length === 12);
            expect(requests[11].input?.referenceImages?.[3]?.storageKey).toBe("resource:remote-frame");
        } finally {
            uploadMedia.mockRestore();
            upload.mockRestore();
        }
    } finally {
        stopTraffic();
        apiClient.interceptors.request.eject(trafficInterceptor);
        await act(async () => root.unmount());
        queryClient.clear();
        await dom.happyDOM.abort();
    }
});
