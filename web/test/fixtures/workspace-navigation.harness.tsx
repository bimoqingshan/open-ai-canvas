import { afterAll, afterEach, beforeEach, expect, mock, test } from "bun:test";
import { Window } from "happy-dom";

const dom = new Window({ url: "http://localhost/" });
for (const [key, value] of Object.entries({
    window: dom,
    document: dom.document,
    Document: dom.Document,
    DocumentFragment: dom.DocumentFragment,
    navigator: dom.navigator,
    localStorage: dom.localStorage,
    sessionStorage: dom.sessionStorage,
    HTMLElement: dom.HTMLElement,
    HTMLBodyElement: dom.HTMLBodyElement,
    HTMLHtmlElement: dom.HTMLHtmlElement,
    HTMLInputElement: dom.HTMLInputElement,
    HTMLAnchorElement: dom.HTMLAnchorElement,
    Element: dom.Element,
    SVGElement: dom.SVGElement,
    ShadowRoot: dom.ShadowRoot,
    Node: dom.Node,
    Event: dom.Event,
    MouseEvent: dom.MouseEvent,
    KeyboardEvent: dom.KeyboardEvent,
    CustomEvent: dom.CustomEvent,
    MutationObserver: dom.MutationObserver,
    ResizeObserver: dom.ResizeObserver,
    getComputedStyle: dom.getComputedStyle.bind(dom),
    requestAnimationFrame: dom.requestAnimationFrame.bind(dom),
    cancelAnimationFrame: dom.cancelAnimationFrame.bind(dom),
    IS_REACT_ACT_ENVIRONMENT: true,
}))
    Object.defineProperty(globalThis, key, { configurable: true, writable: true, value });

// 列表只需预热编辑器模块；目标路由由 MemoryRouter 记录，不在测试中挂载整个编辑器。
mock.module("@/lib/workspace-route-modules", () => ({ loadCanvasProjectPage: async () => undefined, preloadWorkspaceRoute: () => {} }));
const { act, useState } = await import("react");
const { createRoot } = await import("react-dom/client");
const { createMemoryRouter, RouterProvider } = await import("react-router");
const { QueryClient, QueryClientProvider } = await import("@tanstack/react-query");
const { App } = await import("antd");
const { useUserStore } = await import("@/stores/use-user-store");
const { apiClient } = await import("@/services/api/request");
const originalAdapter = apiClient.defaults.adapter;
const initialFeatures = useUserStore.getState().features;
const { useCanvasStore, withCanvasStorePersistenceSuppressed } = await import("@/stores/canvas/use-canvas-store");
const { WorkspaceCommandPalette } = await import("@/components/layout/workspace-command-palette");
const { default: CanvasPage } = await import("@/pages/canvas");
const { default: DramaListPage } = await import("@/pages/projects");
const { default: AssetsPage } = await import("@/pages/assets");
const { applyAgentPageControl } = await import("@/lib/agent-page-controls");
const { default: TasksPage } = await import("@/pages/tasks");
let root: ReturnType<typeof createRoot>;
let host: HTMLDivElement;
let router: ReturnType<typeof createMemoryRouter>;
let client: InstanceType<typeof QueryClient>;

beforeEach(() => {
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    useUserStore.setState({ user: null, hydrated: true });
    withCanvasStorePersistenceSuppressed(() => useCanvasStore.setState({ hydrated: true, drafts: {}, projects: [] }));
    client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
    client.setQueryData(["projects"], { projects: [] });
});
afterEach(async () => {
    await act(async () => root.unmount());
    router.dispose();
    apiClient.defaults.adapter = originalAdapter;
    useUserStore.setState({ features: initialFeatures });
    client.clear();
    host.remove();
});
afterAll(async () => {
    await dom.happyDOM.abort();
});

function Search() {
    const [open, setOpen] = useState(false);
    return (
        <>
            <button id="trigger" onClick={() => setOpen(true)}>
                打开搜索
            </button>
            <button id="other">另一个入口</button>
            {open && <WorkspaceCommandPalette open onClose={() => setOpen(false)} />}
        </>
    );
}

