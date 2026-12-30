import { afterAll, expect, spyOn, test } from "bun:test";
import { Window } from "happy-dom";

const dom = new Window({ url: "http://localhost/admin/workbench-tools" });
for (const key of [
    "document",
    "navigator",
    "HTMLElement",
    "HTMLBodyElement",
    "HTMLHtmlElement",
    "HTMLAnchorElement",
    "HTMLInputElement",
    "HTMLTextAreaElement",
    "Element",
    "SVGElement",
    "ShadowRoot",
    "Node",
    "Event",
    "CustomEvent",
    "MutationObserver",
    "ResizeObserver",
] as const) {
    Object.defineProperty(globalThis, key, { configurable: true, writable: true, value: dom[key] });
}
Object.assign(globalThis, {
    window: dom,
    localStorage: dom.localStorage,
    getComputedStyle: dom.getComputedStyle.bind(dom),
    requestAnimationFrame: dom.requestAnimationFrame.bind(dom),
    cancelAnimationFrame: dom.cancelAnimationFrame.bind(dom),
    IS_REACT_ACT_ENVIRONMENT: true,
    __APP_VERSION__: "test",
});
afterAll(() => dom.happyDOM.abort());

const { act } = await import("react");
const { createRoot } = await import("react-dom/client");
const { App, ConfigProvider } = await import("antd");
const { QueryClient, QueryClientProvider } = await import("@tanstack/react-query");
const { createMemoryRouter, RouterProvider } = await import("react-router");
const { default: WorkbenchToolsPage } = await import("../../src/pages/admin/workbench-tools/workbench-tools-page");
const { http } = await import("../../src/services/api/request");

test("工具名称与说明搜索可叠加分类、状态，清空后恢复全部工具", async () => {
    const tools = [
        { name: "服饰展示", description: "夏季上新", categoryId: "people", enabled: true },
        { name: "模特图", description: "夏季人像", categoryId: "people", enabled: false },
        { name: "饮料广告", description: "夏季冷饮", categoryId: "product", enabled: true },
        { name: "节日写真", description: "冬季", categoryId: "people", enabled: true },
    ].map((tool, index) => ({ ...tool, id: String(index), sortOrder: index, presets: [], kind: "image" }));
    const get = spyOn(http, "get").mockImplementation(async (path) => {
        if (path !== "/admin/workbench/tools") throw new Error(`意外请求 ${path}`);
        return { tools };
    });
    const router = createMemoryRouter([{ path: "/admin/workbench-tools", element: <WorkbenchToolsPage /> }], { initialEntries: ["/admin/workbench-tools"] });
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    async function select(label: string, title: string) {
        const input = host.querySelector<HTMLElement>(`[aria-label="${label}"]`)!;
        await act(async () => input.dispatchEvent(new dom.MouseEvent("mousedown", { bubbles: true })));
        const option = [...document.querySelectorAll<HTMLElement>(".ant-select-dropdown:not(.ant-select-dropdown-hidden) .ant-select-item-option")].find((item) => item.textContent?.trim() === title);
        expect(option, title).toBeDefined();
        await act(async () => option!.click());
    }
    const search = (value: string) =>
        act(async () => {
            const input = host.querySelector<HTMLInputElement>('[aria-label="搜索工作台工具"]')!;
            Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value);
            input.dispatchEvent(new dom.Event("input", { bubbles: true }));
        });
    const count = () => host.querySelector(".admin-workbench-tools-toolbar [role=status]")?.textContent;
    try {
        await act(async () =>
            root.render(
                <ConfigProvider theme={{ token: { motion: false } }}>
                    <App>
                        <RouterProvider router={router} />
                    </App>
                </ConfigProvider>,
            ),
        );
        expect(count()).toBe("共 4 项");
        await search(" 夏季 ");
        expect(count()).toBe("共 3 项");
        await select("筛选工具分类", "人物");
        expect(count()).toBe("共 2 项");
        await select("筛选开放状态", "已开放");
        expect(count()).toBe("共 1 项");
        expect(host.textContent).toContain("服饰展示");
        await search("模特");
        expect(host.textContent).toContain("没有匹配的工作台工具");
        await select("筛选开放状态", "未开放");
        expect(count()).toBe("共 1 项");
        expect(host.textContent).toContain("模特图");
        await act(async () => [...host.querySelectorAll("button")].find((button) => button.textContent === "清除筛选")!.click());
        expect(count()).toBe("共 4 项");
        expect(get).toHaveBeenCalledTimes(1);
    } finally {
        await act(async () => root.unmount());
        router.dispose();
        host.remove();
        get.mockRestore();
    }
});

test("工具页签支持直达、前进后退，切换时保留其他参数并请求对应类型", async () => {
    const requests: string[] = [];
    const get = spyOn(http, "get").mockImplementation(async (path, options) => {
        if (path === "/admin/workbench/media-parse") {
            requests.push("parse");
            return { settings: { endpoint: "", priceMicrocredits: 0, rules: [] }, platforms: [], hasKey: false, creditsEnabled: false };
        }
        if (path !== "/admin/workbench/tools") throw new Error(`意外请求 ${path}`);
        requests.push(options?.params?.kind);
        return { tools: [] };
    });
    const router = createMemoryRouter([{ path: "/admin/workbench-tools", element: <WorkbenchToolsPage /> }], { initialEntries: ["/admin/workbench-tools?view=video&keep=1"] });
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const client = new QueryClient();
    const tab = (label: string) => [...host.querySelectorAll<HTMLElement>('[role="tab"]')].find((item) => item.textContent === label)!;
    const check = (label: string, view: string | null) => {
        const params = new URLSearchParams(router.state.location.search);
        expect(params.get("keep")).toBe("1");
        expect(params.get("view")).toBe(view);
        expect(tab(label)?.getAttribute("aria-selected")).toBe("true");
    };
    try {
        await act(async () =>
            root.render(
                <ConfigProvider theme={{ token: { motion: false } }}>
                    <App>
                        <QueryClientProvider client={client}>
                            <RouterProvider router={router} />
                        </QueryClientProvider>
                    </App>
                </ConfigProvider>,
            ),
        );
        expect(requests).toEqual(["video"]);
        check("视频生成", "video");
        await act(async () => tab("素材解析").click());
        check("素材解析", "parse");
        expect(host.querySelector("#media-parser-endpoint")).toBeTruthy();
        await act(async () => tab("图片生成").click());
        check("图片生成", null);
        expect(requests).toEqual(["video", "parse", "image"]);
        await act(async () => router.navigate(-1));
        check("素材解析", "parse");
        await act(async () => router.navigate(1));
        check("图片生成", null);
        await act(async () => router.navigate("?view=unknown&keep=1"));
        check("图片生成", "unknown");
    } finally {
        await act(async () => root.unmount());
        router.dispose();
        client.clear();
        host.remove();
        get.mockRestore();
    }
});
