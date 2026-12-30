import { afterAll, expect, test } from "bun:test";
import { Window } from "happy-dom";
import type { ComponentProps } from "react";

const dom = new Window({ url: "http://localhost/" });
const observers = new Set<TestResizeObserver>();
class TestResizeObserver {
    elements = new Set<Element>();
    constructor(readonly callback: () => void) {
        observers.add(this);
    }
    observe(element: Element) {
        this.elements.add(element);
    }
    unobserve(element: Element) {
        this.elements.delete(element);
    }
    disconnect() {
        this.elements.clear();
        observers.delete(this);
    }
}
for (const [key, value] of Object.entries({
    window: dom,
    document: dom.document,
    navigator: dom.navigator,
    HTMLElement: dom.HTMLElement,
    HTMLButtonElement: dom.HTMLButtonElement,
    HTMLInputElement: dom.HTMLInputElement,
    ShadowRoot: dom.ShadowRoot,
    Element: dom.Element,
    Node: dom.Node,
    SVGElement: dom.SVGElement,
    MutationObserver: dom.MutationObserver,
    ResizeObserver: TestResizeObserver,
    getComputedStyle: dom.getComputedStyle.bind(dom),
    IS_REACT_ACT_ENVIRONMENT: true,
}))
    Object.defineProperty(globalThis, key, { configurable: true, writable: true, value });

const { act, useState } = await import("react");
const { createRoot } = await import("react-dom/client");
const { CanvasZoomControls } = await import("../../src/components/canvas/canvas-zoom-controls");
const { CanvasToolbar } = await import("../../src/components/canvas/canvas-toolbar");
const { CanvasAppearanceControls } = await import("../../src/components/canvas/canvas-appearance-controls");
const { useCanvasInteractionPreferences } = await import("../../src/components/canvas/use-canvas-interaction-preferences");
const { getActiveUserScope, setActiveUserScope } = await import("../../src/lib/user-scope");
const { canvasThemes } = await import("../../src/lib/canvas-theme");
const { clearToolbarPrefs, defaultToolbarPrefs, persistToolbarPrefs } = await import("../../src/lib/canvas/tool-registry");
afterAll(() => dom.happyDOM.abort());

// happy-dom does not compile Tailwind; supply the inset used by the measured layout.
const insetStyle = document.createElement("style");
insetStyle.textContent = ".canvas-main-toolbar { left: 12px; }";
document.head.append(insetStyle);

const noop = () => {};
const rect = (left: number, top: number, width: number, height: number) => new dom.DOMRect(left, top, width, height);

test("真实缩放组件按完整外壳避让，变宽后换行，收窄后回到同排", async () => {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    let controlsWidth = 400;
    const originalRect = dom.HTMLElement.prototype.getBoundingClientRect;
    const originalOffsetParent = Object.getOwnPropertyDescriptor(dom.HTMLElement.prototype, "offsetParent");
    dom.HTMLElement.prototype.getBoundingClientRect = function () {
        if (this.tagName === "MAIN") return rect(0, 0, 1000, 800);
        if (this.classList.contains("canvas-workspace-zoom-controls")) return rect(20, 720, controlsWidth, 32);
        if (this.classList.contains("canvas-main-toolbar")) return rect(0, 740, 1000, 44);
        if (this.parentElement?.classList.contains("canvas-main-toolbar")) return rect(300, 740, 400, 44);
        if (this.parentElement?.classList.contains("canvas-workspace-zoom-controls")) return rect(20, 720, controlsWidth, 28);
        return originalRect.call(this);
    };
    Object.defineProperty(dom.HTMLElement.prototype, "offsetParent", {
        configurable: true,
        get() {
            return this.closest("main");
        },
    });
    try {
        await act(async () =>
            root.render(
                <main>
                    <div className="canvas-main-toolbar" style={{ left: 16 }}>
                        <div className="canvas-floating-dock" />
                    </div>
                    <div className="canvas-workspace-zoom-controls">
                        <CanvasZoomControls scale={1} onScaleChange={noop} onFitContent={noop} isMiniMapOpen={false} onToggleMiniMap={noop} onOpenShortcuts={noop} />
                    </div>
                </main>,
            ),
        );
        const shell = host.querySelector<HTMLElement>(".canvas-workspace-zoom-controls")!;
        const toolbar = host.querySelector<HTMLElement>(".canvas-main-toolbar")!;
        expect(toolbar.style.getPropertyValue("--canvas-main-toolbar-shift")).toBe("136px");
        expect(300 + 136).toBeGreaterThanOrEqual(20 + controlsWidth + 16);
        expect(shell.style.bottom).toBe("22px");
        const observer = [...observers].find((item) => item.elements.has(shell));
        expect(observer).toBeDefined();

        controlsWidth = 600;
        await act(async () => observer!.callback());
        expect(shell.style.bottom).toBe("76px");
        expect(shell.dataset.bottomLayout).toBe("stacked");
        expect(shell.style.maxWidth).toBe("980px");
        expect(toolbar.style.getPropertyValue("--canvas-main-toolbar-max-width")).toBe("980px");

        controlsWidth = 300;
        await act(async () => observer!.callback());
        expect(shell.style.bottom).toBe("22px");
        expect(toolbar.style.getPropertyValue("--canvas-main-toolbar-shift")).toBe("36px");
        await act(async () => root.unmount());
        expect(observer!.elements.size).toBe(0);
        expect(toolbar.style.getPropertyValue("--canvas-main-toolbar-shift")).toBe("");
        expect(toolbar.style.getPropertyValue("--canvas-main-toolbar-max-width")).toBe("");
        expect(shell.style.maxWidth).toBe("");
        expect(shell.style.bottom).toBe("");
    } finally {
        await act(async () => root.unmount());
        dom.HTMLElement.prototype.getBoundingClientRect = originalRect;
        if (originalOffsetParent) Object.defineProperty(dom.HTMLElement.prototype, "offsetParent", originalOffsetParent);
        else Reflect.deleteProperty(dom.HTMLElement.prototype, "offsetParent");
        host.remove();
    }
});