async function render(initialEntries: string[]) {
    router = createMemoryRouter(
        [
            { path: "/create", element: <Search /> },
            { path: "/ecommerce", element: <Search /> },
            { path: "/tasks", element: <TasksPage /> },
            { path: "/projects", element: <DramaListPage /> },
            { path: "/assets", element: <AssetsPage /> },
            { path: "/teams/:id/create", element: <Search /> },
            { path: "/canvas", element: <CanvasPage /> },
            { path: "/canvas/:id", element: <p>编辑器</p> },
            { path: "*", element: <p>其他页面</p> },
        ],
        { initialEntries },
    );
    await act(async () =>
        root.render(
            <QueryClientProvider client={client}>
                <App>
                    <RouterProvider router={router} />
                </App>
            </QueryClientProvider>,
        ),
    );
    await frame();
}

async function frame() {
    await act(async () => new Promise<void>((resolve) => window.requestAnimationFrame(() => resolve())));
}
async function key(target: EventTarget, key: string, composing = false) {
    const event = new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, isComposing: composing });
    await act(async () => {
        target.dispatchEvent(event);
    });
    return event.defaultPrevented;
}
async function openSearch(path = "/create") {
    await render([path]);
    const trigger = host.querySelector<HTMLButtonElement>("#trigger")!;
    trigger.focus();
    await act(async () => trigger.click());
    await frame();
    return { trigger, input: document.querySelector<HTMLInputElement>('[role="dialog"] [role="combobox"]')! };
}

const searchUser = { id: "search-user", username: "search-user", displayName: "Search", role: "user", status: "active" } as const;
const allWorkbenches = { ...initialFeatures, imageWorkbenchEnabled: true, videoWorkbenchEnabled: true };
const gridId = "e542f1a6-ca81-5293-be0c-0fbcae8dc21a";
function serveDirectory(failingKind?: "image" | "video") {
    const calls: string[] = [];
    apiClient.defaults.adapter = async (config) => {
        const kind = config.params?.kind;
        calls.push(config.url + "/" + kind);
        if (kind === failingKind) throw new Error("目录不可用");
        const tools =
            kind === "image"
                ? [
                      { id: "off", kind, name: "分镜九宫格隐藏", enabled: false },
                      { id: "wrong", kind: "video", name: "分镜九宫格类型错误" },
                      { id: "unsupported", kind, name: "分镜九宫格不支持", supportedModes: ["video"] },
                      { id: gridId, kind, name: "九格画面", iconResourceId: "unused" },
                  ]
                : [{ id: "video-1", kind, name: "视频镜头", searchKeywords: ["分镜九宫格", "风光延时"], coverResourceId: "unused" }];
        return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data: { tools }, msg: "" } };
    };
    return calls;
}
async function searchFor(input: HTMLInputElement, value: string) {
    await act(async () => {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value);
        input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => Bun.sleep(20));
}
const resultTitles = () => Array.from(document.querySelectorAll('[role="dialog"] [role="option"]'), (node) => node.textContent);

const commerceOnly = { ...initialFeatures, ecommerceEnabled: true, imageWorkbenchEnabled: false, videoWorkbenchEnabled: false };
test.each([
    ["商品档案", "product"],
    ["详情图", "detail"],
    ["营销物料", "marketing"],
])("搜索 %s 可直达电商创作且不会携带其他页面的参数", async (title, scene) => {
    useUserStore.setState({ user: searchUser, features: commerceOnly });
    const calls = serveDirectory();
    const { input } = await openSearch("/create?project=foreign");
    await searchFor(input, "电商");
    expect(resultTitles()).toEqual(["商品档案电商 Agent", "详情图电商 Agent", "营销物料电商 Agent"]);
    await searchFor(input, title);
    expect(resultTitles()).toEqual([title + "电商 Agent"]);
    await key(input, "Enter");
    expect(router.state.location.pathname).toBe("/ecommerce");
    expect(router.state.location.search).toBe("?scene=" + scene);
    expect(calls).toEqual([]);
});

test("电商页内快捷入口保留当前项目和来源，不新增历史记录", async () => {
    useUserStore.setState({ user: searchUser, features: commerceOnly });
    const { input } = await openSearch("/ecommerce?project=work&canvas=source&reference=primary%3Ar1");
    await searchFor(input, "商品档案");
    await key(input, "Enter");
    expect(router.state.location.search).toBe("?project=work&canvas=source&reference=primary%3Ar1&scene=product");
    expect(router.state.historyAction).toBe("REPLACE");
});

