import { afterAll, afterEach, expect, mock, test } from "bun:test";
import { Window } from "happy-dom";

const dom = new Window({ url: "http://localhost/" });
for (const key of ["document", "navigator", "HTMLElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLSelectElement", "Element", "Node"] as const) {
    Object.defineProperty(globalThis, key, { configurable: true, writable: true, value: dom[key] });
}
Object.assign(globalThis, { window: dom, IS_REACT_ACT_ENVIRONMENT: true });
const { act } = await import("react");
const { createRoot } = await import("react-dom/client");
const { useCanvasKeyboard } = await import("../../src/pages/canvas/use-canvas-keyboard");
type Options = Parameters<typeof useCanvasKeyboard>[0];
let root: ReturnType<typeof createRoot> | null = null;

async function mount(overrides: Partial<Options> = {}) {
    const noop = () => {};
    const options: Options = {
        containerRef: { current: null },
        openCreateMenu: mock(noop),
        autoArrangeCanvasNodes: mock(noop),
        cancelActiveGesture: () => false,
        nodesRef: { current: [] },
        selectedNodeIdsRef: { current: new Set(["video"]) },
        selectedConnectionIds: new Set(),
        setSelectedNodeIds: noop,
        setSelectedConnectionId: noop,
        setContextMenu: noop,
        setShortcutRequestNonce: noop,
        setInfoNodeId: mock(noop),
        setCropNodeId: noop,
        setRegionEditNodeId: noop,
        setAnnotationNodeId: noop,
        saveCanvasProject: noop,
        zoomToActualSize: noop,
        fitCanvasContent: noop,
        fitCanvasSelection: noop,
        undoCanvas: noop,
        redoCanvas: noop,
        cancelSelectionBox: noop,
        copySelectedNodes: noop,
        pasteCopiedNodes: () => false,
        restoreCopiedNodesFromText: () => false,
        shouldPreferCopiedNodes: () => false,
        pasteSystemClipboard: () => false,
        deleteNodes: noop,
        deleteConnections: noop,
        deselectCanvas: mock(noop),
        zoomCanvasIn: noop,
        zoomCanvasOut: noop,
        focusMode: false,
        exitFocusMode: mock(noop),
        toggleFocusMode: noop,
        onOpenSearch: noop,
        beginBatchConnection: noop,
        ...overrides,
    };
    function Harness() {
        useCanvasKeyboard(options);
        return (
            <div ref={options.containerRef} data-canvas-viewport data-testid="canvas">
                画布
            </div>
        );
    }
    const host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    await act(async () => root!.render(<Harness />));
    return options;
}

function overlay(className: string, rendered = true) {
    const element = document.createElement("div");
    element.className = className;
    element.getClientRects = () => (rendered ? [new dom.DOMRect(0, 0, 300, 200)] : []) as unknown as DOMRectList;
    const close = document.createElement("button");
    close.textContent = "关闭";
    element.append(close);
    document.body.append(element);
    return { element, close };
}

async function escape(target: Element = document.querySelector('[data-testid="canvas"]')!) {
    const event = new dom.KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true });
    await act(async () => target.dispatchEvent(event as unknown as Event));
    return event;
}

afterEach(async () => {
    if (root) await act(async () => root!.unmount());
    root = null;
    document.body.innerHTML = "";
});
afterAll(() => dom.happyDOM.abort());

test("批量删线仅在画布内触发一次，浮层和按键重复不触发", async () => {
    const remove = mock(() => {});
    const selectedConnectionIds = new Set(["a", "b"]);
    await mount({ selectedNodeIdsRef: { current: new Set() }, selectedConnectionIds, deleteConnections: remove });
    const { element, close } = overlay("ant-modal-wrap");
    const canvas = document.querySelector('[data-testid="canvas"]')!;
    const press = (target: Element, repeat = false) => target.dispatchEvent(new dom.KeyboardEvent("keydown", { key: "Delete", bubbles: true, repeat }) as unknown as Event);
    press(close);
    press(canvas);
    expect(remove).not.toHaveBeenCalled();
    element.remove();
    press(canvas, true);
    expect(remove).not.toHaveBeenCalled();
    press(canvas);
    expect(remove).toHaveBeenCalledTimes(1);
    expect(remove).toHaveBeenCalledWith(selectedConnectionIds);
});