function MainToolbarHarness({ onCommand = noop, selectedCount = 2, isProjectLinked = false }: { onCommand?: (command: string) => void; selectedCount?: number; isProjectLinked?: boolean }) {
    const [canvasTool, setCanvasTool] = useState<"move" | "box-select">("box-select");
    const props: ComponentProps<typeof CanvasToolbar> = {
        selectedCount,
        workspaceMode: "professional",
        canvasTool,
        onToolChange: setCanvasTool,
        isProjectLinked,
        canUndo: true,
        canRedo: true,
        appearance: { mode: "light" },
        backgroundMode: "dots",
        interaction: useCanvasInteractionPreferences(getActiveUserScope()),
        showImageInfo: true,
        onAddImage: noop,
        onAddVideo: noop,
        onAddAudio: noop,
        onAddText: noop,
        onChooseStyle: noop,
        onAddScript: noop,
        onAddFrame: noop,
        onAddFolder: noop,
        onAddDrawing: noop,
        onAddExtensionNode: noop,
        onAddWorkflow: noop,
        onOpenPrevis: () => onCommand("previs"),
        onUndo: () => onCommand("undo"),
        onRedo: () => onCommand("redo"),
        onUpload: noop,
        onDelete: () => onCommand("delete"),
        onClear: () => onCommand("clear"),
        onDeselect: noop,
        onAppearanceChange: noop,
        onSaveAppearanceDefault: noop,
        onBackgroundModeChange: noop,
        onShowImageInfoChange: noop,
        onOpenWorkspace: noop,
        onOpenMyAssets: noop,
        onOpenProjectCharacters: noop,
        onOpenPoseLibrary: noop,
    };
    return <CanvasToolbar {...props} dockPlacement="bottom" />;
}