test("功能关闭、用户未恢复或退出时不展示电商快捷入口", async () => {
    useUserStore.setState({ user: searchUser, hydrated: false, features: commerceOnly });
    const { input } = await openSearch();
    await searchFor(input, "电商");
    expect(resultTitles()).toEqual([]);
    await act(async () => useUserStore.setState({ hydrated: true, features: { ...commerceOnly, ecommerceEnabled: false } }));
    expect(resultTitles()).toEqual([]);
    await act(async () => useUserStore.setState({ features: commerceOnly }));
    expect(resultTitles()).toHaveLength(3);
    await act(async () => useUserStore.setState({ user: null }));
    expect(resultTitles()).toEqual([]);
});

test("创作历史网格与详情保留超长模型全名，整卡悬停也能查看提示词", async () => {
    useUserStore.setState({ user: searchUser, features: { ...initialFeatures, shortDramaEnabled: false } });
    const model = "StudioWorkflow-" + "LongModelName".repeat(16);
    const createdAt = "2026-11-27T02:00:00.000Z";
    const task = { id: "long-name", type: "video_text_to_video", status: "succeeded", prompt: "测试长名称", attempts: 1, provider: "runninghub", model, createdAt, updatedAt: createdAt };
    apiClient.defaults.adapter = async (config) => {
        const data = config.url === "/tasks" ? { tasks: [task] } : config.url === "/tasks/long-name" ? task : config.url === "/tasks/long-name/logs" ? [] : undefined;
        if (!data) throw new Error(`Unexpected request ${config.url}`);
        return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data, msg: "" } };
    };
    const preference = "task-center-view." + searchUser.id;
    localStorage.setItem(preference, "grid");
    try {
        await render(["/tasks"]);
        const meta = host.querySelector(".task-center-card-meta")!;
        expect(meta.querySelector("span")?.title).toBe(model);
        expect(meta.querySelector("time")?.dateTime).toBe(createdAt);
        const hit = host.querySelector<HTMLButtonElement>(".task-center-card-hit")!;
        expect(hit.title).toContain(model);
        expect(hit.title).toContain(task.prompt);
        await act(async () => hit.click());
        const heading = document.querySelector<HTMLElement>(".task-detail-sub .task-detail-model")!;
        expect(heading.title).toBe(model);
        expect(heading.textContent).toBe(model);
        expect(document.querySelector(".task-detail-side dd[title='" + model + "']")).not.toBeNull();
    } finally {
        localStorage.removeItem(preference);
    }
});

test("创作历史仅播放选中的一项，下载选中的原件，不重发任务或重复展示首条", async () => {
    useUserStore.setState({ user: searchUser, features: { ...initialFeatures, shortDramaEnabled: false } });
    const videos = [{ storageKey: "resource:clip-one" }, { storageKey: "resource:clip-two" }];
    const audios = [{ storageKey: "resource:track-one" }, { resourceId: "track-two" }];
    const createdAt = "2026-11-27T02:00:00.000Z";
    const task = { id: "mixed", type: "canvas_video", status: "succeeded", prompt: "多路输出", attempts: 1, provider: "runninghub", createdAt, updatedAt: createdAt };
    const calls: string[] = [];
    apiClient.defaults.adapter = async (config) => {
        let data: unknown;
        if (config.url === "/tasks" && config.method === "get") data = { tasks: [task] };
        else if (config.url === "/tasks/mixed") data = { ...task, resultJson: JSON.stringify({ videos, video: videos[0], audios, audio: audios[0] }) };
        else if (config.url === "/tasks/mixed/logs") data = [];
        else if (config.url === "/resources/access") {
            const items = JSON.parse(config.data).map(({ resourceId, variant, purpose }: { resourceId: string; variant: string; purpose: string }) => {
                calls.push(`${purpose}:${variant}:${resourceId}`);
                return { access: { url: `https://media.example.test/${variant}/${resourceId}`, delivery: "origin" } };
            });
            data = { items };
        } else throw new Error(`Unexpected request ${config.method} ${config.url}`);
        return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data, msg: "" } };
    };
    let downloaded = "";
    const captureDownload = (event: Event) => {
        if (!(event.target instanceof dom.HTMLAnchorElement)) return;
        event.preventDefault();
        downloaded = event.target.href;
    };
    const waitFor = async (condition: () => boolean) => {
        const deadline = Date.now() + 2000;
        while (!condition() && Date.now() < deadline) await frame();
        expect(condition()).toBe(true);
    };
    const preference = "task-center-view." + searchUser.id;
    localStorage.setItem(preference, "grid");
    document.addEventListener("click", captureDownload, true);
    try {
        await render(["/tasks"]);
        await waitFor(() => Boolean(host.querySelector(".task-center-card-hit")));
        await act(async () => host.querySelector<HTMLButtonElement>(".task-center-card-hit")!.click());
        await waitFor(() => Boolean(document.querySelector('.task-detail-main video[src$="/clip-one"]')));
        const options = document.querySelectorAll<HTMLButtonElement>(".task-detail-main button[aria-pressed]");
        expect(options).toHaveLength(4);
        expect(calls).toEqual(["display:playback:clip-one"]);
        await act(async () => options[3].click());
        await waitFor(() => Boolean(document.querySelector('.task-detail-main audio[src$="/track-two"]')));
        expect(document.querySelector(".task-detail-main video")).toBeNull();
        expect(options[3].getAttribute("aria-pressed")).toBe("true");
        await act(async () => document.querySelector<HTMLButtonElement>('.task-detail-main button[aria-label^="下载"]')!.click());
        await waitFor(() => Boolean(downloaded));
        expect(downloaded).toBe("https://media.example.test/original/track-two");
        expect(calls).toEqual(["display:playback:clip-one", "display:playback:track-two", "download:original:track-two"]);
    } finally {
        document.removeEventListener("click", captureDownload, true);
        localStorage.removeItem(preference);
    }
});

