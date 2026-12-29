import type { CanvasConnection, CanvasNodeData } from "../../src/types/canvas";
import type { SetStateAction } from "react";
import { afterAll, expect, mock, test } from "bun:test";
import { Window } from "happy-dom";

const dom = new Window({ url: "https://localhost/canvas/a" });
for (const key of [
    "document",
    "navigator",
    "HTMLElement",
    "SVGElement",
    "HTMLInputElement",
    "HTMLTextAreaElement",
    "HTMLSelectElement",
    "Element",
    "Node",
    "localStorage",
    "sessionStorage",
    "ClipboardItem",
    "Blob",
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

const { act } = await import("react");
const { createRoot } = await import("react-dom/client");
const { QueryClient, QueryClientProvider } = await import("@tanstack/react-query");
const { App } = await import("antd");
const { useCanvasNodeOperations } = await import("../../src/pages/canvas/use-canvas-node-operations");
const { useCanvasUpload } = await import("../../src/pages/canvas/use-canvas-upload");
const { setActiveUserScope } = await import("../../src/lib/user-scope");
const { CanvasNodeType } = await import("../../src/types/canvas");
const { canvasNodesClipboardPlainText, extractCanvasNodesMarker } = await import("../../src/lib/canvas/canvas-node-clipboard");

function createCanvasHost() {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const query = new QueryClient();
    const nodesRef = { current: [] as CanvasNodeData[] };
    const connectionsRef = { current: [] as CanvasConnection[] };
    const selectedNodeIdsRef = { current: new Set<string>() };
    const noop = () => {};
    const setNodes = (next: SetStateAction<CanvasNodeData[]>) => {
        nodesRef.current = typeof next === "function" ? next(nodesRef.current) : next;
    };
    const getCanvasCenter = () => ({ x: 500, y: 300 });
    const pulsePastedNodes = mock((_nodes: CanvasNodeData[]) => {});
    const setDialogNodeId = mock((_id: string | null) => {});
    let nodes!: ReturnType<typeof useCanvasNodeOperations>;
    let upload!: ReturnType<typeof useCanvasUpload>;
    function Harness({ id }: { id: string }) {
        const common = { nodesRef, selectedNodeIdsRef, setNodes, getCanvasCenter, setSelectedNodeIds: noop, setSelectedConnectionId: noop, setContextMenu: noop, setDialogNodeId };
        nodes = useCanvasNodeOperations({ ...common, pulsePastedNodes, projectId: id, commitHistoryNow: noop, defaultDrawingEngine: "excalidraw", connectionsRef, getPasteAnchor: () => null, setConnections: noop, onNodesDeleted: noop });
        upload = useCanvasUpload({ ...common, canvasId: id, screenToCanvas: getCanvasCenter });
        return null;
    }
    return {
        pulsePastedNodes,
        setDialogNodeId,
        get nodes() {
            return nodes;
        },
        get upload() {
            return upload;
        },
        nodesRef,
        connectionsRef,
        selectedNodeIdsRef,
        async open(id: string) {
            nodesRef.current = [];
            connectionsRef.current = [];
            selectedNodeIdsRef.current.clear();
            await act(() =>
                root.render(
                    <QueryClientProvider client={query}>
                        <App>
                            <Harness key={id} id={id} />
                        </App>
                    </QueryClientProvider>,
                ),
            );
        },
        async close() {
            await act(() => root.unmount());
            host.remove();
            query.clear();
        },
    };
}

test("当前账户跨画布复制保留连线，外部文本显示灵画提示，异账户不恢复", async () => {
    setActiveUserScope("canvas-user");
    let items: ClipboardItems = [];
    installClipboard({
        write: async (next) => {
            items = next;
        },
        read: async () => items,
    });
    const canvas = createCanvasHost();
    try {
        await canvas.open("source");
        const source = { id: "a", title: "节点 A", position: { x: 0, y: 0 }, width: 360, height: 240, type: CanvasNodeType.Text, metadata: { content: "正文不可外发" } };
        canvas.nodesRef.current = [source, { ...source, id: "b", title: "节点 B", position: { x: 600, y: 80 } }];
        canvas.connectionsRef.current = [{ id: "edge", fromNodeId: "a", toNodeId: "b" }];
        canvas.selectedNodeIdsRef.current = new Set(["a", "b"]);
        await act(async () => canvas.nodes.copySelectedNodes());
        const plain = await (await items[0].getType("text/plain")).text();
        const html = await (await items[0].getType("text/html")).text();
        expect(plain).toBe(canvasNodesClipboardPlainText("灵画"));
        expect(plain).not.toContain("open-ai-canvas-nodes:");
        expect(html).not.toContain("正文不可外发");
        const marker = extractCanvasNodesMarker(plain, html)!;
        expect(marker).toMatch(/^open-ai-canvas-nodes:\d+:2$/);
        await canvas.open("target");
        expect(await canvas.upload.pasteSystemClipboard()).toBe(marker);
        const data = new dom.DataTransfer();
        data.setData("text/plain", plain);
        data.setData("text/html", html);
        const event = new dom.ClipboardEvent("paste", { clipboardData: data }) as unknown as ClipboardEvent;
        expect(await canvas.upload.pasteSystemClipboard(undefined, event)).toBe(marker);
        await act(async () => {
            expect(canvas.nodes.restoreCopiedNodesFromText(marker)).toBe(true);
            expect(canvas.nodes.pasteCopiedNodes()).toBe(true);
        });
        expect(canvas.nodesRef.current).toHaveLength(2);
        expect(document.body.textContent).toContain("已粘贴");
        const [a, b] = canvas.nodesRef.current;
        expect(canvas.setDialogNodeId).toHaveBeenLastCalledWith(null);
        expect(canvas.selectedNodeIdsRef.current).toEqual(new Set([a.id, b.id]));
        expect(canvas.pulsePastedNodes).toHaveBeenCalledWith([a, b]);
        expect(a.id).not.toBe("a");
        expect(a.metadata?.content).toBe("正文不可外发");
        expect(canvas.connectionsRef.current[0]).toMatchObject({ fromNodeId: a.id, toNodeId: b.id });
        await canvas.open("plain");
        await act(async () => {
            expect(canvas.nodes.restoreCopiedNodesFromText(plain)).toBe(true);
        });
        setActiveUserScope("different-user");
        await act(async () => {
            expect(canvas.nodes.restoreCopiedNodesFromText(marker)).toBe(false);
            expect(canvas.nodes.pasteCopiedNodes()).toBe(false);
        });
        expect(canvas.nodesRef.current).toHaveLength(0);
    } finally {
        await canvas.close();
    }
});

test("剪贴板写入中或写入失败都保留节点，兼容写入不抢优先级，真正外部复制与失焦才释放", async () => {
    setActiveUserScope("canvas-user");
    const canvas = createCanvasHost();
    let deny!: () => void;
    const pending = new Promise<void>((_, reject) => {
        deny = () => reject(new Error("拒绝写入"));
    });
    installClipboard({ write: () => pending });
    const transfer = new dom.DataTransfer();
    const fallback = mock(() => {
        const span = document.querySelector("span[aria-hidden=true]") || document.querySelector("span");
        if (!span) throw new Error("未找到兼容复制使用的临时元素");
        span.dispatchEvent(new dom.ClipboardEvent("copy", { clipboardData: transfer, bubbles: true, cancelable: true }) as unknown as ClipboardEvent);
        return false;
    });
    Object.defineProperty(document, "execCommand", { value: fallback, configurable: true });
    try {
        await canvas.open("source");
        canvas.nodesRef.current = [{ id: "one", title: "真实节点", type: CanvasNodeType.Text, position: { x: 0, y: 0 }, width: 200, height: 100 }];
        canvas.selectedNodeIdsRef.current.add("one");
        act(() => canvas.nodes.copySelectedNodes());
        expect(canvas.nodes.shouldPreferCopiedNodes()).toBe(true);
        await act(async () => deny());
        expect(fallback).toHaveBeenCalledTimes(1);
        expect(document.body.textContent).toContain("未能写入系统剪贴板");
        expect(transfer.getData("text/plain")).toContain("灵画");
        expect(transfer.getData("text/html")).toContain("<!--open-ai-canvas-nodes:");
        expect(canvas.nodes.shouldPreferCopiedNodes()).toBe(true);
        act(() => {
            expect(canvas.nodes.pasteCopiedNodes()).toBe(true);
        });
        expect(canvas.nodesRef.current).toHaveLength(2);
        expect(canvas.setDialogNodeId).toHaveBeenLastCalledWith(canvas.nodesRef.current[1].id);
        window.dispatchEvent(new Event("copy"));
        expect(canvas.nodes.shouldPreferCopiedNodes()).toBe(false);
        installClipboard({ write: async () => {} });
        await act(async () => canvas.nodes.copySelectedNodes());
        expect(canvas.nodes.shouldPreferCopiedNodes()).toBe(true);
        window.dispatchEvent(new Event("blur"));
        expect(canvas.nodes.shouldPreferCopiedNodes()).toBe(false);
    } finally {
        await canvas.close();
    }
});

test("外部文字直接建节点，旧标记仍可识别，旧账户和已覆盖的标记不能恢复节点", async () => {
    setActiveUserScope("current");
    const canvas = createCanvasHost();
    try {
        await canvas.open("target");
        const staleRead = mock(async () => [] as ClipboardItems);
        installClipboard({ read: staleRead });
        const transfer = new dom.DataTransfer();
        transfer.setData("text/plain", "来自其他程序的文字");
        const event = new dom.ClipboardEvent("paste", { bubbles: true, clipboardData: transfer }) as unknown as ClipboardEvent;
        await act(async () => {
            expect(await canvas.upload.pasteSystemClipboard(undefined, event)).toBe(true);
        });
        expect(staleRead).not.toHaveBeenCalled();
        expect(canvas.nodesRef.current[0].metadata?.content).toBe("来自其他程序的文字");
        const oldMarker = (scope: string) => "open-ai-canvas-nodes-json:" + JSON.stringify({ scope, nodes: canvas.nodesRef.current });
        expect(canvas.nodes.restoreCopiedNodesFromText("一段普通文字")).toBe(false);
        expect(canvas.nodes.restoreCopiedNodesFromText(oldMarker("other"))).toBe(false);
        await act(async () => {
            expect(canvas.nodes.restoreCopiedNodesFromText(oldMarker("current"))).toBe(true);
        });
        installClipboard({ write: async () => {} });
        await act(async () => canvas.nodes.copyNodesToClipboard(new Set([canvas.nodesRef.current[0].id])));
        expect(canvas.nodes.restoreCopiedNodesFromText("open-ai-canvas-nodes:100:1")).toBe(false);
    } finally {
        await canvas.close();
    }
});
