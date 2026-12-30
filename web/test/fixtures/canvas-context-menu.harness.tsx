import { afterAll, expect, test } from "bun:test";
import { Window } from "happy-dom";
import { CanvasNodeType, type CanvasNodeData, type ContextMenuState } from "../../src/types/canvas";

const dom = new Window({ url: "http://localhost/" });
// HappyDOM 的原生动画取消会产生未处理拒绝，让 Motion 使用 RAF 路径验证交互。
Object.defineProperty(dom.Element.prototype, "animate", { configurable: true, value: undefined });
for (const [key, value] of Object.entries({
    window: dom,
    document: dom.document,
    navigator: dom.navigator,
    HTMLElement: dom.HTMLElement,
    Element: dom.Element,
    Node: dom.Node,
    SVGElement: dom.SVGElement,
    Event: dom.Event,
    CustomEvent: dom.CustomEvent,
    ResizeObserver: dom.ResizeObserver,
    getComputedStyle: dom.getComputedStyle.bind(dom),
    requestAnimationFrame: dom.requestAnimationFrame.bind(dom),
    cancelAnimationFrame: dom.cancelAnimationFrame.bind(dom),
    IS_REACT_ACT_ENVIRONMENT: true,
}))
    Object.defineProperty(globalThis, key, { configurable: true, writable: true, value });

const { act, useRef, useState } = await import("react");
const { createRoot } = await import("react-dom/client");
const { CanvasViewport } = await import("../../src/components/canvas/canvas-viewport");
const { CanvasNodeContextMenu } = await import("../../src/components/canvas/canvas-context-menu");
const { applyCanvasLiveViewport } = await import("../../src/lib/canvas/canvas-live-viewport");
const { useCanvasViewportController } = await import("../../src/pages/canvas/use-canvas-viewport-controller");
const noop = () => {};
afterAll(() => dom.happyDOM.abort());