test("滚轮、点距与吸附跨画布记忆，切换账号时隔离", async () => {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const previousScope = getActiveUserScope();
    function Controls() {
        const interaction = useCanvasInteractionPreferences(getActiveUserScope());
        return (
            <>
                <CanvasAppearanceControls
                    appearance={{ mode: "light" }}
                    backgroundMode="dots"
                    colorTheme="light"
                    theme={canvasThemes.light}
                    interaction={interaction}
                    onAppearanceChange={noop}
                    onSaveAppearanceDefault={noop}
                    onBackgroundModeChange={noop}
                />
                <CanvasZoomControls
                    scale={1}
                    onScaleChange={noop}
                    onFitContent={noop}
                    isMiniMapOpen={false}
                    onToggleMiniMap={noop}
                    onOpenShortcuts={noop}
                    snapToGrid={interaction.snapToGrid}
                    onSnapToGridChange={(snapToGrid) => interaction.update({ snapToGrid })}
                />
            </>
        );
    }
    const option = (label: string) =>
        Array.from(host.querySelectorAll("label"))
            .find((element) => element.textContent === label)!
            .querySelector("input")!;
    const expectDefaults = () => {
        expect(option("自动").checked).toBe(true);
        expect(option("自适应").checked).toBe(true);
        expect(host.querySelector('[aria-label="开启网格吸附"]')).not.toBeNull();
    };
    try {
        setActiveUserScope("canvas-interaction-a");
        await act(async () => root.render(<Controls key="one" />));
        expectDefaults();
        await act(async () => option("灵敏").click());
        await act(async () => option("疏点").click());
        await act(async () => host.querySelector<HTMLButtonElement>('[aria-label="开启网格吸附"]')!.click());
        await act(async () => root.render(<Controls key="two" />));
        expect(option("灵敏").checked).toBe(true);
        expect(option("疏点").checked).toBe(true);
        expect(host.querySelector('[aria-label="关闭网格吸附"]')).not.toBeNull();
        setActiveUserScope("canvas-interaction-b");
        await act(async () => root.render(<Controls key="two" />));
        expectDefaults();
        await act(async () => option("标准").click());
        setActiveUserScope("canvas-interaction-a");
        await act(async () => root.render(<Controls key="two" />));
        expect(option("灵敏").checked).toBe(true);
    } finally {
        await act(async () => root.unmount());
        host.remove();
        setActiveUserScope(previousScope);
    }
});

test("真实主工具条保留命令与模式切换", async () => {
    clearToolbarPrefs("main");
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const calls: string[] = [];
    try {
        await act(async () => root.render(<MainToolbarHarness onCommand={(command) => calls.push(command)} />));
        const dock = host.querySelector<HTMLElement>('[role="toolbar"]')!;
        expect(dock).not.toBeNull();
        expect([...dock.querySelectorAll("button")].map((button) => button.getAttribute("aria-label"))).toEqual(expect.arrayContaining(["区域选择", "抓手工具", "添加节点", "素材库", "撤销", "重做", "工具栏设置"]));
        const select = dock.querySelector<HTMLButtonElement>('[aria-label="区域选择"]')!;
        await act(async () => {
            select.focus();
            select.dispatchEvent(new dom.KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true }));
        });
        const grab = dock.querySelector<HTMLButtonElement>('[aria-label="抓手工具"]')!;
        expect(grab.getAttribute("aria-checked")).toBe("true");
        expect(select.getAttribute("aria-checked")).toBe("false");
        expect(document.activeElement).toBe(grab);
        expect(dock.querySelectorAll('[aria-checked="true"]')).toHaveLength(1);
        for (const label of ["撤销", "重做"]) {
            await act(async () => dock.querySelector<HTMLButtonElement>(`[aria-label="${label}"]`)!.click());
        }
        expect(dock.querySelector('[aria-label="删除 2 个节点"]')).not.toBeNull();
        expect(dock.querySelector('[aria-label="清空画布"]')).not.toBeNull();
        expect(calls).toEqual(["undo", "redo"]);
        const add = dock.querySelector<HTMLButtonElement>('[aria-label="添加节点"]')!;
        await act(async () => add.click());
        expect(add.getAttribute("aria-expanded")).toBe("true");
        await act(async () => document.dispatchEvent(new dom.KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
        expect(add.getAttribute("aria-expanded")).toBe("false");
    } finally {
        await act(async () => root.unmount());
        host.remove();
        clearToolbarPrefs("main");
    }
});

test("添加菜单按名称或徽标搜索，支持键盘选取、中文输入与逐级退出", async () => {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const calls: string[] = [];
    const key = (value: string, isComposing = false) =>
        act(async () => {
            document.activeElement!.dispatchEvent(new dom.KeyboardEvent("keydown", { key: value, bubbles: true, cancelable: true, isComposing }));
        });
    try {
        await act(async () => root.render(<MainToolbarHarness onCommand={(command) => calls.push(command)} />));
        const add = host.querySelector<HTMLButtonElement>('[aria-label="添加节点"]')!;
        await act(async () => add.click());
        const toggle = host.querySelector<HTMLButtonElement>('button[aria-label="搜索节点"]')!;
        await act(async () => toggle.click());
        const input = () => host.querySelector<HTMLInputElement>('input[type="search"]')!;
        const type = (value: string) =>
            act(async () => {
                Object.getOwnPropertyDescriptor(dom.HTMLInputElement.prototype, "value")!.set!.call(input(), value);
                input().dispatchEvent(new dom.Event("input", { bubbles: true }));
            });
        expect(document.activeElement).toBe(input());
        await type("不存在的节点");
        expect(host.textContent).toContain("没有匹配的节点");
        await key("Enter");
        await type("引擎");
        await key("Enter", true);
        expect(calls).toEqual([]);
        await key("ArrowDown");
        expect(document.activeElement?.textContent).toContain("世界引擎");
        await key("ArrowUp");
        expect(document.activeElement).toBe(input());
        await key("Escape");
        expect(input().value).toBe("");
        await key("Escape");
        expect(document.activeElement).toBe(toggle);
        expect(add.getAttribute("aria-expanded")).toBe("true");
        await key("Escape");
        expect(add.getAttribute("aria-expanded")).toBe("false");
        expect(document.activeElement).toBe(add);
        await act(async () => add.click());
        await act(async () => host.querySelector<HTMLButtonElement>('button[aria-label="搜索节点"]')!.click());
        await type(" 3d ");
        await key("Enter");
        expect(calls).toEqual(["previs"]);
        expect(add.getAttribute("aria-expanded")).toBe("false");
    } finally {
        await act(async () => root.unmount());
        host.remove();
    }
});

