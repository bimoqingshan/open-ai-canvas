import { afterAll, expect, mock, test } from "bun:test";
import { Window } from "happy-dom";

const dom = new Window({ url: "https://localhost/canvas/a" });
for (const key of [
    "document",
    "navigator",
    "HTMLElement",
    "HTMLInputElement",
    "HTMLTextAreaElement",
    "HTMLSelectElement",
    "Element",
    "Node",
    "localStorage",
    "sessionStorage",
    "ClipboardItem",
    "MutationObserver",
    "ResizeObserver",
    "Event",
    "CustomEvent",
    "getComputedStyle",
] as const) {
    Object.defineProperty(globalThis, key, { configurable: true, writable: true, value: dom[key] });
}
Object.assign(globalThis, { window: dom, IS_REACT_ACT_ENVIRONMENT: true });
Object.defineProperty(dom, "isSecureContext", { value: true, configurable: true });
const { copyCanvasImageOrAddress } = await import("../../src/pages/canvas/canvas-clipboard");
afterAll(() => dom.happyDOM.abort());

function installClipboard(clipboard: Partial<Clipboard>, legacy = false) {
    Object.defineProperty(navigator, "clipboard", { value: clipboard, configurable: true });
    const command = mock((_command: string) => legacy);
    Object.defineProperty(document, "execCommand", { value: command, configurable: true });
    return command;
}

test("复制原图成功时不复制地址", async () => {
    const writeText = mock(async () => {});
    const write = mock(async (items: ClipboardItems) => {
        expect(items[0].types).toEqual(["image/png"]);
    });
    const legacy = installClipboard({ write, writeText });
    expect(await copyCanvasImageOrAddress("data:image/png;base64,iVBORw0KGgo=")).toBe("image");
    expect(write).toHaveBeenCalledTimes(1);
    expect(writeText).not.toHaveBeenCalled();
    expect(legacy).not.toHaveBeenCalled();
});

test("图片写入受限时先写地址，系统写入也被拒绝时检查兼容复制的实际结果", async () => {
    const writeText = mock(async (_text: string) => {});
    const source = "data:image/png;base64,iVBORw0KGgo=";
    const write = async () => {
        throw new Error("无法复制图片");
    };
    installClipboard({ write, writeText });
    expect(await copyCanvasImageOrAddress(source)).toBe("address");
    expect(writeText).toHaveBeenCalledWith(source);
    const denied = async () => {
        throw new Error("剪贴板被拒绝");
    };
    const legacy = installClipboard({ write, writeText: denied }, true);
    expect(await copyCanvasImageOrAddress(source)).toBe("address");
    expect(legacy).toHaveBeenCalledWith("copy");
    const fail = installClipboard({ write, writeText: denied });
    await expect(copyCanvasImageOrAddress(source)).rejects.toThrow("无法复制图片");
    expect(fail).toHaveBeenCalledWith("copy");
});