async function mount(node?: CanvasNodeData) {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const commits: unknown[] = [];
    const inserted: unknown[] = [];
    const viewportRef = { current: { x: 0, y: 0, k: 1 } };
    let view!: ReturnType<typeof useCanvasViewportController>;
    let uploads = 0;
    function Harness() {
        const containerRef = useRef<HTMLDivElement>(null);
        const [menu, setMenu] = useState<ContextMenuState | null>(node ? { type: "node", nodeId: node.id, x: 100, y: 100 } : null);
        const [viewport, setViewport] = useState(viewportRef.current);
        view = useCanvasViewportController({
            agentFocus: null,
            containerRef,
            viewportRef,
            size: { width: 1000, height: 600 },
            nodesRef: useRef(node ? [node] : []),
            selectedNodeIdsRef: useRef(new Set<string>()),
            setViewport,
            setSelectedNodeIds: noop,
            setSelectedConnectionId: noop,
            setDialogNodeId: noop,
            setContextMenu: setMenu,
        });
        return (
            <>
                <CanvasViewport
                    containerRef={containerRef}
                    viewport={viewport}
                    onViewportChange={(value) => {
                        commits.push(value);
                        view.handleViewportChange(value);
                    }}
                    onViewportPreviewChange={view.handleViewportPreviewChange}
                    onContextMenu={(event) => {
                        event.preventDefault();
                        setMenu({ type: "canvas", x: event.clientX, y: event.clientY, position: view.screenToCanvas(event.clientX, event.clientY) });
                    }}
                    onCanvasDoubleClick={view.handleCanvasDoubleClick}
                >
                    <div data-node-id="node" />
                </CanvasViewport>
                {menu ? (
                    <CanvasNodeContextMenu
                        containerRef={containerRef}
                        viewportRef={viewportRef}
                        menu={menu}
                        node={node}
                        canUndo={false}
                        canRedo={false}
                        canPaste={false}
                        onClose={() => setMenu(null)}
                        onAddNode={() => {
                            if (menu.type === "canvas") inserted.push(menu.position);
                        }}
                        onAddFolder={noop}
                        onChooseStyle={noop}
                        onOpenPrevis={noop}
                        onUpload={() => uploads++}
                        onOpenAssets={noop}
                        onOpenProjectCharacters={noop}
                        onUndo={noop}
                        onRedo={noop}
                        onPaste={noop}
                        onCopyNode={noop}
                        onCreateGenerationCopy={noop}
                        onDuplicate={noop}
                        onDelete={noop}
                        onSaveAsset={noop}
                        onViewMedia={noop}
                        onEditText={noop}
                        onOpenDrawing={noop}
                        onGenerateImage={noop}
                        onCopyContent={noop}
                        onCopyMediaUrl={noop}
                        onUploadToArkPrivateAsset={noop}
                        onSetAssetCategory={noop}
                        onToggleFrame={noop}
                        onSetFrameColor={noop}
                    />
                ) : null}
            </>
        );
    }
    await act(async () => root.render(<Harness />));
    const viewport = host.querySelector<HTMLElement>("[data-canvas-viewport]")!;
    // HappyDOM 不模拟浏览器指针捕获；事件仍派发给真实组件与 window 监听器。
    viewport.setPointerCapture = noop;
    const pointer = async (type: string, x = 100, y = 100) => {
        await act(async () => viewport.dispatchEvent(new dom.PointerEvent(type, { bubbles: true, button: 2, buttons: type === "pointerup" ? 0 : 2, pointerId: 1, pointerType: "mouse", clientX: x, clientY: y }) as unknown as Event));
    };
    const contextMenu = async () => {
        await act(async () => viewport.dispatchEvent(new dom.MouseEvent("contextmenu", { bubbles: true, cancelable: true, button: 2, clientX: 100, clientY: 100 }) as unknown as Event));
    };
    return {
        host,
        commits,
        viewport,
        inserted,
        preview(next: typeof viewportRef.current) {
            act(() => {
                view.handleViewportPreviewChange(next);
                applyCanvasLiveViewport(viewport as HTMLDivElement, next, false);
            });
        },
        commit() {
            act(() => view.handleViewportChange(viewportRef.current));
        },
        pointer,
        touch: async (type: string, x = 100, y = 100, pointerId = 1) => {
            await act(async () => viewport.dispatchEvent(new dom.PointerEvent(type, { bubbles: true, cancelable: true, button: 0, pointerId, pointerType: "touch", isPrimary: pointerId === 1, clientX: x, clientY: y }) as unknown as Event));
        },
        contextMenu,
        menu: () => document.querySelector("[data-canvas-context-menu]"),
        uploads: () => uploads,
        async cleanup() {
            await act(async () => root.unmount());
            host.remove();
        },
    };
}

async function key(name: string, options: { shiftKey?: boolean; isComposing?: boolean } = {}) {
    const event = new dom.KeyboardEvent("keydown", { key: name, bubbles: true, cancelable: true, ...options });
    await act(async () => {
        document.activeElement!.dispatchEvent(event as unknown as Event);
    });
    return event;
}

