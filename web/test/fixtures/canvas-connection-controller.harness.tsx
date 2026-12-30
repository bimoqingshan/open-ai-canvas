import { afterAll, expect, test } from "bun:test";
import { Window } from "happy-dom";
import type { CanvasNodeData, CanvasConnection } from "../../src/types/canvas";

const dom = new Window({ url: "http://localhost/" });
const frames = new Map<number, FrameRequestCallback>();
let frameId = 0;
const originals = new Map<string, PropertyDescriptor | undefined>();
for (const [key, value] of Object.entries({
    window: dom,
    requestAnimationFrame: (fn: FrameRequestCallback) => {
        frames.set(++frameId, fn);
        return frameId;
    },
    cancelAnimationFrame: (id: number) => frames.delete(id),
    document: dom.document,
    navigator: dom.navigator,
    HTMLElement: dom.HTMLElement,
    Element: dom.Element,
    Node: dom.Node,
    SVGElement: dom.SVGElement,
    getComputedStyle: dom.getComputedStyle.bind(dom),
    IS_REACT_ACT_ENVIRONMENT: true,
})) {
    originals.set(key, Object.getOwnPropertyDescriptor(globalThis, key));
    Object.defineProperty(globalThis, key, { configurable: true, writable: true, value });
}
const { act, useRef, useState } = await import("react");
const { createRoot } = await import("react-dom/client");
const { App } = await import("antd");
const { useCanvasConnectionController } = await import("../../src/pages/canvas/use-canvas-connection-controller");
const { CanvasConnectionDrafts } = await import("../../src/components/canvas/canvas-connection-drafts");
const { defaultConfig } = await import("../../src/stores/use-config-store");
const { canvasThemes } = await import("../../src/lib/canvas-theme");
const { CanvasNodeType } = await import("../../src/types/canvas");
const { CANVAS_GRAPHICS_VIEWPORT_PREVIEW_EVENT } = await import("../../src/lib/canvas/canvas-live-viewport");

afterAll(() => {
    dom.happyDOM.abort();
    for (const [key, value] of originals) {
        if (value) Object.defineProperty(globalThis, key, value);
        else Reflect.deleteProperty(globalThis, key);
    }
});

const noop = () => {};
const nodes: CanvasNodeData[] = [
    { id: "source", title: "来源", type: CanvasNodeType.Text, position: { x: 0, y: 0 }, width: 100, height: 100 },
    { id: "front", title: "前景", type: CanvasNodeType.Text, position: { x: 300, y: 0 }, width: 200, height: 200 },
    { id: "back", title: "后景", type: CanvasNodeType.Text, position: { x: 300, y: 0 }, width: 200, height: 200 },
];

