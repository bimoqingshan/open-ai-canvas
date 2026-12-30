import { afterAll, afterEach, beforeEach, expect, test } from "bun:test";
import { Window } from "happy-dom";
import type { Asset } from "@/stores/use-asset-store";
import type { CanvasNodeData } from "@/types/canvas";
import type { InsertAssetPayload } from "@/lib/canvas/asset-insert-payloads";

const team = process.env.CANVAS_WORKSPACE_TEST_SPACE === "team";
const dom = new Window({ url: team ? "http://localhost/teams/team-1/canvas/test" : "http://localhost/canvas/test" });
for (const [key, value] of Object.entries({
    window: dom,
    document: dom.document,
    navigator: dom.navigator,
    localStorage: dom.localStorage,
    sessionStorage: dom.sessionStorage,
    HTMLElement: dom.HTMLElement,
    HTMLInputElement: dom.HTMLInputElement,
    SVGElement: dom.SVGElement,
    Element: dom.Element,
    Node: dom.Node,
    Event: dom.Event,
    MouseEvent: dom.MouseEvent,
    CustomEvent: dom.CustomEvent,
    ShadowRoot: dom.ShadowRoot,
    MutationObserver: dom.MutationObserver,
    ResizeObserver: dom.ResizeObserver,
    requestAnimationFrame: dom.requestAnimationFrame.bind(dom),
    cancelAnimationFrame: dom.cancelAnimationFrame.bind(dom),
    getComputedStyle: dom.getComputedStyle.bind(dom),
    IS_REACT_ACT_ENVIRONMENT: true,
}))
    Object.defineProperty(globalThis, key, { configurable: true, writable: true, value });

// happy-dom 没有布局引擎，让真实虚拟列表拿到滚动容器和每一行的实测尺寸。
Object.defineProperties(dom.HTMLElement.prototype, {
    offsetWidth: { configurable: true, get: () => 320 },
    offsetHeight: {
        configurable: true,
        get() {
            return this.classList.contains("thin-scrollbar") ? 320 : 56;
        },
    },
});

const { act } = await import("react");
const { createRoot } = await import("react-dom/client");
const { App } = await import("antd");
const { MemoryRouter } = await import("react-router");
const { onlineManager, QueryClient, QueryClientProvider } = await import("@tanstack/react-query");
const { apiClient, ApiError } = await import("@/services/api/request");
const { useAssetStore, withAssetStorePersistenceSuppressed } = await import("@/stores/use-asset-store");
const { useUserStore } = await import("@/stores/use-user-store");
const { setActiveUserScope } = await import("@/lib/user-scope");
const { CanvasNodeType } = await import("@/types/canvas");
const { CanvasWorkspacePanel } = await import("@/components/canvas/canvas-workspace-panel");
const { assetPickerSelectionToInsertPayloads } = await import("@/lib/canvas/asset-insert-payloads");
const { officialAssetToPickerItem } = await import("@/components/assets/asset-library-picker-modal");

const noop = () => {};
const stamp = "2026-01-01T00:00:00.000Z";
const base = { coverUrl: "", tags: ["剧本"], createdAt: stamp, updatedAt: stamp };
const cached: Asset = { ...base, id: "cached", kind: "text", category: "material", title: "缓存台词", data: { content: "缓存内容" } };
const character: Asset = { ...base, id: "actor", kind: "entity", category: "character", title: "阿岚", data: { definition: {} } };
const certified: Asset = { ...base, id: "portrait", kind: "image", category: "ark", title: "认证形象", data: { dataUrl: "data:image/png;base64,iVBORw0KGgo=", width: 100, height: 100, bytes: 8, mimeType: "image/png" } };
const official = { id: "voice", title: "旁白", mediaType: "audio" as const, category: "material" as const, durationMs: 4600, size: 4096, tags: [], coverStorageKey: "resource:cover" };
const inserted: InsertAssetPayload[] = [];
const onInsert = async (payloads: InsertAssetPayload[]) => {
    inserted.push(...payloads);
};
let root: ReturnType<typeof createRoot>;
let host: HTMLDivElement;
let client: InstanceType<typeof QueryClient>;
const originalAdapter = apiClient.defaults.adapter;