test("空白添加菜单与子菜单跟随原画布落点，提交视口不关闭，左开不盖住父菜单", async () => {
    for (const direct of [false, true]) {
        const f = await mount();
        try {
            let reads = 0;
            f.viewport.getBoundingClientRect = () => {
                reads++;
                return new dom.DOMRect(10, 20, 1000, 600) as unknown as DOMRect;
            };
            if (direct)
                await act(async () => {
                    f.viewport.dispatchEvent(new dom.MouseEvent("dblclick", { clientX: 100, clientY: 100, bubbles: true }) as unknown as Event);
                });
            else {
                await f.contextMenu();
                const trigger = Array.from(f.menu()!.querySelectorAll("button")).find((b) => b.textContent?.includes("添加节点"))!;
                await act(async () => trigger.click());
            }
            const add = document.querySelector<HTMLElement>(".canvas-create-context-panel")!;
            const before = reads;
            f.preview({ x: 80, y: 70, k: 2 });
            if (direct) {
                expect(add.style.left).toBe("282px");
                expect(add.style.getPropertyValue("--canvas-context-anchor-y")).toBe("250px");
            } else {
                const parent = f.menu() as HTMLElement;
                expect(parent.style.left).toBe("270px");
                expect(parent.style.getPropertyValue("--canvas-context-anchor-y")).toBe("250px");
                expect(parseFloat(add.style.left)).toBeGreaterThanOrEqual(270 + 224);
                f.preview({ x: dom.innerWidth - 240, y: 70, k: 2 });
                expect(parseFloat(add.style.left) + 260).toBeLessThanOrEqual(parseFloat(parent.style.left));
            }
            expect(reads).toBe(before);
            f.commit();
            expect(add.isConnected).toBe(true);
            const insert = add.querySelector<HTMLButtonElement>('div[id][role="group"] button')!;
            await act(async () => insert.click());
            expect(f.inserted).toEqual([{ x: 90, y: 80 }]);
        } finally {
            await f.cleanup();
        }
    }
});

test("右键菜单跳过禁用项、循环导航，输入法和搜索优先，逐层退出还焦", async () => {
    const f = await mount();
    try {
        await f.contextMenu();
        const buttons = [...f.menu()!.querySelectorAll<HTMLButtonElement>("button:not(:disabled)")];
        const focused = () => document.activeElement;
        expect(focused() === buttons[0]).toBe(true);
        await key("ArrowUp");
        expect(focused() === buttons.at(-1)).toBe(true);
        await key("ArrowDown");
        expect(focused() === buttons[0]).toBe(true);
        await key("End");
        expect(focused() === buttons.at(-1)).toBe(true);
        await key("Tab");
        expect(focused() === buttons[0]).toBe(true);
        await key("Tab", { shiftKey: true });
        expect(focused() === buttons.at(-1)).toBe(true);
        await key("Home");
        await key("ArrowRight");
        const child = () => document.querySelector<HTMLElement>(".canvas-create-context-panel");
        expect(child()?.contains(focused())).toBe(true);
        await key("ArrowLeft");
        expect(focused() === buttons[0]).toBe(true);
        await key("ArrowRight");
        await act(async () => child()!.querySelector<HTMLButtonElement>("header button")!.click());
        const input = child()!.querySelector("input")!;
        expect(focused() === input).toBe(true);
        await key("ArrowLeft");
        await key("Escape", { isComposing: true });
        expect(focused() === input).toBe(true);
        await key("Escape");
        expect(child()!.querySelector("input")).toBeNull();
        await key("Escape");
        expect(focused() === buttons[0]).toBe(true);
        await key("Escape", { isComposing: true });
        expect(f.menu()).not.toBeNull();
        buttons[0].blur();
        await key("Escape");
        expect(f.menu()).toBeNull();
        expect(focused() === f.viewport).toBe(true);
    } finally {
        await f.cleanup();
    }
});

test("资产分类与背板颜色按左键或 Esc 返回原入口，节点菜单随视口提交关闭", async () => {
    for (const [type, label] of [
        [CanvasNodeType.Image, "设置资产分类"],
        [CanvasNodeType.Frame, "设置背板颜色"],
    ] as const) {
        const f = await mount({ id: "n", type, title: "测试", position: { x: 0, y: 0 }, width: 320, height: 180 });
        try {
            const trigger = () => Array.from(f.menu()!.querySelectorAll("button")).find((b) => b.textContent?.includes(label))!;
            trigger().focus();
            for (const back of ["ArrowLeft", "Escape"]) {
                await key("ArrowRight");
                expect(f.menu()!.querySelector("[aria-label='返回媒体操作']")).not.toBeNull();
                await key(back);
                expect(document.activeElement === trigger()).toBe(true);
            }
            f.preview({ x: 10, y: 20, k: 1 });
            f.commit();
            expect(f.menu()).toBeNull();
        } finally {
            await f.cleanup();
        }
    }
});

