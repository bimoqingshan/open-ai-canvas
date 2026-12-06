import { afterAll, beforeEach, expect, test } from "bun:test";
import { Window } from "happy-dom";

// 图片加载失败不再留下透明空白：先强制重签一次原图地址自动重试，仍失败才显示「重新加载」。
const dom = new Window({ url: "http://localhost/" });
const failingUrls = new Set<string>();
const cameraPhoto = "https://cdn.example.com/camera-original.jpg";
class FakeImage {
    onload: ((event: Event) => void) | null = null;
    onerror: (() => void) | null = null;
    decoding = "async";
    complete = false;
    naturalWidth = 0;
    naturalHeight = 0;
    private current = "";
    get src() {
        return this.current;
    }
    set src(value: string) {
        this.current = value;
        queueMicrotask(() => {
            if (failingUrls.has(value)) return this.onerror?.();
            this.complete = true;
            this.naturalWidth = value === cameraPhoto ? 7008 : value.endsWith("?variant=thumbnail") ? 384 : 1824;
            this.naturalHeight = value === cameraPhoto ? 3944 : value.endsWith("?variant=thumbnail") ? 512 : 1024;
            this.onload?.(new Event("load"));
        });
    }
    removeAttribute() {}
    decode() {
        return Promise.resolve();
    }
}
const originals = new Map<string, PropertyDescriptor | undefined>();
for (const [key, value] of Object.entries({
    window: dom,
    document: dom.document,
    navigator: dom.navigator,
    HTMLElement: dom.HTMLElement,
    Element: dom.Element,
    Node: dom.Node,
    SVGElement: dom.SVGElement,
    MouseEvent: dom.MouseEvent,
    FileReader: dom.FileReader,
    Image: FakeImage,
    devicePixelRatio: 2,
    localStorage: dom.localStorage,
    sessionStorage: dom.sessionStorage,
    getComputedStyle: dom.getComputedStyle.bind(dom),
    IS_REACT_ACT_ENVIRONMENT: true,
})) {
    originals.set(key, Object.getOwnPropertyDescriptor(globalThis, key));
    Object.defineProperty(globalThis, key, { configurable: true, writable: true, value });
}
const { act } = await import("react");
const { createRoot } = await import("react-dom/client");
const { apiClient } = await import("../src/services/api/request");
const { ImageContent, RetainedCanvasImage, useNodeResourceUrl } = await import("../src/components/canvas/canvas-node-media-content");
const { isCanvasImageActive, prepareCanvasImage, subscribeCanvasImageActivity } = await import("../src/services/canvas-image-loader");
const { primeResourceBlobCache } = await import("../src/services/resource-blob-cache");
const { getActiveUserScope, setActiveUserScope } = await import("../src/lib/user-scope");
const { canvasThemes } = await import("../src/lib/canvas-theme");
const { CanvasNodeType } = await import("../src/types/canvas");

const accessRequests: unknown[] = [];
let nextAccessUrl = "https://cdn.example.com/fresh.png";
const previousAdapter = apiClient.defaults.adapter;
apiClient.defaults.adapter = async (config) => {
    const payload = JSON.parse(String(config.data || "[]")) as Array<{ resourceId: string }>;
    accessRequests.push(...payload);
    const items = payload.map((item) => ({ access: { resourceId: item.resourceId, url: nextAccessUrl, delivery: "cdn", actualVariant: "original", requestedVariant: "original", issuedAt: new Date().toISOString() } }));
    return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data: { items } } };
};

afterAll(() => {
    apiClient.defaults.adapter = previousAdapter;
    dom.happyDOM.abort();
    for (const [key, value] of originals) {
        if (value) Object.defineProperty(globalThis, key, value);
        else Reflect.deleteProperty(globalThis, key);
    }
});

beforeEach(() => {
    failingUrls.clear();
    accessRequests.length = 0;
    nextAccessUrl = "https://cdn.example.com/fresh.png";
});

const settle = async () => {
    for (let index = 0; index < 8; index += 1) await act(() => new Promise((resolve) => setTimeout(resolve, 20)));
};

async function mount(props: { src: string; storageKey?: string; accessFailed?: boolean; identity: string }) {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    await act(async () => {
        root.render(<RetainedCanvasImage {...props} fallbackSrc="" originalSize={{}} fitToImage={() => {}} className="" loading={false} theme={canvasThemes.dark} />);
    });
    await settle();
    return { host, unmount: () => act(() => root.unmount()) };
}