async function mount() {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    let controller!: ReturnType<typeof useCanvasConnectionController>;
    let edges: CanvasConnection[] = [];
    let hit: Element | null = null;
    const commits: number[] = [];
    const replacements: string[] = [];
    const originalHit = document.elementFromPoint;
    document.elementFromPoint = (x, y) => (x === 900 && y === 500 ? null : hit);
    function Harness() {
        const [items, setNodes] = useState(nodes);
        const [connections, setConnections] = useState<CanvasConnection[]>([]);
        const nodesRef = useRef(items);
        nodesRef.current = items;
        const connectionsRef = useRef(connections);
        connectionsRef.current = connections;
        const viewportRef = useRef({ x: 0, y: 0, k: 1 });
        const containerRef = useRef<HTMLDivElement>(null);
        edges = connections;
        controller = useCanvasConnectionController({
            projectId: "test",
            containerRef,
            config: defaultConfig,
            defaultDrawingEngine: "excalidraw",
            nodesRef,
            connectionsRef,
            viewportRef,
            scriptScrollTopById: {},
            edgePanViewport: {
                viewportRef,
                readContainerRect: () => ({ left: 0, top: 0, width: 1000, height: 600 }),
                preview: (next) => {
                    viewportRef.current = next;
                },
                commit: (next) => commits.push(next.x),
            },
            screenToCanvas: (x, y) => ({ x: x - viewportRef.current.x, y: y - viewportRef.current.y }),
            setNodes,
            setConnections,
            setSelectedNodeIds: noop,
            setSelectedConnectionId: noop,
            setContextMenu: noop,
            setDialogNodeId: noop,
            setDrawingNodeId: noop,
            onReplaceReference: (target, old, source) => replacements.push([target, old.nodeId, source].join("/")),
        });
        return (
            <div ref={containerRef} data-canvas-viewport>
                <button onPointerDown={(event) => controller.handleConnectStart(event, "source", "source")}>start</button>
                <button onPointerDown={(event) => controller.startBatchConnection(event, ["source"])}>batch</button>
                <div data-canvas-world-layer />
                <div data-canvas-no-zoom />
                {items.map((node) => (
                    <div key={node.id} className="node-element" data-node-id={node.id}>
                        <span onPointerUp={(event) => controller.handleConnectDrop(event, node.id)}>{node.title}</span>
                        <div className="ant-popover">
                            <div data-reference-chip data-target-node-id={node.id} data-reference-node-id="other" />
                        </div>
                        <div role="menu" />
                        <div className="ant-select-dropdown" />
                        <div data-connection-create-menu />
                        <div className="canvas-node-composer-references">
                            <div data-reference-chip data-target-node-id={node.id} data-reference-node-id="other" />
                        </div>
                    </div>
                ))}
                <CanvasConnectionDrafts
                    containerRef={containerRef}
                    viewport={viewportRef.current}
                    theme={canvasThemes.dark}
                    connectingParams={controller.connectingParams}
                    batchConnectionPreview={controller.batchConnectionPreview}
                    getMouseWorld={controller.getMouseWorld}
                    subscribeMouseWorld={controller.subscribeMouseWorld}
                    nodeById={new Map(items.map((node) => [node.id, node]))}
                    scriptScrollTopById={{}}
                />
            </div>
        );
    }
    await act(async () =>
        root.render(
            <App>
                <Harness />
            </App>,
        ),
    );
    const event = (type: string, x: number, y: number, buttons = type === "pointerdown" || type === "pointermove" ? 1 : 0, pointerId = 1) =>
        new dom.PointerEvent(type, { bubbles: true, pointerType: "mouse", pointerId, clientX: x, clientY: y, button: type === "pointermove" ? -1 : 0, buttons });
    const flush = (now: number) => {
        const pending = [...frames.values()];
        frames.clear();
        pending.forEach((fn) => fn(now));
    };
    return {
        host,
        commits,
        replacements,
        tick: (now: number) => act(() => flush(now)),
        controller: () => controller,
        edges: () => edges,
        hit: (id: string | null) => {
            hit = id ? host.querySelector(`[data-node-id="${id}"] span`) : null;
        },
        surface: (selector: string) => {
            hit = host.querySelector(selector);
            expect(hit, selector).not.toBeNull();
        },
        lost: async (type = "lostpointercapture", outside = false, pointerId = 1, buttons = 0) => {
            const target = outside ? document.body : host.querySelector("[data-canvas-viewport]")!;
            await act(async () => target.dispatchEvent(event(type, buttons ? 400 : 900, buttons ? 100 : 500, buttons, pointerId)));
        },
        start: async (batch = false, button = 0) => {
            await act(async () =>
                host.querySelectorAll("button")[batch ? 1 : 0].dispatchEvent(new dom.PointerEvent("pointerdown", { bubbles: true, cancelable: true, pointerType: "mouse", pointerId: 1, clientX: 100, clientY: 50, button, buttons: [1, 4, 2][button] })),
            );
        },
        drop: async (id: string, button = 0) => {
            await act(async () => host.querySelector(`[data-node-id="${id}"] span`)!.dispatchEvent(new dom.PointerEvent("pointerup", { bubbles: true, pointerId: 1, button, clientX: 100, clientY: 50 })));
        },
        pointer: async (type: string, x = 400, y = 100) => {
            await act(async () => {
                window.dispatchEvent(event(type, x, y));
                if (type === "pointermove") flush(0);
            });
        },
        dispose: async () => {
            await act(async () => root.unmount());
            frames.clear();
            document.elementFromPoint = originalHit;
            host.remove();
        },
    };
}