test("工作台搜索优先匹配可用场景的内置别名，不请求封面，回车直达改名后的图片场景", async () => {
    useUserStore.setState({ user: searchUser, features: allWorkbenches });
    const calls = serveDirectory();
    const { input } = await openSearch();
    expect(calls).toEqual([]);
    expect(resultTitles()).toContain("图片工作台");
    await searchFor(input, "分镜九宫格");
    expect(resultTitles()).toEqual(["九格画面图片工作台", "视频镜头视频工作台"]);
    expect(calls.sort()).toEqual(["/workbench/tools/image", "/workbench/tools/video"]);
    expect(await key(input, "Enter")).toBe(true);
    expect(router.state.location.pathname).toBe("/toolbox/image");
    expect(router.state.location.search).toBe("?tool=" + gridId);
});

test("搜索按开关加载，视频场景按关键词跳转，切号时清除旧账号结果", async () => {
    useUserStore.setState({ user: searchUser, features: { ...allWorkbenches, imageWorkbenchEnabled: false } });
    const calls = serveDirectory();
    const { input } = await openSearch();
    expect(resultTitles()).not.toContain("图片工作台");
    await searchFor(input, "风光延时");
    expect(calls).toEqual(["/workbench/tools/video"]);
    expect(resultTitles()).toEqual(["视频镜头视频工作台"]);
    await act(async () => useUserStore.setState({ user: null }));
    expect(resultTitles()).toEqual([]);
    await act(async () => useUserStore.setState({ user: { ...searchUser, id: "other" } }));
    await act(async () => Bun.sleep(20));
    expect(calls).toEqual(["/workbench/tools/video", "/workbench/tools/video"]);
    await key(input, "Enter");
    expect(router.state.location.pathname).toBe("/toolbox/video");
    expect(router.state.location.search).toBe("?tool=video-1");
});

test("工作台目录部分失败会提示，仍能打开可用的结果", async () => {
    useUserStore.setState({ user: searchUser, features: allWorkbenches });
    serveDirectory("image");
    const { input } = await openSearch();
    await searchFor(input, "分镜九宫格");
    expect(document.querySelector('[role="dialog"] [role="status"]')?.textContent).toContain("部分工作台场景暂时无法加载");
    expect(resultTitles()).toEqual(["视频镜头视频工作台"]);
    await key(input, "Enter");
    expect(router.state.location.pathname).toBe("/toolbox/video");
    expect(router.state.location.search).toBe("?tool=video-1");
});

test("团队空间不显示或请求个人工作台目录", async () => {
    useUserStore.setState({ user: searchUser, features: { ...allWorkbenches, ecommerceEnabled: true } });
    const calls = serveDirectory();
    const { input } = await openSearch("/teams/team-1/create");
    await searchFor(input, "工作台");
    expect(resultTitles()).toEqual([]);
    await searchFor(input, "电商");
    expect(calls).toEqual([]);
    expect(resultTitles()).toEqual([]);
});