test("放大弹窗关闭按钮上的 Esc 交给浮层，保留画布选中及编辑状态", async () => {
    const options = await mount();
    const { element, close } = overlay("ant-modal-wrap");
    const dismiss = mock(() => element.remove());
    element.addEventListener("keydown", dismiss);
    const event = await escape(close);
    expect(dismiss).toHaveBeenCalledTimes(1);
    expect(event.defaultPrevented).toBe(false);
    expect(options.deselectCanvas).not.toHaveBeenCalled();
    expect(options.setInfoNodeId).not.toHaveBeenCalled();
    await escape();
    expect(options.deselectCanvas).toHaveBeenCalledTimes(1);
});

test("没有浮层时 Esc 仍取消画布选择", async () => {
    const options = await mount();
    await escape();
    expect(options.deselectCanvas).toHaveBeenCalledTimes(1);
    expect(options.setInfoNodeId).toHaveBeenCalledWith(null);
});

test("已关闭但未卸载的 modal/dropdown 不阻止画布 Esc", async () => {
    const options = await mount();
    overlay("ant-modal-wrap", false).element.style.display = "none";
    overlay("ant-dropdown", false).element.style.display = "none";
    await escape();
    expect(options.deselectCanvas).toHaveBeenCalledTimes(1);
});

test("visibility、hidden、aria-hidden 与 inert 的残留浮层均不拦截 Esc", async () => {
    const options = await mount();
    overlay("ant-modal-wrap").element.style.visibility = "hidden";
    overlay("ant-popover").element.hidden = true;
    overlay("ant-dropdown").element.setAttribute("aria-hidden", "true");
    const parent = document.createElement("div");
    parent.setAttribute("inert", "");
    document.body.append(parent);
    parent.append(overlay("ant-select-dropdown").element);
    await escape();
    expect(options.deselectCanvas).toHaveBeenCalledTimes(1);
});

test("可见弹出菜单优先处理 Esc；关闭后无选中可退出专注模式", async () => {
    const options = await mount({ focusMode: true, selectedNodeIdsRef: { current: new Set() } });
    const { element } = overlay("ant-popover");
    await escape();
    expect(options.exitFocusMode).not.toHaveBeenCalled();
    expect(options.deselectCanvas).not.toHaveBeenCalled();
    element.style.display = "none";
    element.getClientRects = () => [] as unknown as DOMRectList;
    await escape();
    expect(options.exitFocusMode).toHaveBeenCalledTimes(1);
    expect(options.deselectCanvas).not.toHaveBeenCalled();
});

test("画布参考模式保留搜索、缩放、撤销和画布粘贴", async () => {
    const options = await mount({
        onExitReferencePick: mock(() => {}),
        onOpenSearch: mock(() => {}),
        zoomCanvasIn: mock(() => {}),
        zoomCanvasOut: mock(() => {}),
        zoomToActualSize: mock(() => {}),
        undoCanvas: mock(() => {}),
        pasteSystemClipboard: mock(() => true),
    });
    const canvas = document.querySelector('[data-testid="canvas"]')!;
    await act(async () => {
        for (const key of ["f", "=", "-", "0", "z"]) {
            canvas.dispatchEvent(new dom.KeyboardEvent("keydown", { key, ctrlKey: true, bubbles: true, cancelable: true }) as unknown as Event);
        }
        canvas.dispatchEvent(new dom.ClipboardEvent("paste", { bubbles: true, cancelable: true }) as unknown as Event);
    });
    expect(options.onOpenSearch).toHaveBeenCalledTimes(1);
    expect(options.zoomCanvasIn).toHaveBeenCalledTimes(1);
    expect(options.zoomCanvasOut).toHaveBeenCalledTimes(1);
    expect(options.zoomToActualSize).toHaveBeenCalledTimes(1);
    expect(options.undoCanvas).toHaveBeenCalledTimes(1);
    expect(options.pasteSystemClipboard).toHaveBeenCalledTimes(1);
    expect(options.onExitReferencePick).not.toHaveBeenCalled();
});