test("真实主工具条按用户顺序直接显示可见命令", async () => {
    const defaults = defaultToolbarPrefs("main");
    persistToolbarPrefs("main", { order: ["tool-pose-library", ...defaults.order.filter((id) => id !== "tool-pose-library")], hidden: ["tool-workspace", "tool-clear"] });
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    try {
        await act(async () => root.render(<MainToolbarHarness />));
        const labels = [...host.querySelectorAll('[role="toolbar"] button')].map((button) => button.getAttribute("aria-label"));
        expect(labels[0]).toBe("姿势库");
        expect(labels).toContain("重做");
        expect(labels).toContain("画布外观");
        expect(labels).toContain("工具栏设置");
    } finally {
        await act(async () => root.unmount());
        host.remove();
        clearToolbarPrefs("main");
    }
});

test("没有选区或已关联项目时命令状态明确，全隐藏仍可恢复工具栏", async () => {
    clearToolbarPrefs("main");
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    try {
        await act(async () => root.render(<MainToolbarHarness selectedCount={0} isProjectLinked />));
        expect(host.querySelector('[aria-label="素材库"]')).toBeNull();
        expect(host.querySelector<HTMLButtonElement>('[aria-label="删除选中节点"]')?.disabled).toBe(true);
        const defaults = defaultToolbarPrefs("main");
        persistToolbarPrefs("main", { order: defaults.order, hidden: defaults.order });
        await act(async () => root.render(<MainToolbarHarness key="hidden" />));
        expect(host.querySelectorAll('[role="toolbar"] button')).toHaveLength(1);
        expect(host.querySelector('[aria-label="工具栏设置"]')).not.toBeNull();
    } finally {
        await act(async () => root.unmount());
        clearToolbarPrefs("main");
        host.remove();
    }
});