test.each([
    ["MacIntel", "⌘K"],
    ["Win32", "Ctrl K"],
])("全局搜索在 %s 显示对应快捷键，Tab 与 Shift+Tab 只能在弹窗内循环", async (platform, shortcut) => {
    const previousPlatform = Object.getOwnPropertyDescriptor(navigator, "platform");
    Object.defineProperty(navigator, "platform", { configurable: true, value: platform });
    try {
        const { input, trigger } = await openSearch();
        const dialog = input.closest('[role="dialog"]')!;
        expect(dialog.getAttribute("aria-modal")).toBe("true");
        expect(dialog.querySelector("kbd")?.textContent).toBe(shortcut);
        const close = dialog.querySelector<HTMLButtonElement>('button[aria-label="关闭搜索"]')!;
        // happy-dom 不做布局和浏览器默认的 Tab 移焦。提供可见尺寸，然后尝试把焦点移出真实弹窗。
        for (const element of [input, close]) Object.defineProperty(element, "offsetParent", { configurable: true, value: dialog });
        input.dispatchEvent(new KeyboardEvent("keydown", { key: "Tab", shiftKey: true, bubbles: true }));
        trigger.focus();
        expect(document.activeElement === close).toBe(true);
        await key(close, "Tab");
        trigger.focus();
        expect(document.activeElement === input).toBe(true);
        await key(input, "Escape");
        await frame();
        expect(document.activeElement === trigger).toBe(true);
    } finally {
        if (previousPlatform) Object.defineProperty(navigator, "platform", previousPlatform);
        else Reflect.deleteProperty(navigator, "platform");
    }
});

test("全局搜索只响应输入框的选项操作，输入法确认或取消不跳转，方向键滚动并在关闭后还焦", async () => {
    const { trigger, input } = await openSearch();
    expect(document.activeElement === input).toBe(true);
    const initial = input.getAttribute("aria-activedescendant");
    expect(initial).toBeTruthy();
    for (const name of ["ArrowDown", "Enter", "Escape"]) expect(await key(input, name, true)).toBe(false);
    expect(input.isConnected).toBe(true);
    expect(input.getAttribute("aria-activedescendant")).toBe(initial);
    expect(await key(window, "Enter")).toBe(false);
    expect(router.state.location.pathname).toBe("/create");
    let scrolled = "";
    for (const option of document.querySelectorAll<HTMLElement>('[role="dialog"] [role="option"]'))
        option.scrollIntoView = () => {
            scrolled = option.id;
        };
    expect(await key(input, "ArrowDown")).toBe(true);
    expect(scrolled).toBeTruthy();
    expect(input.getAttribute("aria-activedescendant")).toBe(scrolled);
    expect(scrolled).not.toBe(initial);
    expect(await key(input, "Escape")).toBe(true);
    await frame();
    expect(document.activeElement === trigger).toBe(true);
});

test("搜索选择不会把焦点从新控件抢回，输入框外的回车按控件自身处理", async () => {
    const { input } = await openSearch();
    const other = host.querySelector<HTMLElement>("#other")!;
    expect(await key(other, "Enter")).toBe(false);
    expect(input.isConnected).toBe(true);
    await key(input, "Escape");
    other.focus();
    await frame();
    expect(document.activeElement === other).toBe(true);
});

test("选择完成后的普通回车仍能打开高亮入口", async () => {
    const { input } = await openSearch();
    expect(await key(input, "Enter", true)).toBe(false);
    expect(router.state.location.pathname).toBe("/create");
    expect(await key(input, "Enter")).toBe(true);
    expect(router.state.location.pathname).toBe("/");
    expect(input.isConnected).toBe(false);
});