test("首次地址失败时强制重签原图地址并自动重试一次", async () => {
    failingUrls.add("https://cdn.example.com/stale.png");
    const view = await mount({ identity: "a", src: "https://cdn.example.com/stale.png", storageKey: "resource:r1" });
    expect(view.host.querySelector("img")?.getAttribute("src")).toBe("https://cdn.example.com/fresh.png");
    expect(view.host.querySelector(".canvas-image-state")).toBeNull();
    expect(accessRequests).toHaveLength(1);
    await view.unmount();
});

test("重签后仍失败显示可重试的失败态，点击重新加载后恢复显示", async () => {
    // 加载器会缓存已解码图片，每个用例使用独立地址。
    nextAccessUrl = "https://cdn.example.com/fresh-b.png";
    failingUrls.add("https://cdn.example.com/stale-b.png");
    failingUrls.add(nextAccessUrl);
    const view = await mount({ identity: "b", src: "https://cdn.example.com/stale-b.png", storageKey: "resource:r2" });
    const error = view.host.querySelector('.canvas-image-state[data-state="error"]');
    expect(error?.textContent).toContain("图片暂时无法显示");
    expect(view.host.querySelector("img")?.getAttribute("src")).toBeNull();

    failingUrls.delete(nextAccessUrl);
    await act(async () => (view.host.querySelector(".canvas-image-state-retry") as HTMLButtonElement).click());
    await settle();
    expect(view.host.querySelector("img")?.getAttribute("src")).toBe(nextAccessUrl);
    expect(view.host.querySelector(".canvas-image-state")).toBeNull();
    expect(accessRequests).toHaveLength(2);
    await view.unmount();
});

test("访问地址换取失败且无回退时直接显示失败态，重试会重新换取地址", async () => {
    nextAccessUrl = "https://cdn.example.com/fresh-c.png";
    const view = await mount({ identity: "c", src: "", storageKey: "resource:r3", accessFailed: true });
    expect(view.host.querySelector('.canvas-image-state[data-state="error"]')).not.toBeNull();
    await act(async () => (view.host.querySelector(".canvas-image-state-retry") as HTMLButtonElement).click());
    await settle();
    expect(accessRequests).toHaveLength(1);
    expect(view.host.querySelector("img")?.getAttribute("src")).toBe(nextAccessUrl);
    await view.unmount();
});

test("尚无地址时用静态底板占位，而不是露出画布", async () => {
    const view = await mount({ identity: "d", src: "", storageKey: "resource:r4" });
    expect(view.host.querySelector('.canvas-image-state[data-state="idle"]')).not.toBeNull();
    expect(view.host.querySelector(".canvas-image-state-retry")).toBeNull();
    expect(accessRequests).toHaveLength(0);
    await view.unmount();
});

test("骨架微光只给占用下载并发位的图片，排队中的保持静止", async () => {
    // 让图片一直处于加载中，占满 4 个并发位后第 5 个只能排队。
    const hang = "https://cdn.example.com/hang-";
    const originalSetter = Object.getOwnPropertyDescriptor(FakeImage.prototype, "src")!;
    Object.defineProperty(FakeImage.prototype, "src", {
        configurable: true,
        get: originalSetter.get,
        set(value: string) {
            if (value.startsWith(hang)) return;
            originalSetter.set!.call(this, value);
        },
    });
    try {
        const views = [];
        for (let index = 0; index < 5; index += 1) views.push(await mount({ identity: `q${index}`, src: `${hang}${index}.png` }));
        const active = views.map((view) => view.host.querySelector(".canvas-image-skeleton")?.getAttribute("data-active"));
        expect(active.filter((value) => value === "true")).toHaveLength(4);
        expect(active[4]).toBeNull();
        for (const view of views) await view.unmount();
    } finally {
        Object.defineProperty(FakeImage.prototype, "src", originalSetter);
    }
});

test("非资源图片失败时不请求访问地址，直接显示失败态", async () => {
    failingUrls.add("https://provider.example.com/a.png");
    const view = await mount({ identity: "e", src: "https://provider.example.com/a.png" });
    expect(view.host.querySelector('.canvas-image-state[data-state="error"]')).not.toBeNull();
    expect(accessRequests).toHaveLength(0);
    await view.unmount();
});

