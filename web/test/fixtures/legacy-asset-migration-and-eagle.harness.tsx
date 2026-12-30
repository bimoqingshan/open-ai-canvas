import { afterAll, expect, test } from "bun:test";
import { Window } from "happy-dom";
import localforage from "localforage";
import type { InternalAxiosRequestConfig } from "axios";
import type { ImageAsset } from "@/stores/use-asset-store";

const dom = new Window({ url: "http://localhost/plugins/eagle" });
Object.assign(globalThis, {
    window: dom,
    document: dom.document,
    navigator: dom.navigator,
    HTMLElement: dom.HTMLElement,
    HTMLBodyElement: dom.HTMLBodyElement,
    HTMLHtmlElement: dom.HTMLHtmlElement,
    Element: dom.Element,
    Node: dom.Node,
    SVGElement: dom.SVGElement,
    ShadowRoot: dom.ShadowRoot,
    ResizeObserver: dom.ResizeObserver,
    FileReader: dom.FileReader,
    getComputedStyle: dom.getComputedStyle.bind(dom),
    IS_REACT_ACT_ENVIRONMENT: true,
});
const disk = new Map<string, string>();
localforage.getItem = (async (key: string) => disk.get(key) ?? null) as typeof localforage.getItem;
localforage.setItem = (async (key: string, value: string) => {
    disk.set(key, value);
    return value;
}) as typeof localforage.setItem;
localforage.removeItem = async (key: string) => {
    disk.delete(key);
};

const { apiClient } = await import("@/services/api/request");
const { downloadEagleItem } = await import("@/services/api/eagle");
const { inlineMediaUploadIdentity } = await import("@/services/user-data-sync-media");
const { setActiveUserScope, scopedStorageKey } = await import("@/lib/user-scope");
const { localForageStorageForScope } = await import("@/lib/localforage-storage");
const { ASSET_STORE_KEY, useAssetStore, flushAssetStorePersistence } = await import("@/stores/use-asset-store");
afterAll(() => dom.happyDOM.abort());

async function waitFor(ready: () => boolean) {
    for (let i = 0; i < 200; i++) {
        if (ready()) return;
        await Bun.sleep(5);
    }
    throw new Error("异步操作未按期完成");
}
function success(config: InternalAxiosRequestConfig, data: unknown) {
    return { config, data, headers: {}, status: 200, statusText: "OK" };
}
const original = "data:image/png;base64,YQ==";
const replacement = "data:image/png;base64,Yg==";
function image(id: string, dataUrl = original): ImageAsset {
    return { id, kind: "image", title: id, coverUrl: dataUrl, tags: [], createdAt: "2026-01-01", updatedAt: "2026-01-01", data: { dataUrl, width: 16, height: 9, bytes: 1, mimeType: "image/png" } };
}
function seed(scope: string, assets: ImageAsset[]) {
    disk.set(scopedStorageKey(ASSET_STORE_KEY, scope), JSON.stringify({ version: 0, state: { assets } }));
}
async function stored(scope: string) {
    return JSON.parse((await localForageStorageForScope(scope).getItem(ASSET_STORE_KEY))!).state.assets as ImageAsset[];
}