test.each([390, 768, 1440, 2048])("真实底部控件在 %ipx 视口内按 Agent 停靠宽度避让", async (viewportWidth) => {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    let agentWidth = viewportWidth >= 992 ? 400 : 0;
    const rowWidth = () => viewportWidth - agentWidth;
    const toolbarWidth = () => Math.min(540, rowWidth() - 88);
    const controlsWidth = () => Math.min(460, rowWidth() - 88);
    const originalRect = dom.HTMLElement.prototype.getBoundingClientRect;
    const originalOffsetParent = Object.getOwnPropertyDescriptor(dom.HTMLElement.prototype, "offsetParent");
    dom.HTMLElement.prototype.getBoundingClientRect = function () {
        if (this.tagName === "MAIN") return rect(0, 0, rowWidth(), 844);
        if (this.classList.contains("canvas-workspace-zoom-controls")) return rect(76, 730, controlsWidth(), 38);
        if (this.classList.contains("canvas-main-toolbar")) return rect(12, 786, rowWidth() - 24, 46);
        if (this.parentElement?.classList.contains("canvas-main-toolbar")) return rect((rowWidth() - toolbarWidth()) / 2, 786, toolbarWidth(), 46);
        return originalRect.call(this);
    };
    Object.defineProperty(dom.HTMLElement.prototype, "offsetParent", {
        configurable: true,
        get() {
            return this.closest("main");
        },
    });
    try {
        await act(async () =>
            root.render(
                <div className="app-user-workspace" data-agent-docked={agentWidth > 0}>
                    <main>
                        <MainToolbarHarness />
                        <div className="canvas-workspace-zoom-controls">
                            <CanvasZoomControls scale={1} onScaleChange={noop} onFitContent={noop} onAutoArrange={noop} onHideNodeConnectionsChange={noop} isMiniMapOpen={false} onToggleMiniMap={noop} onOpenShortcuts={noop} />
                        </div>
                    </main>
                </div>,
            ),
        );
        const shell = host.querySelector<HTMLElement>(".canvas-workspace-zoom-controls")!;
        const toolbar = host.querySelector<HTMLElement>(".canvas-main-toolbar")!;
        const observer = [...observers].find((item) => item.elements.has(shell))!;
        const verify = () => {
            const shift = Number.parseFloat(toolbar.style.getPropertyValue("--canvas-main-toolbar-shift")) || 0;
            const toolbarLeft = (rowWidth() - toolbarWidth()) / 2 + shift;
            expect(toolbarLeft).toBeGreaterThanOrEqual(76);
            expect(toolbarLeft + toolbarWidth()).toBeLessThanOrEqual(rowWidth() - 12);
            expect(shell.style.maxWidth).toBe(`${rowWidth() - 88}px`);
            if (shell.dataset.bottomLayout === "inline") expect(toolbarLeft).toBeGreaterThanOrEqual(76 + controlsWidth() + 12);
            else expect(Number.parseFloat(shell.style.bottom)).toBeGreaterThanOrEqual(844 - 786 + 12);
        };
        verify();
        agentWidth = 0;
        await act(async () => {
            host.querySelector<HTMLElement>(".app-user-workspace")!.dataset.agentDocked = "false";
            observer.callback();
        });
        verify();
    } finally {
        await act(async () => root.unmount());
        dom.HTMLElement.prototype.getBoundingClientRect = originalRect;
        if (originalOffsetParent) Object.defineProperty(dom.HTMLElement.prototype, "offsetParent", originalOffsetParent);
        else Reflect.deleteProperty(dom.HTMLElement.prototype, "offsetParent");
        host.remove();
    }
});

test("精确缩放随短屏和工具条重新定位，键盘退出后还焦，移出焦点时收起", async () => {
    const host = document.createElement("main");
    document.body.append(host);
    const root = createRoot(host);
    const scales: number[] = [];
    try {
        await act(async () =>
            root.render(
                <>
                    <div className="canvas-topbar" />
                    <CanvasZoomControls scale={1} onScaleChange={(value) => scales.push(value)} onFitContent={noop} isMiniMapOpen={false} onToggleMiniMap={noop} onOpenShortcuts={noop} />
                </>,
            ),
        );
        const controls = host.querySelector<HTMLElement>(".canvas-zoom-controls")!;
        const trigger = host.querySelector<HTMLButtonElement>('[aria-label="精确缩放"]')!;
        host.querySelector<HTMLElement>(".canvas-topbar")!.getBoundingClientRect = () => rect(0, 0, 400, 64) as unknown as DOMRect;
        let top = 196;
        let left = 290;
        controls.getBoundingClientRect = () => rect(20, top, 320, 36) as unknown as DOMRect;
        trigger.getBoundingClientRect = () => rect(left, top, 40, 32) as unknown as DOMRect;
        await act(async () => trigger.click());
        const panel = host.querySelector<HTMLElement>('[role="dialog"]')!;
        const input = panel.querySelector<HTMLInputElement>('[aria-label="缩放百分比"]')!;
        const slider = panel.querySelector<HTMLInputElement>('input[type="range"]')!;
        expect(document.activeElement).toBe(input);
        expect(panel.style.maxHeight).toBe("112px");
        expect(panel.classList.contains("overflow-y-auto")).toBe(true);
        Object.defineProperty(panel, "offsetWidth", { value: 220 });
        const resize = [...observers].find((observer) => observer.elements.has(trigger))!;
        await act(async () => resize.callback());
        expect(panel.style.left).toBe("100px");
        left = 144;
        await act(async () => trigger.closest("[data-canvas-wheel-scroll]")!.dispatchEvent(new dom.Event("scroll")));
        expect(panel.style.left).toBe("34px");
        top = 484;
        await act(async () => window.dispatchEvent(new dom.Event("resize")));
        expect(panel.style.maxHeight).toBe("400px");
        await act(async () => slider.focus());
        const arrow = new dom.KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true, cancelable: true });
        await act(async () => slider.dispatchEvent(arrow));
        expect(arrow.defaultPrevented).toBe(false);
        await act(async () => {
            input.focus();
            input.value = "250";
            input.dispatchEvent(new dom.Event("input", { bubbles: true }));
            input.dispatchEvent(new dom.KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
        });
        expect(document.activeElement).toBe(trigger);
        expect(trigger.getAttribute("aria-expanded")).toBe("false");
        expect(scales).toEqual([]);
        expect(resize.elements.size).toBe(0);
        await act(async () => trigger.click());
        const next = host.querySelector<HTMLButtonElement>('[aria-label="画布快捷键"]')!;
        await act(async () => next.focus());
        expect(trigger.getAttribute("aria-expanded")).toBe("false");
        expect(document.activeElement).toBe(next);
    } finally {
        await act(async () => root.unmount());
        host.remove();
    }
});