function switchUser(id: string, assets: Asset[]) {
    setActiveUserScope(id);
    withAssetStorePersistenceSuppressed(() => useAssetStore.setState({ assets, hydrated: true }));
    useUserStore.setState({ user: { id, username: id, displayName: id, role: "user", status: "active" }, hydrated: true });
}

beforeEach(() => {
    switchUser("first", [cached, { ...cached, id: "archive", title: "已归档", status: "archived" }, character, certified]);
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    inserted.length = 0;
    apiClient.defaults.adapter = async (config) => {
        throw new Error("意外请求 " + config.url);
    };
});
afterEach(async () => {
    await act(async () => root.unmount());
    client.clear();
    host.remove();
    onlineManager.setOnline(true);
});
afterAll(async () => {
    apiClient.defaults.adapter = originalAdapter;
    await dom.happyDOM.abort();
});

async function renderPanel(nodes?: CanvasNodeData[], onClose = noop) {
    await act(async () =>
        root.render(
            <MemoryRouter>
                <QueryClientProvider client={client}>
                    <App>
                        <main className="canvas-main-with-workspace">
                            <CanvasWorkspacePanel
                                tab={nodes ? "nodes" : "assets"}
                                heading={null}
                                projectId="test"
                                nodes={nodes ?? []}
                                selectedNodeIds={new Set()}
                                open
                                onOpen={noop}
                                onClose={onClose}
                                onInsertAssets={onInsert}
                                onFocus={noop}
                                onAssets={noop}
                            />
                        </main>
                    </App>
                </QueryClientProvider>
            </MemoryRouter>,
        ),
    );
    await settle(() => Boolean(host.querySelector(nodes ? '[role="option"]' : '[aria-label="刷新资产"]')));
}

async function settle(ready: () => boolean = () => client.isFetching() === 0) {
    const timeout = performance.now() + 3000;
    do {
        await act(async () => Bun.sleep(16));
    } while (!ready() && performance.now() < timeout);
    expect(ready(), host.textContent ?? "").toBe(true);
}
async function click(label: string) {
    const find = () => [...host.querySelectorAll("button")].find((item) => item.getAttribute("aria-label") === label || item.textContent?.trim() === label);
    if (!find()) await settle(() => Boolean(find()));
    const button = find();
    expect(button, label).toBeDefined();
    await act(async () => button!.click());
    await settle();
}
async function select(label: string, title: string) {
    const input = host.querySelector<HTMLElement>(`[aria-label="${label}"]`)!;
    await act(async () => input.dispatchEvent(new MouseEvent("mousedown", { bubbles: true })));
    const option = [...document.querySelectorAll<HTMLElement>(".ant-select-dropdown:not(.ant-select-dropdown-hidden) .ant-select-item-option")].find((item) => item.textContent?.trim() === title);
    expect(option, title).toBeDefined();
    await act(async () => option!.click());
    await settle();
}
async function enterSearch(input: HTMLInputElement, text: string) {
    await act(async () => {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, text);
        input.dispatchEvent(new Event("input", { bubbles: true }));
    });
}

test("离线浏览只使用已恢复的个人空间缓存，切号清空旧列表", async () => {
    onlineManager.setOnline(false);
    await renderPanel();
    if (team) {
        expect(host.textContent).toContain("连接中断，请联网后重试");
        expect(host.textContent).not.toContain(cached.title);
        expect(host.textContent).not.toContain("方舟认证");
        return;
    }
    expect(host.textContent).toContain("本账号缓存");
    expect(host.textContent).toContain(cached.title);
    expect(host.textContent).not.toContain("已归档");
    expect(host.textContent).not.toContain(character.title);
    expect(host.textContent).not.toContain(certified.title);
    await click("方舟认证");
    expect(host.textContent).toContain(certified.title);
    expect(host.textContent).not.toContain(cached.title);
    await select("素材类型", "音频");
    expect(host.textContent).not.toContain(certified.title);
    expect(host.querySelector('[data-kind="no-results"]')).toBeNull();
    await click("清除筛选");
    expect(host.textContent).toContain(certified.title);
    await click("素材");
    await click("预览素材：缓存台词");
    expect(document.body.textContent).toContain("缓存内容");
    await act(async () => switchUser("second", [{ ...cached, id: "other", title: "另一段台词" }]));
    expect(document.body.textContent).not.toContain("缓存内容");
    expect(host.textContent).not.toContain(cached.title);
    expect(host.textContent).toContain("另一段台词");
    await click("官方素材");
    expect(host.textContent).not.toContain("另一段台词");
});