for (const batch of [false, true]) {
    const mode = batch ? "批量" : "普通";
    test(`${mode}连接点忽略中键和右键，松手不会快速新建或连线`, async () => {
        const h = await mount();
        try {
            for (const button of [1, 2]) {
                await h.start(batch, button);
                expect(h.controller().connectingParams).toBeNull();
                expect(h.controller().batchConnectionPreview).toBeNull();
                await h.drop("front", button);
                expect(h.controller().pendingConnectionCreate).toBeNull();
                expect(h.edges()).toHaveLength(0);

                // 主键启动后叠按其他键，最后抬起的是非主键时也不能误提交。
                h.hit("front");
                await h.start(batch);
                expect(h.controller().isConnectionGestureActive()).toBe(true);
                await h.drop("front", button);
                expect(h.controller().isConnectionGestureActive()).toBe(false);
                expect(h.controller().connectingParams).toBeNull();
                expect(h.controller().batchConnectionPreview).toBeNull();
                expect(h.controller().pendingConnectionCreate).toBeNull();
                expect(h.edges()).toHaveLength(0);
            }
        } finally {
            await h.dispose();
        }
    });
    test(`${mode}拖线在画布底面吸到端口，线头预览贴住锚点，抬起按最终位置结算`, async () => {
        const h = await mount();
        try {
            h.surface("[data-canvas-world-layer]");
            await h.start(batch);
            await h.pointer("pointermove", 255, 102);
            expect(h.controller().getMouseWorld()).toEqual({ x: 300, y: 100 });
            expect(h.host.querySelector("[data-canvas-connection-drafts] path")?.getAttribute("d")).toEndWith("300 100");
            await h.pointer("pointerup", 240, 100);
            expect(h.edges()).toHaveLength(0);
            expect(h.controller().pendingConnectionCreate).not.toBeNull();
            await act(async () => h.controller().cancelPendingConnectionCreate());
            await h.start(batch);
            await h.pointer("pointerup", 255, 102);
            expect(h.edges().map((edge) => edge.toNodeId)).toEqual(["back"]);
        } finally {
            await h.dispose();
        }
    });

    test(`${mode}拖线松在菜单、弹层与悬浮面板上不穿透，不替换参考，不开新建`, async () => {
        const h = await mount();
        try {
            for (const selector of ["[role=menu]", ".ant-select-dropdown", "[data-connection-create-menu]", ".ant-popover [data-reference-chip]", "[data-canvas-no-zoom]"]) {
                await h.start(batch);
                h.surface(selector === "[data-canvas-no-zoom]" ? selector : `[data-node-id="front"] ${selector}`);
                await h.pointer("pointermove", 265, 100);
                expect(batch ? h.controller().batchConnectionPreview?.targetNodeId : h.controller().connectionTargetNodeId).toBeNull();
                expect(h.controller().connectionReplaceHover).toBeNull();
                await h.pointer("pointerup", 265, 100);
                expect(h.edges()).toHaveLength(0);
                expect(h.replacements).toEqual([]);
                expect(h.controller().pendingConnectionCreate).toBeNull();
                expect(h.controller().connectingParams).toBeNull();
                expect(h.controller().batchConnectionPreview).toBeNull();
            }
        } finally {
            await h.dispose();
        }
    });

    for (const type of ["lostpointercapture", "pointermove"]) {
        test(`${mode}拖线 ${type} 发现按键已松开时只提交最后一次有效位置，忽略其他指针和迟到的抬起`, async () => {
            const h = await mount();
            try {
                await h.start(batch);
                h.hit("front");
                await h.pointer("pointermove");
                await h.lost(type, false, 2);
                await h.lost(type, false, 1, 1);
                expect(h.edges()).toHaveLength(0);
                await h.lost(type);
                expect(h.edges().map((edge) => edge.toNodeId)).toEqual(["front"]);
                expect(Boolean(h.host.querySelector("[data-canvas-connection-drafts]"))).toBe(false);
                expect(frames.size).toBe(0);
                h.hit("back");
                await h.pointer("pointerup");
                expect(h.edges()).toHaveLength(1);
            } finally {
                await h.dispose();
            }
        });
    }

    test(`${mode}拖线在画布外丢失捕获时清空草稿并停止边缘平移`, async () => {
        const h = await mount();
        try {
            await h.start(batch);
            h.hit("front");
            await h.pointer("pointermove", 990, 100);
            await h.lost("lostpointercapture", true);
            expect(h.edges()).toHaveLength(0);
            expect(Boolean(h.host.querySelector("[data-canvas-connection-drafts]"))).toBe(false);
            expect(frames.size).toBe(0);
        } finally {
            await h.dispose();
        }
    });

    test(`${mode}在按下点附近松在菜单上不触发快速新建，尚未移动就丢捕获时取消`, async () => {
        const h = await mount();
        try {
            await h.start(batch);
            h.surface("[role=menu]");
            await h.pointer("pointerup", 102, 50);
            expect(h.controller().pendingConnectionCreate).toBeNull();
            await h.start(batch);
            h.hit("front");
            await h.lost();
            expect(h.edges()).toHaveLength(0);
            expect(h.controller().pendingConnectionCreate).toBeNull();
            expect(h.controller().connectingParams).toBeNull();
            expect(h.controller().batchConnectionPreview).toBeNull();
        } finally {
            await h.dispose();
        }
    });

    test(`${batch ? "批量" : "普通"}连线在边缘持续跟随，取消停下且不连线`, async () => {
        const h = await mount();
        try {
            await h.start(batch);
            await h.pointer("pointermove", 1000, 150);
            await h.tick(50);
            expect(h.controller().getMouseWorld()).toEqual({ x: 1036, y: 150 });
            expect(h.commits).toEqual([]);
            await h.pointer("pointercancel", 1000, 150);
            expect(h.commits).toEqual([-36]);
            expect(h.edges()).toHaveLength(0);
            expect(frames.size).toBe(0);
        } finally {
            await h.dispose();
        }
    });

    test(`${batch ? "批量" : "普通"}连接只在释放时提交到可见前景节点`, async () => {
        const h = await mount();
        try {
            await h.start(batch);
            h.hit("front");
            await h.pointer("pointermove");
            expect(h.edges()).toHaveLength(0);
            expect(batch ? h.controller().batchConnectionPreview?.targetNodeId : h.controller().connectionTargetNodeId).toBe("front");
            const draft = h.host.querySelector("[data-canvas-connection-drafts]")!;
            const base = draft.querySelector("path")!;
            const beam = draft.querySelector("[data-connection-beam]")!;
            expect(base.parentElement === beam.parentElement).toBe(true);
            expect(base.nextElementSibling === beam).toBe(true);
            expect(base.getAttribute("d")).toEndWith("400 100");
            draft.parentElement!.dispatchEvent(new dom.CustomEvent(CANVAS_GRAPHICS_VIEWPORT_PREVIEW_EVENT, { detail: { x: 80, y: 40, k: 0.5 } }));
            expect((draft.firstElementChild as HTMLElement).style.transform).toBe("translate3d(80px, 40px, 0) scale(0.5)");
            await h.pointer("pointerup");
            expect(h.edges()).toHaveLength(1);
            expect(h.edges()[0].toNodeId).toBe("front");
            expect(h.host.querySelector("[data-canvas-connection-drafts]") === null).toBe(true);
        } finally {
            await h.dispose();
        }
    });
}