test("画布参考模式沿用输入框和控件的快捷键焦点规则，Esc 优先交给浮层", async () => {
    const options = await mount({ onExitReferencePick: mock(() => {}), deleteNodes: mock(() => {}), pasteSystemClipboard: mock(() => true) });
    const input = document.createElement("input");
    const control = document.createElement("button");
    control.setAttribute("data-canvas-no-zoom", "");
    options.containerRef.current!.append(input, control);
    await act(async () => {
        for (const target of [input, control]) {
            target.dispatchEvent(new dom.KeyboardEvent("keydown", { key: "Delete", bubbles: true, cancelable: true }) as unknown as Event);
        }
        input.dispatchEvent(new dom.ClipboardEvent("paste", { bubbles: true, cancelable: true }) as unknown as Event);
    });
    expect(options.deleteNodes).not.toHaveBeenCalled();
    expect(options.pasteSystemClipboard).not.toHaveBeenCalled();

    const { element, close } = overlay("ant-modal-wrap");
    await escape(close);
    expect(options.onExitReferencePick).not.toHaveBeenCalled();
    element.remove();
    const exitEvent = await escape(control);
    expect(exitEvent.defaultPrevented).toBe(true);
    expect(options.onExitReferencePick).toHaveBeenCalledTimes(1);
    expect(options.deselectCanvas).not.toHaveBeenCalled();
});

test("空选区按 Tab 新增节点，选中节点或连线、按住修饰键与重复按键时保留原操作", async () => {
    const options = await mount({ selectedNodeIdsRef: { current: new Set() } });
    const press = (patch: KeyboardEventInit = {}) => options.containerRef.current!.dispatchEvent(new dom.KeyboardEvent("keydown", { key: "Tab", bubbles: true, cancelable: true, ...patch }) as unknown as Event);
    expect(press()).toBe(false);
    expect(press({ shiftKey: true })).toBe(true);
    expect(press({ repeat: true })).toBe(true);
    options.selectedConnectionIds.add("edge");
    expect(press()).toBe(true);
    options.selectedConnectionIds.clear();
    options.selectedNodeIdsRef.current.add("photo");
    expect(press()).toBe(true);
    expect(options.openCreateMenu).toHaveBeenCalledTimes(1);
});

test("Option Shift F 也识别 Mac 键位，输入、浮层、组合输入及画布外不抢按键或粘贴", async () => {
    const options = await mount({ selectedNodeIdsRef: { current: new Set() }, pasteSystemClipboard: mock(() => true), onOpenSearch: mock(() => {}), zoomCanvasIn: mock(() => {}) });
    const host = options.containerRef.current!;
    const input = document.createElement("input");
    const outside = document.createElement("div");
    document.body.append(outside);
    host.append(input);
    const arrange = (target: Element, patch: KeyboardEventInit = {}) => target.dispatchEvent(new dom.KeyboardEvent("keydown", { key: "Ï", code: "KeyF", altKey: true, shiftKey: true, bubbles: true, cancelable: true, ...patch }) as unknown as Event);
    expect(arrange(host)).toBe(false);
    expect(arrange(host, { repeat: true })).toBe(false);
    expect(arrange(host, { isComposing: true })).toBe(true);
    const check = (target: Element) => {
        expect(arrange(target)).toBe(true);
        for (const key of ["Tab", "=", "f"]) expect(target.dispatchEvent(new dom.KeyboardEvent("keydown", { key, ctrlKey: key !== "Tab", bubbles: true, cancelable: true }) as unknown as Event)).toBe(true);
        expect(target.dispatchEvent(new dom.ClipboardEvent("paste", { bubbles: true, cancelable: true }) as unknown as Event)).toBe(true);
    };
    check(input);
    check(outside);
    overlay("ant-select-dropdown");
    check(host);
    expect(options.autoArrangeCanvasNodes).toHaveBeenCalledTimes(1);
    expect(options.pasteSystemClipboard).not.toHaveBeenCalled();
    expect(options.openCreateMenu).not.toHaveBeenCalled();
    expect(options.onOpenSearch).not.toHaveBeenCalled();
    expect(options.zoomCanvasIn).not.toHaveBeenCalled();
});

test("Esc 优先取消手势，之后才关闭整理预览和取消选中", async () => {
    const cancelActiveGesture = mock(() => false).mockReturnValueOnce(true);
    const onFinishAutoArrange = mock(() => {});
    const options = await mount({ cancelActiveGesture, onFinishAutoArrange });
    await escape();
    expect(cancelActiveGesture).toHaveBeenCalledTimes(1);
    expect(onFinishAutoArrange).not.toHaveBeenCalled();
    await escape();
    expect(onFinishAutoArrange).toHaveBeenCalledWith(false);
    expect(options.deselectCanvas).not.toHaveBeenCalled();
});