if (!team) {
    test("从官方素材切到方舟认证只请求个人素材，可直接插入且切回普通分类恢复来源选项", async () => {
        const requests: string[] = [];
        apiClient.defaults.adapter = async (config) => {
            requests.push(`${config.url}:${config.params.category}`);
            const assets = config.params.category === "ark" ? [certified] : [];
            return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data: { items: [], assets, total: assets.length }, msg: "ok" } };
        };
        await renderPanel();
        await click("官方素材");
        await click("方舟认证");
        expect(host.querySelector('[aria-label="资产来源"] [aria-selected="true"]')?.textContent).toBe("个人资产");
        expect(host.textContent).not.toContain("官方素材");
        await click("插入画布：认证形象");
        expect(requests.filter((request) => request.endsWith(":ark"))).toEqual(["/assets:ark"]);
        expect(inserted).toHaveLength(1);
        expect(inserted[0]).toMatchObject({ kind: "image", assetId: certified.id, title: certified.title, dataUrl: certified.data.dataUrl });
        await click("道具");
        await settle(() => Boolean(host.querySelector('[data-kind="first-use"]')));
        expect(host.textContent).toContain("官方素材");
        expect(host.textContent).toContain("这个分类还没有素材");
        expect(host.querySelector('[data-kind="no-results"]')).toBeNull();
    });

    test("筛空状态可同时清除关键词和类型，保留当前来源和分类并回到搜索框", async () => {
        const requests: { category: string; q?: string; mediaType?: string }[] = [];
        apiClient.defaults.adapter = async (config) => {
            if (config.url === "/official-assets") requests.push(config.params);
            const items = config.params.q ? [] : [official];
            return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data: { items, assets: [], total: items.length }, msg: "ok" } };
        };
        await renderPanel();
        await click("道具");
        await click("官方素材");
        await select("素材类型", "音频");
        const input = host.querySelector<HTMLInputElement>('input[aria-label="搜索资产名称或标签"]')!;
        await enterSearch(input, "  雨声  ");
        await settle(() => Boolean(host.querySelector('[data-kind="no-results"]')?.textContent?.includes("雨声")));
        expect(requests.at(-1)).toMatchObject({ category: "prop", q: "雨声", mediaType: "audio" });
        const count = requests.length;
        await act(async () => host.querySelector<HTMLButtonElement>('[data-kind="no-results"] button')!.click());
        await settle(() => requests.length > count && Boolean(host.textContent?.includes(official.title)));
        expect(requests).toHaveLength(count + 1);
        expect(requests.at(-1)?.category).toBe("prop");
        expect(requests.at(-1)?.q).toBeUndefined();
        expect(requests.at(-1)?.mediaType).toBeUndefined();
        expect(input.value).toBe("");
        expect(document.activeElement).toBe(input);
    });

    test("输入法取消不关闭资产栏，Esc 先清除未提交的关键词和类型，再关闭侧栏", async () => {
        let closed = 0;
        apiClient.defaults.adapter = async (config) => {
            const assets = config.params.kind ? [] : [cached];
            return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data: { assets, total: assets.length }, msg: "ok" } };
        };
        await renderPanel(undefined, () => {
            closed++;
        });
        await select("素材类型", "图片");
        await settle(() => Boolean(host.querySelector('[data-kind="no-results"]')));
        const input = host.querySelector<HTMLInputElement>('input[aria-label="搜索资产名称或标签"]')!;
        const escape = async (isComposing = false) => {
            const event = new dom.KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true, isComposing });
            await act(async () => {
                input.dispatchEvent(event as unknown as KeyboardEvent);
            });
            return event.defaultPrevented;
        };
        await enterSearch(input, "yu");
        expect(await escape(true)).toBe(false);
        expect(input.value).toBe("yu");
        expect(closed).toBe(0);
        expect(await escape()).toBe(true);
        await settle(() => Boolean(host.textContent?.includes(cached.title)));
        expect(input.value).toBe("");
        expect(closed).toBe(0);
        await escape();
        expect(closed).toBe(1);
    });

    test("工作台不请求不能直引的官方素材，画布仍可直接引用", async () => {
        const { WorkbenchAssetPicker } = await import("@/pages/workbench/workbench-asset-picker");
        const { AssetPickerModal } = await import("@/components/canvas/asset-picker-modal");
        let officialReads = 0;
        apiClient.defaults.adapter = async (config) => {
            if (config.url === "/official-assets") officialReads++;
            return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data: { items: [], assets: [], total: 0 }, msg: "" } };
        };
        const renderPicker = async (canvas: boolean) => {
            await act(async () =>
                root.render(
                    <MemoryRouter>
                        <QueryClientProvider client={client}>
                            <App>{canvas ? <AssetPickerModal open onInsert={onInsert} onClose={noop} /> : <WorkbenchAssetPicker open accept={["image"]} maxCount={1} onPick={noop} onClose={noop} />}</App>
                        </QueryClientProvider>
                    </MemoryRouter>,
                ),
            );
            await settle();
        };
        await renderPicker(false);
        expect(document.querySelector(".asset-picker-source-tabs")?.textContent).not.toContain("官方素材");
        expect(officialReads).toBe(0);
        await renderPicker(true);
        expect(document.querySelector(".asset-picker-source-tabs")?.textContent).toContain("官方素材");
        expect(officialReads).toBeGreaterThan(0);
    });

    test("超过 40 个节点仍能从末尾筛出角色，虚拟列表支持名称、创建和更新时间排序", async () => {
        const nodes: CanvasNodeData[] = Array.from({ length: 46 }, (_, i) => ({
            id: String(i),
            type: CanvasNodeType.Text,
            title: "镜头 " + (i + 1),
            width: 100,
            height: 80,
            position: { x: 0, y: i * 100 },
            createdAt: new Date(Date.parse(stamp) - i * 1000).toISOString(),
            updatedAt: new Date(Date.parse(stamp) + i * 1000).toISOString(),
            metadata: i === 0 ? { workflowKind: "character", characterAssetId: "actor" } : {},
        }));
        await renderPanel(nodes);
        const first = () => host.querySelector('[role="option"] [title]')?.getAttribute("title");
        expect(first()).toBe("镜头 46");
        expect(host.querySelectorAll('[role="option"]').length).toBeLessThan(46);
        await select("按节点类型筛选", "角色卡");
        expect(first()).toBe("镜头 1");
        expect(host.textContent).toContain("找到 1 个节点");
        await select("按节点类型筛选", "全部类型");
        await select("节点排序", "名称升序");
        expect([...host.querySelectorAll('[role="option"] [title^="镜头"]')].slice(0, 2).map((node) => node.getAttribute("title"))).toEqual(["镜头 1", "镜头 2"]);
        await select("节点排序", "最近创建");
        expect(first()).toBe("镜头 1");
        await select("节点排序", "最近更新");
        expect(first()).toBe("镜头 46");
    });

    test("官方音频按音频筛选，侧栏和弹窗使用引用资源键并拒绝失效引用", async () => {
        const requests: string[] = [];
        let storageKey = "resource:audio";
        apiClient.defaults.adapter = async (config) => {
            const reply = (data: unknown) => ({ config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data, msg: "ok" } });
            if (config.url === "/assets") return reply({ assets: [], total: 0 });
            if (config.url === "/official-assets") {
                requests.push(config.params.mediaType);
                return reply({ items: [official], total: 1 });
            }
            if (config.url === "/official-assets/voice/reference") return reply({ officialAssetId: "voice", title: "旁白录音", mediaType: "audio", storageKey });
            throw new Error("意外请求 " + config.url);
        };
        await renderPanel();
        await click("官方素材");
        await select("素材类型", "音频");
        expect(requests.at(-1)).toBe("audio");
        await click("插入画布：旁白");
        expect(inserted).toEqual([{ kind: "audio", title: "旁白录音", storageKey, officialAssetId: "voice", durationMs: 4600, bytes: 4096, url: "" }]);
        const item = officialAssetToPickerItem(official as Parameters<typeof officialAssetToPickerItem>[0]);
        expect(await assetPickerSelectionToInsertPayloads([item.id], [item])).toEqual(inserted);
        const imageOnly = officialAssetToPickerItem({ ...item.officialAsset!, mediaType: "image" });
        await expect(assetPickerSelectionToInsertPayloads([imageOnly.id], [imageOnly])).rejects.toThrow("音频资源不可用");
        storageKey = "";
        await expect(assetPickerSelectionToInsertPayloads([item.id], [item])).rejects.toThrow("音频资源不可用");
    });

    test("个人角色卡读取当前版本的形象、设定、声音与样本，切号后的旧请求不能插入", async () => {
        let release: (() => void) | undefined;
        apiClient.defaults.adapter = async (config) => {
            const reply = (data: unknown) => ({ config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data, msg: "ok" } });
            if (config.url === "/assets") return reply({ assets: config.params.category === "character" ? [character] : [], total: 1 });
            if (config.url !== "/characters/actor") throw new Error("意外请求 " + config.url);
            if (inserted.length)
                await new Promise<void>((resolve) => {
                    release = resolve;
                });
            return reply({
                asset: character,
                character: {
                    versionId: "v2",
                    definition: { aliases: ["岚"] },
                    visualStatus: "ready",
                    voiceStatus: "ready",
                    representations: [{ role: "primary", resourceId: "avatar" }],
                    voice: { profile: { name: "清音", sampleResourceId: "voice-sample", provider: "test", language: "zh", timbre: "亮" }, instructions: "低声" },
                },
            });
        };
        await renderPanel();
        await click("角色");
        await click("插入画布：阿岚");
        expect(inserted[0]).toMatchObject({
            kind: "character",
            versionId: "v2",
            aliases: ["岚"],
            coverUrl: expect.stringContaining("avatar"),
            voiceName: "清音",
            voiceSampleResourceId: "voice-sample",
            voiceInstructions: "低声",
            voiceProfile: { timbre: "亮" },
        });
        await click("插入画布：阿岚");
        expect(release).toBeDefined();
        await act(async () => {
            switchUser("second", []);
            release!();
        });
        await settle();
        expect(inserted).toHaveLength(1);
    });

    test("断网保留当前已加载列表和本地素材，已在本地归档的素材从旧分页中移除", async () => {
        const remote = { ...cached, id: "remote", title: "只在本页加载" };
        const archive = { ...cached, id: "archive", title: "过期分页素材" };
        apiClient.defaults.adapter = async (config) => ({ config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data: { assets: [remote, archive], total: 2 }, msg: "ok" } });
        await renderPanel();
        await settle(() => Boolean(host.textContent?.includes(archive.title)));
        await act(async () => onlineManager.setOnline(false));
        expect(host.textContent).toContain("本账号缓存");
        expect(host.textContent).toContain(remote.title);
        expect(host.textContent).toContain(cached.title);
        expect(host.textContent).not.toContain(archive.title);
    });

    test("权限拒绝清除旧结果和打开的预览，不能显示同账号缓存", async () => {
        let denied = false;
        apiClient.defaults.adapter = async (config) => {
            if (denied) throw new ApiError("拒绝", { status: 403 });
            return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data: { assets: [{ ...cached, title: "已加载台词" }], total: 1 }, msg: "ok" } };
        };
        await renderPanel();
        await click("预览素材：已加载台词");
        denied = true;
        await act(async () => client.invalidateQueries({ queryKey: ["canvas-workspace-assets"] }));
        await settle();
        await act(async () => onlineManager.setOnline(false));
        expect(host.textContent).toContain("暂无权限");
        expect(document.body.textContent).not.toContain("已加载台词");
        expect(document.body.textContent).not.toContain("缓存内容");
        expect(host.textContent).not.toContain(cached.title);
        await click("角色");
        expect(host.textContent).not.toContain(character.title);
        expect(host.textContent).toContain("暂无权限");
        await click("方舟认证");
        expect(host.textContent).not.toContain(certified.title);
        expect(host.textContent).toContain("暂无权限");
        await click("素材");
        denied = false;
        await act(async () => onlineManager.setOnline(true));
        await click("刷新资产");
        expect(host.textContent).toContain("已加载台词");
    });
}
