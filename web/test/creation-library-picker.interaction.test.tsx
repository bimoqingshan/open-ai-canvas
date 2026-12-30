import { afterAll, expect, test } from "bun:test";
import { Window } from "happy-dom";

const dom = new Window({ url: "http://localhost/" });
const originals = new Map<string, PropertyDescriptor | undefined>();
for (const [key, value] of Object.entries({
    window: dom,
    document: dom.document,
    navigator: dom.navigator,
    HTMLElement: dom.HTMLElement,
    SVGElement: dom.SVGElement,
    Element: dom.Element,
    Node: dom.Node,
    Event: dom.Event,
    ShadowRoot: dom.ShadowRoot,
    MutationObserver: dom.MutationObserver,
    ResizeObserver: dom.ResizeObserver,
    getComputedStyle: dom.getComputedStyle.bind(dom),
    IS_REACT_ACT_ENVIRONMENT: true,
})) {
    originals.set(key, Object.getOwnPropertyDescriptor(globalThis, key));
    Object.defineProperty(globalThis, key, { configurable: true, writable: true, value });
}
const { act } = await import("react");
const { createRoot } = await import("react-dom/client");
const { QueryClient, QueryClientProvider } = await import("@tanstack/react-query");
const { AssetLibraryPickerModal } = await import("@/components/assets/asset-library-picker-modal");
afterAll(() => {
    dom.happyDOM.abort();
    for (const [key, value] of originals) value ? Object.defineProperty(globalThis, key, value) : Reflect.deleteProperty(globalThis, key);
});

test("个人素材库拖放上传后只选中，确认快捷键避开搜索框、输入法和非个人来源", async () => {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const client = new QueryClient();
    const uploaded: string[] = [];
    const confirmed: string[][] = [];
    const upload = Promise.withResolvers<string[]>();
    const file = new File(["sample"], "sample.png", { type: "image/png" });
    const drag = async (type: string) => {
        const dataTransfer = { types: ["Files"], files: [file], dropEffect: "none" };
        const event = Object.assign(new dom.Event(type, { bubbles: true, cancelable: true }), { dataTransfer });
        await act(async () => {
            dom.document.querySelector(".asset-picker-body")!.dispatchEvent(event);
        });
        return dataTransfer.dropEffect;
    };
    const press = async (options: KeyboardEventInit, target = dom.document.activeElement!) => {
        await act(async () => {
            target.dispatchEvent(new dom.KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true, ...options }));
        });
    };
    try {
        await act(async () =>
            root.render(
                <QueryClientProvider client={client}>
                    <AssetLibraryPickerModal
                        open
                        allowOfficial
                        items={[{ id: "prior", title: "已有图片", category: "other", kindLabel: "图片" }]}
                        initialSelectedIds={["prior"]}
                        categoryLabels={{ all: "全部" }}
                        upload={{
                            quickPick: true,
                            accept: "image/*",
                            description: "图片",
                            onUpload: async (files) => {
                                uploaded.push(...Array.from(files, (item) => item.name));
                                return upload.promise;
                            },
                        }}
                        onClose={() => {}}
                        onConfirm={(ids) => {
                            confirmed.push(ids);
                        }}
                    />
                </QueryClientProvider>,
            ),
        );
        expect(await drag("dragover")).toBe("copy");
        expect(document.querySelector(".asset-picker-drop")).not.toBeNull();
        await drag("drop");
        expect(document.querySelector(".asset-picker-drop")).toBeNull();
        expect(uploaded).toEqual([file.name]);
        expect(document.activeElement).toBe(document.querySelector(".asset-picker-shell"));
        expect(await drag("dragover")).toBe("none");
        await drag("drop");
        await press({ ctrlKey: true });
        expect(uploaded).toEqual([file.name]);
        expect(confirmed).toEqual([]);
        await act(async () => upload.resolve(["uploaded-image"]));
        await press({ ctrlKey: true }, dom.document.querySelector(".asset-picker-search input")!);
        await press({});
        await press({ ctrlKey: true, isComposing: true });
        await press({ metaKey: true, repeat: true });
        expect(confirmed).toEqual([]);
        await press({ ctrlKey: true });
        await press({ metaKey: true });
        expect(confirmed).toEqual([
            ["prior", "uploaded-image"],
            ["prior", "uploaded-image"],
        ]);

        const official = Array.from(dom.document.querySelectorAll("button")).find((button) => button.textContent.includes("官方素材"))!;
        await act(async () => official.click());
        expect(await drag("dragover")).toBe("none");
        await drag("drop");
        await press({ ctrlKey: true }, official);
        expect(uploaded).toEqual([file.name]);
        expect(confirmed).toHaveLength(2);
    } finally {
        await act(async () => root.unmount());
        client.clear();
        host.remove();
    }
});