test("素材库先恢复，重复读取只迁移一次，保留并发编辑、删除和独立封面", async () => {
    const scope = "migration";
    setActiveUserScope(scope);
    const assets = [image("rename"), image("replace"), image("remove"), { ...image("cover"), coverUrl: "/custom.png" }, image("other-tab"), image("removed-elsewhere")];
    seed(scope, assets);
    const release = Promise.withResolvers<void>();
    const requests: InternalAxiosRequestConfig[] = [];
    apiClient.defaults.adapter = async (config) => {
        requests.push(config);
        await release.promise;
        return success(config, { code: 0, data: { resource: { id: "migrated" } } });
    };
    try {
        await useAssetStore.persist.rehydrate();
        expect(useAssetStore.getState().hydrated).toBe(true);
        expect(useAssetStore.getState().assets[0]).toMatchObject(image("rename"));
        await useAssetStore.persist.rehydrate();
        await waitFor(() => requests.length > 0);
        expect(requests).toHaveLength(1);
        expect(requests[0].headers.get("X-Idempotency-Key")).toBe(await inlineMediaUploadIdentity(original));
        expect(requests[0].headers.get("X-Canvas-Expected-User")).toBe(scope);
        useAssetStore.getState().updateAsset("rename", { title: "新标题" });
        useAssetStore.getState().updateAsset("replace", { data: image("replace", replacement).data, coverUrl: replacement });
        await useAssetStore.getState().removeAsset("remove");
        seed(scope, [{ ...assets[0], tags: ["另一页的标签"] }, assets[1], assets[2], { ...assets[3], title: "另一页的标题" }, image("other-tab", replacement)]);
    } finally {
        release.resolve();
    }
    await waitFor(() => (useAssetStore.getState().assets[0] as ImageAsset).data.storageKey === "resource:migrated");
    await flushAssetStorePersistence();
    expect(requests).toHaveLength(1);
    const saved = await stored(scope);
    expect(saved.map((asset) => asset.id)).toEqual(["rename", "replace", "cover", "other-tab"]);
    expect(saved[0]).toMatchObject({ title: "新标题", tags: ["另一页的标签"], data: { storageKey: "resource:migrated" } });
    expect(saved[0].coverUrl).toBe(saved[0].data.dataUrl);
    expect(saved[1]).toMatchObject({ coverUrl: replacement, data: { dataUrl: replacement } });
    expect(saved[1].data.storageKey).toBeUndefined();
    expect(saved[2]).toMatchObject({ title: "另一页的标题", coverUrl: "/custom.png", data: { storageKey: "resource:migrated" } });
    expect(saved[3]).toMatchObject(image("other-tab", replacement));
    expect(saved[3].data.storageKey).toBeUndefined();
});

test("单张上传失败保留内嵌原图，其余图片照常迁移", async () => {
    const scope = "partial";
    setActiveUserScope(scope);
    seed(scope, [image("bad"), image("ok", replacement), image("empty", "data:image/png;base64,")]);
    const failure = await inlineMediaUploadIdentity(original);
    let uploads = 0;
    apiClient.defaults.adapter = async (config) => {
        uploads++;
        if (config.headers.get("X-Idempotency-Key") === failure) throw new Error("上传中断");
        return success(config, { code: 0, data: { resource: { id: "good" } } });
    };
    await useAssetStore.persist.rehydrate();
    await waitFor(() => (useAssetStore.getState().assets[1] as ImageAsset).data.storageKey === "resource:good");
    await flushAssetStorePersistence();
    const saved = await stored(scope);
    expect(saved[0]).toMatchObject(image("bad"));
    expect(saved[1].data.storageKey).toBe("resource:good");
    expect(saved[2]).toMatchObject(image("empty", "data:image/png;base64,"));
    expect(uploads).toBe(2);
});

test("迁移不妨碍切换账号，旧会话响应不会覆盖同 ID 的新记录", async () => {
    setActiveUserScope("previous");
    seed("previous", [image("same-id")]);
    const release = Promise.withResolvers<void>();
    let request: InternalAxiosRequestConfig | undefined;
    apiClient.defaults.adapter = async (config) => {
        request = config;
        await release.promise;
        return success(config, { code: 0, data: { resource: { id: "old-account" } } });
    };
    try {
        await useAssetStore.persist.rehydrate();
        await waitFor(() => !!request);
        await flushAssetStorePersistence();
        setActiveUserScope("next");
        seed("next", [image("same-id", "/new.png")]);
        await useAssetStore.persist.rehydrate();
        expect(request?.signal?.aborted).toBe(true);
    } finally {
        release.resolve();
    }
    await Bun.sleep(0);
    await flushAssetStorePersistence();
    expect(useAssetStore.getState().assets[0]).toMatchObject(image("same-id", "/new.png"));
    expect((await stored("next"))[0]).toMatchObject(image("same-id", "/new.png"));
    expect((await stored("previous"))[0]).toMatchObject(image("same-id"));
});