test("批量悬停模式中右键松在输入端不提交，主键仍能连接", async () => {
    const h = await mount();
    try {
        await act(async () => h.controller().beginBatchConnectionMode(["source"]));
        expect(h.controller().isConnectionGestureActive()).toBe(true);
        await h.drop("front", 2);
        expect(h.edges()).toHaveLength(0);
        expect(h.controller().batchConnectionPreview?.sourceNodeIds).toEqual(["source"]);
        await h.drop("front");
        expect(h.controller().isConnectionGestureActive()).toBe(false);
        expect(h.edges().map((edge) => edge.toNodeId)).toEqual(["front"]);
    } finally {
        await h.dispose();
    }
});

test("提示词参考架仍支持直接替换，松开清除悬停标记", async () => {
    const h = await mount();
    try {
        h.surface('[data-node-id="front"] .canvas-node-composer-references [data-reference-chip]');
        await h.start();
        await h.pointer("pointermove");
        expect(h.controller().connectionReplaceHover?.targetNodeId).toBe("front");
        await h.pointer("pointerup");
        expect(h.replacements).toEqual(["front/other/source"]);
        expect(h.edges()).toHaveLength(0);
        expect(h.controller().connectionReplaceHover).toBeNull();
        expect(h.host.querySelector("[data-connection-hover-replace]")).toBeNull();
    } finally {
        await h.dispose();
    }
});

test("端口接管释放事件时拖回自身清除草稿，下次仍可正常连线", async () => {
    const h = await mount();
    try {
        await h.start();
        await h.pointer("pointermove");
        expect(h.host.querySelector("[data-canvas-connection-drafts]")).not.toBeNull();
        await h.drop("source");
        expect(h.edges()).toHaveLength(0);
        expect(h.controller().connectingParams).toBeNull();
        expect(h.host.querySelector("[data-canvas-connection-drafts]")).toBeNull();
        await h.start();
        await h.drop("front");
        expect(h.edges().map((edge) => edge.toNodeId)).toEqual(["front"]);
        expect(h.controller().connectingParams).toBeNull();
    } finally {
        await h.dispose();
    }
});

test("无效可见主体不穿透也不打开新增菜单", async () => {
    const h = await mount();
    try {
        await h.start();
        h.hit("source");
        await h.pointer("pointermove");
        await h.pointer("pointerup");
        expect(h.edges()).toHaveLength(0);
        expect(h.controller().pendingConnectionCreate).toBeNull();
        expect(h.controller().connectingParams).toBeNull();
    } finally {
        await h.dispose();
    }
});

test("取消不提交连线，空白处释放仍可新增", async () => {
    const h = await mount();
    try {
        await h.start();
        h.hit("front");
        await h.pointer("pointermove");
        await h.pointer("pointercancel");
        expect(h.edges()).toHaveLength(0);
        expect(h.host.querySelector("[data-canvas-connection-drafts]") === null).toBe(true);
        await h.start();
        h.hit(null);
        await h.pointer("pointerup", 900, 900);
        expect(h.edges()).toHaveLength(0);
        expect(h.controller().pendingConnectionCreate).not.toBeNull();
    } finally {
        await h.dispose();
    }
});