test("有资源标识的图片可复制图片和地址，空图片节点不可复制", async () => {
    for (const storageKey of ["resource:photo", undefined]) {
        const f = await mount({ id: "photo", title: "图片", type: CanvasNodeType.Image, position: { x: 0, y: 0 }, width: 320, height: 180, metadata: { storageKey } });
        try {
            const buttons = Array.from(f.menu()!.querySelectorAll("button"));
            for (const label of ["复制图片", "复制图片地址"]) {
                expect(buttons.find((button) => button.textContent?.trim() === label)?.disabled).toBe(!storageKey);
            }
        } finally {
            await f.cleanup();
        }
    }
});

test("长按空白打开新增浮层，松手保留，移动和第二指取消长按", async () => {
    const f = await mount();
    const hold = () =>
        act(async () => {
            await new Promise((resolve) => setTimeout(resolve, 550));
        });
    try {
        await f.touch("pointerdown");
        await hold();
        await f.touch("pointerup");
        expect(f.menu()).not.toBeNull();
        expect(f.menu()!.parentElement).toBe(document.body);
        expect(f.menu()!.classList.contains("canvas-create-context-panel")).toBe(true);
        expect(document.querySelectorAll(".canvas-context-panel")).toHaveLength(1);
        await act(async () => document.body.dispatchEvent(new dom.PointerEvent("pointerdown", { bubbles: true }) as unknown as Event));
        await f.touch("pointerdown");
        await f.touch("pointermove", 125, 125);
        await hold();
        expect(f.menu()).toBeNull();
        await f.touch("pointerup", 125, 125);
        await f.touch("pointerdown");
        await f.touch("pointerdown", 200, 200, 2);
        await hold();
        expect(f.menu()).toBeNull();
        await f.touch("pointerup", 200, 200, 2);
        await f.touch("pointerup");
        await f.touch("pointerdown");
        await f.touch("pointercancel");
        await hold();
        expect(f.menu()).toBeNull();
    } finally {
        await f.cleanup();
    }
});

for (const earlyContextMenu of [true, false]) {
    test(`右键${earlyContextMenu ? "松开前" : "松开后"}弹出菜单，轻微移动不关闭`, async () => {
        const f = await mount();
        try {
            await f.pointer("pointerdown");
            if (earlyContextMenu) await f.contextMenu();
            await f.pointer("pointermove", 102, 101);
            await f.pointer("pointerup", 102, 101);
            if (!earlyContextMenu) await f.contextMenu();
            expect(f.menu()).not.toBeNull();
            expect(f.commits).toEqual([]);
            const upload = Array.from(f.menu()!.querySelectorAll("button")).find((button) => button.textContent?.includes("上传到这里"))!;
            await act(async () => upload.dispatchEvent(new dom.PointerEvent("pointerdown", { bubbles: true, button: 0 }) as unknown as Event));
            expect(f.menu()).not.toBeNull();
            await act(async () => upload.click());
            expect(f.uploads()).toBe(1);
            expect(f.menu()).toBeNull();
        } finally {
            await f.cleanup();
        }
    });
}

test("右键拖动提交视口并抑制菜单，下一次右键仍可打开，外部点击关闭", async () => {
    const f = await mount();
    try {
        await f.pointer("pointerdown");
        await f.pointer("pointermove", 120, 130);
        await f.pointer("pointerup", 120, 130);
        await f.contextMenu();
        expect(f.commits).toEqual([{ x: 20, y: 30, k: 1 }]);
        expect(f.menu()).toBeNull();
        await f.pointer("pointerdown");
        await f.contextMenu();
        await f.pointer("pointerup");
        expect(f.menu()).not.toBeNull();
        await act(async () => document.body.dispatchEvent(new dom.PointerEvent("pointerdown", { bubbles: true, button: 0 }) as unknown as Event));
        expect(f.menu()).toBeNull();
    } finally {
        await f.cleanup();
    }
});