test("画布项目筛选保留长名称和筛选范围，批选数量从首次勾选到清空持续播报", async () => {
    const name = "长项目名称".repeat(30);
    client.setQueryData(["projects"], { projects: [{ project: { id: "p1", name } }] });
    withCanvasStorePersistenceSuppressed(() => {
        const { createProject } = useCanvasStore.getState();
        createProject("独立画布");
        createProject("第一张", "p1");
        createProject("第二张", "p1");
    });
    await render(["/canvas"]);
    const trigger = host.querySelector<HTMLButtonElement>('[aria-label="按所属项目筛选"]')!;
    await act(async () => trigger.click());
    await frame();
    const option = document.querySelector<HTMLElement>('[role="menuitem"] .truncate')!;
    expect(option.title).toBe(name);
    expect(option.textContent).toBe(name);
    await act(async () => option.click());
    expect(trigger.title).toBe(name);
    expect(trigger.querySelector(".truncate")?.textContent).toBe(name);
    const boxes = host.querySelectorAll<HTMLInputElement>(".canvas-collection-select input");
    expect(boxes).toHaveLength(2);
    const live = host.querySelector<HTMLElement>('.collection-content [role="status"][aria-live="polite"][aria-atomic="true"]')!;
    const bar = () => host.querySelector('[role="group"][aria-label="批量操作"]');
    expect(bar()).toBeNull();
    const toggle = async (index: number, count: number) => {
        await act(async () => boxes[index].click());
        expect(live.isConnected).toBe(true);
        expect(live.textContent).toBe(`已选 ${count} 个画布`);
        if (count) expect(bar()?.querySelector("strong")?.textContent).toBe(live.textContent);
        else expect(bar()).toBeNull();
    };
    await toggle(0, 1);
    await toggle(1, 2);
    await toggle(0, 1);
    await toggle(1, 0);
});

test("空缓存下素材库与回收站的搜索空页可清除条件，不误报整个库为空", async () => {
    useUserStore.setState({ user: searchUser });
    const searches: string[] = [];
    apiClient.defaults.adapter = async (config) => {
        let data: unknown;
        if (config.url === "/assets") {
            if (config.params.q) searches.push(config.params.status);
            data = { assets: [], total: 0, page: 1, pageSize: config.params.pageSize };
        } else if (config.url === "/asset-folders") data = { folders: [] };
        else if (config.url === "/ark-portraits") data = { enabled: false, groups: [] };
        else if (config.url === "/resources/storage-usage") data = { usage: { usedBytes: 0, limitBytes: 1024 } };
        else throw new Error(`Unexpected request ${config.url}`);
        return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data } };
    };
    await render(["/assets"]);
    const input = host.querySelector<HTMLInputElement>("input[data-agent-list-search]")!;
    const matches = () => host.querySelector<HTMLElement>('.assets-collection-layout [data-kind="no-results"]');
    const waitForPage = async (selector: string) => {
        const deadline = performance.now() + 2000;
        while (!host.querySelector(selector) && performance.now() < deadline) await act(async () => Bun.sleep(25));
        expect(host.querySelector(selector)).not.toBeNull();
    };
    await waitForPage(".assets-empty");
    await searchFor(input, "未命中");
    await waitForPage('.assets-collection-layout [data-kind="no-results"]');
    expect(host.querySelector(".assets-empty")).toBeNull();
    await act(async () => host.querySelector<HTMLButtonElement>(".collection-trash-entry button")!.click());
    await waitForPage('.assets-collection-layout [data-kind="no-results"]');
    expect(searches).toEqual(["active", "archived"]);
    await act(async () => matches()!.querySelector<HTMLButtonElement>("button")!.click());
    expect(input.value).toBe("");
    await waitForPage('.assets-collection-layout [data-kind="first-use"]');
    expect(matches()).toBeNull();
});

test("没有短剧作品时可切换制作示例，助手能打开粘贴正文页", async () => {
    client.setQueryData(["dramas", { page: 1, pageSize: 24, search: "", status: "all" }], { total: 0, items: [], statusCounts: { all: 0 } });
    await render(["/projects"]);
    const button = (label: string) => Array.from(host.querySelectorAll("button")).find((item) => item.textContent?.includes(label))!;
    await act(async () => button("查看示例").click());
    const dialog = document.querySelector<HTMLElement>('[role="dialog"]')!;
    const examples = Array.from(dialog.querySelectorAll<HTMLButtonElement>('[role="radio"]'));
    expect(examples.map((item) => item.textContent)).toEqual(["原文改编", "镜头拆解", "剪辑节奏"]);
    for (const [index, name] of ["scene-adaptation", "shot-breakdown", "edit-points"].entries()) {
        await act(async () => examples[index].click());
        expect(dialog.querySelector("img")?.getAttribute("src")).toBe(`/skill-covers/${name}.webp`);
        expect(dialog.querySelector('[aria-live="polite"]')?.textContent).toBeTruthy();
    }
    await act(async () => dialog.querySelector<HTMLButtonElement>(".ant-modal-close")!.click());
    const paste = button("粘贴正文");
    paste.style.visibility = "visible";
    Object.defineProperty(paste, "getClientRects", { value: () => [{ width: 100, height: 40 }] });
    await act(async () => {
        const result = applyAgentPageControl({ action: "invoke", label: "pasteScript" }, { kind: "workspace", pageId: "projects" });
        expect(result.message).toContain("已执行");
    });
    expect(router.state.location.pathname + router.state.location.search).toBe("/projects/new?paste=1");
});

