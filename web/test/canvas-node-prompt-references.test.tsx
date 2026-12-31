import { afterAll, beforeAll, describe, expect, spyOn, test } from "bun:test";
import { Window } from "happy-dom";

const previewFailures: string[] = [];

let dom: Window;
let originals: Map<string, PropertyDescriptor | undefined>;
let act: typeof import("react").act;
let createRoot: typeof import("react-dom/client").createRoot;
let ReferenceThumbnail: typeof import("../src/components/canvas/canvas-node-prompt-references").ReferenceThumbnail;
let reportResourcePreviewFailure: ReturnType<typeof spyOn>;

beforeAll(async () => {
    dom = new Window({ url: "http://localhost/canvas/test" });
    originals = new Map();
    for (const [key, value] of Object.entries({
        window: dom,
        document: dom.document,
        navigator: dom.navigator,
        HTMLElement: dom.HTMLElement,
        Element: dom.Element,
        Node: dom.Node,
        Event: dom.Event,
        SVGElement: dom.SVGElement,
        getComputedStyle: dom.getComputedStyle.bind(dom),
        IS_REACT_ACT_ENVIRONMENT: true,
    })) {
        originals.set(key, Object.getOwnPropertyDescriptor(globalThis, key));
        Object.defineProperty(globalThis, key, { configurable: true, writable: true, value });
    }
    ({ act } = await import("react"));
    ({ createRoot } = await import("react-dom/client"));
    const resolvedReferences = await import("../src/components/canvas/use-resolved-canvas-resource-references");
    reportResourcePreviewFailure = spyOn(resolvedReferences, "reportResourcePreviewFailure").mockImplementation((url: string) => previewFailures.push(url));
    ({ ReferenceThumbnail } = await import("../src/components/canvas/canvas-node-prompt-references"));
});

afterAll(() => {
    reportResourcePreviewFailure.mockRestore();
    dom.happyDOM.abort();
    for (const [key, descriptor] of originals) {
        if (descriptor) Object.defineProperty(globalThis, key, descriptor);
        else Reflect.deleteProperty(globalThis, key);
    }
});

type ReferenceKind = "image" | "video" | "character";

async function renderThumbnail(kind: ReferenceKind, previewUrl: string) {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    await act(async () => {
        root.render(<ReferenceThumbnail reference={{ id: kind, nodeId: `${kind}-node`, kind, label: kind, title: kind, previewUrl, active: true }} />);
    });
    const image = host.querySelector("img");
    if (!image) throw new Error(`${kind} thumbnail did not render an image`);
    await act(async () => {
        image.dispatchEvent(new Event("error"));
    });
    await act(async () => root.unmount());
    host.remove();
}

describe("画布参考缩略图", () => {
    test("图片、视频海报和角色图地址失效时请求刷新预览地址", async () => {
        previewFailures.length = 0;
        await renderThumbnail("image", "https://cdn.example.com/image-old");
        await renderThumbnail("video", "https://cdn.example.com/video-old");
        await renderThumbnail("character", "https://cdn.example.com/character-old");

        expect(previewFailures).toEqual(["https://cdn.example.com/image-old", "https://cdn.example.com/video-old", "https://cdn.example.com/character-old"]);
    });
});