test("真实视图控制保留缩放、快速比例、连线、小地图及快捷键入口", async () => {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const scales: number[] = [];
    const calls: string[] = [];
    function ViewControls() {
        const [scale, setScale] = useState(1);
        const [minimap, setMinimap] = useState(false);
        const [hideConnections, setHideConnections] = useState(false);
        return (
            <CanvasZoomControls
                scale={scale}
                onScaleChange={(next) => {
                    scales.push(next);
                    setScale(next);
                }}
                onFitContent={() => calls.push("fit")}
                onAutoArrange={() => calls.push("arrange")}
                hideNodeConnections={hideConnections}
                onHideNodeConnectionsChange={setHideConnections}
                isMiniMapOpen={minimap}
                onToggleMiniMap={() => setMinimap((value) => !value)}
                onOpenShortcuts={() => calls.push("shortcuts")}
            />
        );
    }
    const click = async (label: string) => act(async () => host.querySelector<HTMLButtonElement>(`[aria-label="${label}"]`)!.click());
    try {
        await act(async () => root.render(<ViewControls />));
        expect(host.querySelector('[aria-label="放大画布"]')).toBeNull();
        await click("精确缩放");
        const precision = host.querySelector<HTMLButtonElement>('[aria-label="精确缩放"]')!;
        expect(precision.getAttribute("aria-expanded")).toBe("true");
        const half = [...host.querySelectorAll("button")].find((button) => button.textContent === "50%")!;
        await act(async () => half.click());
        expect(scales.at(-1)).toBe(0.5);
        const field = host.querySelector<HTMLInputElement>('[aria-label="缩放百分比"]')!;
        expect(field.value).toBe("50");
        const typeZoom = async (text: string) => {
            await act(async () => {
                field.focus();
                field.value = text;
                field.dispatchEvent(new dom.Event("input", { bubbles: true }));
            });
        };
        await typeZoom("83%");
        await act(async () => field.dispatchEvent(new dom.KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
        expect(scales.at(-1)).toBe(0.83);
        await typeZoom("300");
        await act(async () => field.blur());
        expect(scales.at(-1)).toBe(3);
        expect(field.value).toBe("300");
        await typeZoom("999");
        await act(async () => field.dispatchEvent(new dom.KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
        expect(scales.at(-1)).toBe(8);
        expect(field.value).toBe("800");
        const slider = host.querySelector<HTMLInputElement>('[aria-label="精确缩放画布"]')!;
        expect(slider.max).toBe("800");
        expect(slider.value).toBe("800");
        await typeZoom("0");
        await act(async () => field.blur());
        expect(scales.at(-1)).toBe(0.05);
        await typeZoom("");
        await act(async () => field.blur());
        expect(field.value).toBe("5");
        await typeZoom("74");
        await act(async () => document.body.dispatchEvent(new dom.PointerEvent("pointerdown", { bubbles: true })));
        expect(scales).toEqual([0.5, 0.83, 3, 8, 0.05, 0.74]);
        expect(precision.getAttribute("aria-expanded")).toBe("false");
        await click("精确缩放");
        await click("适应画布");
        await act(async () => document.dispatchEvent(new dom.KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
        expect(precision.getAttribute("aria-expanded")).toBe("false");
        await click("打开小地图");
        expect(host.querySelector('[aria-label="关闭小地图"]')?.getAttribute("aria-pressed")).toBe("true");
        await click("设置隐藏节点连线");
        expect(host.querySelector('[aria-label="显示全部连线"]')?.getAttribute("aria-pressed")).toBe("true");
        await click("自动整理节点");
        await click("画布快捷键");
        expect(calls).toEqual(["fit", "arrange", "shortcuts"]);
    } finally {
        await act(async () => root.unmount());
        host.remove();
    }
});