test("图片下载只通知该地址的订阅者，共享下载只切换一次活动状态", async () => {
    const src = "https://cdn.example.com/activity.png";
    const signal = new AbortController().signal;
    const states: boolean[] = [];
    let unrelatedNotifications = 0;
    const stop = subscribeCanvasImageActivity(src, () => states.push(isCanvasImageActive(src)));
    const stopUnrelated = subscribeCanvasImageActivity(`${src}?different`, () => unrelatedNotifications++);
    try {
        const [first, second] = await Promise.all([prepareCanvasImage(src, signal), prepareCanvasImage(src, signal)]);
        expect(first).toBe(second);
        expect(states).toEqual([true, false]);
        expect(unrelatedNotifications).toBe(0);
    } finally {
        stop();
        stopUnrelated();
    }
});

test("上传后的 Blob 即时可见，缩略图解码后接管同一张图片", async () => {
    const storageKey = "resource:recent-upload";
    const previousScope = getActiveUserScope();
    const thumbnail = "https://cdn.example.com/recent-upload-thumbnail.png";
    const decodeGate = Promise.withResolvers<void>();
    const decode = FakeImage.prototype.decode;
    const adapter = apiClient.defaults.adapter;
    FakeImage.prototype.decode = function () {
        return this.src === thumbnail ? decodeGate.promise : decode.call(this);
    };
    apiClient.defaults.adapter = async (config) => {
        const requested = JSON.parse(String(config.data));
        expect(requested).toEqual([{ resourceId: "recent-upload", purpose: "display", variant: "thumbnail" }]);
        return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data: { items: [{ access: { url: thumbnail, delivery: "platform-local", actualVariant: "thumbnail" } }] } } };
    };
    function UploadedImage() {
        const { url, loading } = useNodeResourceUrl({ id: "recent-upload", title: "Upload", type: CanvasNodeType.Image, position: { x: 0, y: 0 }, width: 720, height: 400, metadata: { storageKey } }, true, "thumbnail");
        return <RetainedCanvasImage identity={storageKey} src={url} storageKey={storageKey} fallbackSrc="" originalSize={{}} fitToImage={() => {}} className="" loading={loading} theme={canvasThemes.dark} />;
    }
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    try {
        setActiveUserScope("canvas-image-upload-test");
        await primeResourceBlobCache(storageKey, new Blob(["original"], { type: "image/png" }));
        await act(() => root.render(<UploadedImage />));
        await settle();
        const image = host.querySelector("img");
        expect(image?.getAttribute("src")).toStartWith("blob:");
        await act(async () => decodeGate.resolve());
        await settle();
        expect(host.querySelector("img")).toBe(image);
        expect(image?.getAttribute("src")).toBe(thumbnail);
    } finally {
        decodeGate.resolve();
        await act(() => root.unmount());
        host.remove();
        FakeImage.prototype.decode = decode;
        apiClient.defaults.adapter = adapter;
        setActiveUserScope(previousScope === "guest" ? null : previousScope);
    }
});

const cameraNode = {
    id: "camera",
    title: "Camera photo",
    type: CanvasNodeType.Image,
    position: { x: 0, y: 0 },
    width: 720,
    height: 405,
    metadata: { content: cameraPhoto, naturalWidth: 7008, naturalHeight: 3944 },
};

test("未同步的相机照片只在画布卡片上显示 512px 的画面", async () => {
    const host = document.createElement("div");
    const root = createRoot(host);
    const getContext = dom.HTMLCanvasElement.prototype.getContext;
    const drawn: Array<{ src: string; width: number; height: number }> = [];
    dom.HTMLCanvasElement.prototype.getContext = (() => ({
        drawImage(image: HTMLImageElement, _x: number, _y: number, width: number, height: number) {
            drawn.push({ src: image.src, width, height });
        },
    })) as typeof getContext;
    try {
        const renderPhoto = (node: typeof cameraNode) => root.render(<ImageContent node={node} viewportScale={0.41} theme={canvasThemes.dark} />);
        await act(() => renderPhoto({ ...cameraNode, metadata: { ...cameraNode.metadata, naturalWidth: 0, naturalHeight: 0 } }));
        await settle();
        expect(host.querySelector("img")?.getAttribute("src")).toBe(cameraPhoto);
        await act(() => renderPhoto(cameraNode));
        await settle();
        expect(drawn).toEqual([{ src: cameraPhoto, width: 512, height: 288 }]);
        expect(host.querySelector('canvas[data-canvas-image-ready="true"]')?.width).toBe(512);
        expect(host.querySelector("img")?.getAttribute("src")).toBeNull();
        expect(accessRequests).toEqual([]);
    } finally {
        await act(() => root.unmount());
        dom.HTMLCanvasElement.prototype.getContext = getContext;
    }
});

