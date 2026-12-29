import { afterAll, expect, test } from "bun:test";
import { Window } from "happy-dom";

const dom = new Window({ url: "http://localhost/" });
const originals = new Map<string, PropertyDescriptor | undefined>();
for (const [key, value] of Object.entries({
    window: dom,
    document: dom.document,
    navigator: dom.navigator,
    localStorage: dom.localStorage,
    sessionStorage: dom.sessionStorage,
    HTMLElement: dom.HTMLElement,
    Element: dom.Element,
    Node: dom.Node,
    SVGElement: dom.SVGElement,
    ShadowRoot: dom.ShadowRoot,
    Event: dom.Event,
    MouseEvent: dom.MouseEvent,
    CustomEvent: dom.CustomEvent,
    ResizeObserver: dom.ResizeObserver,
    MutationObserver: dom.MutationObserver,
    getComputedStyle: dom.getComputedStyle.bind(dom),
    requestAnimationFrame: dom.requestAnimationFrame.bind(dom),
    cancelAnimationFrame: dom.cancelAnimationFrame.bind(dom),
    IS_REACT_ACT_ENVIRONMENT: true,
})) {
    originals.set(key, Object.getOwnPropertyDescriptor(globalThis, key));
    Object.defineProperty(globalThis, key, { configurable: true, writable: true, value });
}

const { act } = await import("react");
const { createRoot } = await import("react-dom/client");

afterAll(() => {
    dom.happyDOM.abort();
    for (const [key, value] of originals) {
        if (value) Object.defineProperty(globalThis, key, value);
        else Reflect.deleteProperty(globalThis, key);
    }
});

const { CanvasVideoPromptTools } = await import("@/components/canvas/canvas-video-prompt-tools");

test("首尾帧与下拉候选可悬停预览，选择后收起并只更新对应帧", async () => {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const frameOptions = ["a", "b", "c"].map((id) => ({ nodeId: id, title: id, label: id, previewUrl: "/" + id + ".png" }));
    const changes: unknown[] = [];
    const preview = () => document.querySelector(".canvas-mention-hover-preview img")?.getAttribute("src");
    const hover = async (button: HTMLElement, event = "mouseover") => {
        await act(async () => {
            button.dispatchEvent(new MouseEvent(event, { bubbles: true }));
        });
    };
    try {
        await act(async () => {
            root.render(<CanvasVideoPromptTools metadata={{ videoStartFrameNodeId: "a", videoEndFrameNodeId: "b" }} frameOptions={frameOptions} onMetadataChange={(change) => changes.push(change)} />);
        });
        const [start, end] = host.querySelectorAll<HTMLButtonElement>(".canvas-video-frame-trigger");
        await hover(start);
        expect(preview()).toBe("/a.png");
        await hover(start, "mouseout");
        expect(preview()).toBeUndefined();
        await hover(end);
        expect(preview()).toBe("/b.png");
        await act(async () => end.click());
        expect(preview()).toBeUndefined();
        const option = document.querySelector<HTMLImageElement>('button img[src="/c.png"]')!.closest("button")!;
        await hover(option);
        expect(preview()).toBe("/c.png");
        await act(async () => option.click());
        expect(preview()).toBeUndefined();
        expect(changes).toEqual([{ videoEndFrameNodeId: "c" }]);
    } finally {
        await act(async () => root.unmount());
        host.remove();
    }
});