test("Eagle 原件走同一会话，支持主动取消和切号中断，保留接口错误与非 JSON 兜底", async () => {
    const base = "http://localhost:41595";
    const file = new Blob(["original"]);
    setActiveUserScope("eagle");
    apiClient.defaults.adapter = async (config) => {
        expect(config.url).toBe("/plugins/eagle/items/one%2Ftwo/file");
        expect(config.params).toEqual({ baseUrl: base });
        expect(config.headers.get("X-Canvas-Expected-User")).toBe("eagle");
        expect(config.responseType).toBe("blob");
        return success(config, file);
    };
    expect(await downloadEagleItem("one/two", base)).toBe(file);
    for (const [body, message] of [
        ['{"msg":"原件已移动"}', "原件已移动"],
        ["<html>bad gateway</html>", "读取 Eagle 素材失败"],
    ]) {
        apiClient.defaults.adapter = async () => {
            throw { isAxiosError: true, response: { status: 404, data: new Blob([body]) } };
        };
        await expect(downloadEagleItem("one", base)).rejects.toMatchObject({ message, status: 404 });
    }
    for (const switchUser of [false, true]) {
        const controller = new AbortController();
        let request: InternalAxiosRequestConfig | undefined;
        const release = Promise.withResolvers<void>();
        apiClient.defaults.adapter = async (config) => {
            request = config;
            await release.promise;
            return success(config, file);
        };
        const result = downloadEagleItem("file", base, controller.signal);
        await waitFor(() => !!request);
        if (switchUser) setActiveUserScope("eagle-next");
        else controller.abort();
        release.resolve();
        expect(request?.signal?.aborted).toBe(true);
        await expect(result).rejects.toMatchObject({ name: "AbortError" });
    }
});

test("Eagle 页面仅在查询成功后显示空目录，批量写入显示文件和进度", async () => {
    const { act } = await import("react");
    const { createRoot } = await import("react-dom/client");
    const { MemoryRouter } = await import("react-router");
    const { App, ConfigProvider } = await import("antd");
    const { EAGLE_PLUGIN_ID } = await import("@/lib/plugins/builtin/eagle");
    const { usePluginStore } = await import("@/stores/use-plugin-store");
    const { default: EagleLibraryPage } = await import("@/pages/plugins/eagle");
    await usePluginStore.persist.rehydrate();
    usePluginStore.setState({ hydrated: true, runtimeStatuses: { [EAGLE_PLUGIN_ID]: "enabled" } });
    let fail = true;
    let uploaded = 0;
    const release = Promise.withResolvers<void>();
    apiClient.defaults.adapter = async (config) => {
        if (config.method === "post") {
            if (++uploaded === 2) await release.promise;
            return success(config, { code: 0, data: { item: { id: "file" } } });
        }
        if (fail) return success(config, { code: 1, msg: "Eagle 未启动" });
        return success(config, { code: 0, data: { items: [], library: { folders: [] } } });
    };
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    try {
        await act(async () => {
            root.render(
                <MemoryRouter>
                    <ConfigProvider theme={{ token: { motion: false } }}>
                        <App>
                            <EagleLibraryPage />
                        </App>
                    </ConfigProvider>
                </MemoryRouter>,
            );
        });
        expect(host.querySelector('[role="alert"]')?.textContent).toContain("Eagle 未启动");
        expect(host.textContent).not.toContain("当前 Eagle 文件夹没有文件");
        expect(host.textContent).not.toContain("Eagle 中还没有文件夹");
        fail = false;
        await act(async () => host.querySelector<HTMLButtonElement>('[role="alert"] button')!.click());
        expect(host.textContent).toContain("当前 Eagle 文件夹没有文件");
        expect(host.textContent).toContain("Eagle 中还没有文件夹");
        expect(host.querySelector('input[aria-label="搜索 Eagle 素材"]')).not.toBeNull();
        const folders = host.querySelector('aside[aria-label="Eagle 文件夹"]')!;
        const toggle = folders.querySelector<HTMLButtonElement>("button[aria-controls]")!;
        const folderList = () => document.getElementById(toggle.getAttribute("aria-controls")!);
        expect(folderList()?.textContent).toContain("Eagle 中还没有文件夹");
        await act(async () => toggle.click());
        expect(toggle.getAttribute("aria-expanded")).toBe("false");
        expect(folderList()?.hidden).toBe(true);
        await act(async () => toggle.click());
        expect(toggle.getAttribute("aria-expanded")).toBe("true");
        expect(folderList()?.hidden).toBe(false);
        const input = host.querySelector<HTMLInputElement>('input[type="file"]')!;
        Object.defineProperty(input, "files", { value: ["first.png", "second.png"].map((name) => new dom.File(["abc"], name, { type: "image/png" })) });
        await act(async () => {
            input.dispatchEvent(new dom.Event("change", { bubbles: true }));
            await waitFor(() => uploaded === 2);
        });
        expect(host.querySelector('[role="status"]')?.textContent).toContain("2/2：second.png");
        await act(async () => release.resolve());
        expect(host.textContent).not.toContain("2/2：second.png");
    } finally {
        release.resolve();
        await act(async () => root.unmount());
        host.remove();
    }
});