test("短剧状态键盘导航只遍历可见项，循环移动焦点并从第一页重新筛选", async () => {
    const requests: unknown[] = [];
    apiClient.defaults.adapter = async (config) => {
        if (config.url !== "/dramas") throw new Error(`Unexpected request ${config.url}`);
        const { page, pageSize, status } = config.params;
        requests.push({ page, status });
        // 切换过程中已完成作品归零，当前筛选仍须保留并能移出焦点。
        const completed = status === "completed" ? 0 : 2;
        const statusCounts = { all: 30 + completed, running: 30, paused: 0, completed, draft: 0 };
        const item = { project: { id: "drama", name: "测试作品", updatedAt: "2026-11-27T02:00:00.000Z" }, status: "running", episodeCount: 0 };
        const total = statusCounts[(status || "all") as keyof typeof statusCounts];
        const data = { page, pageSize, total, statusCounts, items: total ? [item] : [] };
        return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data } };
    };
    const waitForList = async () => {
        const deadline = performance.now() + 2000;
        do {
            await frame();
            const group = host.querySelector<HTMLElement>('[role="radiogroup"][aria-label="按状态筛选"]');
            if (group && !client.isFetching({ queryKey: ["dramas"] }) && !host.querySelector(".drama-library-grid.is-stale")) return group;
        } while (performance.now() < deadline);
        throw new Error(`短剧列表未就绪：${router.state.location.pathname} ${host.textContent}`);
    };
    await render(["/projects"]);
    const group = await waitForList();
    const buttons = Array.from(group.querySelectorAll<HTMLButtonElement>('[role="radio"]'));
    expect(buttons.map((button) => button.textContent)).toEqual(["全部32", "制作中30", "已完成2"]);
    expect(buttons.map((button) => button.tabIndex)).toEqual([0, -1, -1]);
    await act(async () => host.querySelector<HTMLButtonElement>(".app-pagination-next")!.click());
    await waitForList();
    expect(requests.at(-1)).toEqual({ page: 2, status: undefined });
    buttons[0].focus();
    expect(await key(buttons[0], "Tab")).toBe(false);
    const move = async (name: string, index: number) => {
        expect(await key(document.activeElement!, name)).toBe(true);
        await waitForList();
        expect(document.activeElement === buttons[index]).toBe(true);
        expect(buttons.map((button) => button.tabIndex)).toEqual(buttons.map((_, i) => (i === index ? 0 : -1)));
        expect(buttons[index].getAttribute("aria-checked")).toBe("true");
    };
    await move("ArrowRight", 1);
    expect(requests.at(-1)).toEqual({ page: 1, status: "running" });
    await move("ArrowRight", 2);
    expect(requests.at(-1)).toEqual({ page: 1, status: "completed" });
    expect(buttons[2].textContent).toBe("已完成0");
    await move("ArrowRight", 0);
    await move("ArrowLeft", 2);
    await move("Home", 0);
    await move("End", 2);
});

test.each(["handoff", "new"])("画布打开模式 %s 只替换一次性中转，保留草稿和查询参数", async (mode) => {
    const params = `?mode=${mode}&asset=first&asset=second&keep=1`;
    await render(["/create", "/canvas" + params]);
    const location = router.state.location;
    expect(location.pathname).toMatch(/^\/canvas\/.+/);
    expect(location.search).toBe(params);
    expect(location.state?.canvasDraft?.id).toBe(location.pathname.split("/").at(-1));
    expect(router.state.historyAction).toBe(mode === "handoff" ? "REPLACE" : "PUSH");
    if (mode !== "handoff") return;
    await act(async () => router.navigate(-1));
    await frame();
    expect(router.state.location.pathname).toBe("/create");
    expect(Object.keys(useCanvasStore.getState().drafts)).toHaveLength(1);
});