test("相机照片等待后端补生成缩略图期间不显示原图", async () => {
    const host = document.createElement("div");
    const root = createRoot(host);
    const adapter = apiClient.defaults.adapter;
    const thumbnail = "https://cdn.example.com/camera-thumbnail.jpg";
    const refresh = Promise.withResolvers<string>();
    apiClient.defaults.adapter = async (config) => {
        const request = JSON.parse(String(config.data))[0];
        accessRequests.push(request);
        const initial = accessRequests.length === 1;
        const access = initial ? { url: cameraPhoto, actualVariant: "original", fallbackReason: "thumbnail_processing", refreshAt: new Date(Date.now() + 30).toISOString() } : { url: await refresh.promise, actualVariant: "thumbnail" };
        return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data: { items: [{ access: { ...access, delivery: "platform-local" } }] } } };
    };
    function CameraPreview() {
        const { url, loading } = useNodeResourceUrl({ ...cameraNode, metadata: { ...cameraNode.metadata, storageKey: "resource:pending-camera" } }, true, "thumbnail");
        return <output>{url || (loading ? "loading" : "")}</output>;
    }
    try {
        await act(() => root.render(<CameraPreview />));
        await settle();
        expect(host.textContent).toBe("loading");
        expect(accessRequests).toEqual(Array(2).fill({ resourceId: "pending-camera", purpose: "display", variant: "thumbnail" }));
        await act(() => refresh.resolve(thumbnail));
        await settle();
        expect(host.textContent).toBe(thumbnail);
    } finally {
        refresh.resolve(thumbnail);
        await act(() => root.unmount());
        apiClient.defaults.adapter = adapter;
    }
});

test("访客在 78% 浏览分享画布时，图片卡片请求缩略图并保留原图尺寸", async () => {
    const host = document.createElement("div");
    const root = createRoot(host);
    const { CanvasNodeActionContext } = await import("../src/components/canvas/canvas-node-action-context");
    const content = "/api/public/canvas-shares/test-share/resources/portrait/file";
    const portrait = { ...cameraNode, width: 390, height: 520, metadata: { content, naturalWidth: 2448, naturalHeight: 3264 } };
    let updated = portrait;
    try {
        await act(() =>
            root.render(
                <CanvasNodeActionContext.Provider
                    value={{
                        updateMediaNode: (_id, update) => {
                            updated = update(updated) as typeof portrait;
                        },
                    }}
                >
                    <ImageContent node={portrait} viewportScale={0.78} theme={canvasThemes.dark} />
                </CanvasNodeActionContext.Provider>,
            ),
        );
        await settle();
        expect(host.querySelector("img")?.getAttribute("src")).toBe(`${content}?variant=thumbnail`);
        expect(updated).toBe(portrait);
        expect(accessRequests).toEqual([]);
    } finally {
        await act(() => root.unmount());
    }
});

test("分享画布等待超大 JPEG 的缩略图时不加载原图", async () => {
    const host = document.createElement("div");
    const root = createRoot(host);
    const adapter = apiClient.defaults.adapter;
    const content = "/api/public/canvas-shares/test-share/resources/camera/file";
    const ready = Promise.withResolvers<void>();
    let calls = 0;
    apiClient.defaults.adapter = async (config) => {
        expect(config.url).toBe(content.slice("/api".length));
        expect(config.params).toEqual({ variant: "thumbnail", access: "1" });
        calls++;
        const access = calls === 1 ? { fallbackReason: "thumbnail_processing", refreshAt: new Date(Date.now() + 30).toISOString() } : (await ready.promise, {});
        return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data: { access } } };
    };
    function CameraPreview() {
        const { url, loading } = useNodeResourceUrl({ ...cameraNode, metadata: { ...cameraNode.metadata, content } }, true, "thumbnail");
        return <output>{url || (loading ? "loading" : "")}</output>;
    }
    try {
        await act(() => root.render(<CameraPreview />));
        await settle();
        expect(calls).toBe(2);
        expect(host.textContent).toBe("loading");
        await act(() => ready.resolve());
        await settle();
        expect(host.textContent).toBe(`${content}?variant=thumbnail`);
    } finally {
        ready.resolve();
        await act(() => root.unmount());
        apiClient.defaults.adapter = adapter;
    }
});
