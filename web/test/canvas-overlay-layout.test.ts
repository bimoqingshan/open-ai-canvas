import { describe, expect, test } from "bun:test";
import { avoidCanvasNodePanels, canvasNodePanelBounds, canvasNodeToolbarAnchor, canvasOverlayBounds, canvasToolbarLayoutLevel, subscribeCanvasNodePanelBounds, updateCanvasNodePanelBounds } from "@/lib/canvas/canvas-overlay-layout";
import { getNodePanelPosition } from "@/components/canvas/canvas-workspace-overlays";
import { CanvasNodeType, type CanvasNodeData } from "@/types/canvas";

const image: CanvasNodeData = { id: "image", title: "Image", type: CanvasNodeType.Image, position: { x: 20, y: 500 }, width: 180, height: 160 };

describe("canvas floating overlay layout", () => {
    test("late composer layout moves the toolbar above its measured 1366px viewport bounds", () => {
        const bounds = canvasOverlayBounds({ width: 1366, height: 768 }, { left: 76, top: 64, bottom: 704 });
        const panel = { left: 247.514, top: 349.538, right: 927.514, bottom: 587.538 };
        const position = avoidCanvasNodePanels({ left: 587.514, top: 567.538 }, { width: 918, height: 44 }, bounds, [panel]);
        expect(position.top).toBeCloseTo(341.538);
        expect(position.top).toBeLessThan(panel.top);
        expect(position.top - 44).toBeGreaterThanOrEqual(bounds.top);
    });

    test("panel resize and removal notify subscribers without repeated identical layouts", () => {
        const container = new EventTarget() as HTMLElement;
        const panel = {} as HTMLElement;
        const anchor = { left: 587.514, top: 567.538 };
        const safeArea = canvasOverlayBounds({ width: 1366, height: 768 }, { left: 76, top: 64, bottom: 704 });
        let calls = 0;
        let toolbar = anchor;
        const unsubscribe = subscribeCanvasNodePanelBounds(container, () => {
            calls++;
            toolbar = avoidCanvasNodePanels(anchor, { width: 918, height: 44 }, safeArea, canvasNodePanelBounds(container));
        });
        const first = { left: 247.514, top: 397.538, right: 927.514, bottom: 587.538 };
        updateCanvasNodePanelBounds(container, panel, first);
        updateCanvasNodePanelBounds(container, panel, { ...first });
        expect(calls).toBe(1);
        expect(toolbar.top).toBeCloseTo(389.538);
        updateCanvasNodePanelBounds(container, panel, { ...first, top: 349.538 });
        expect(calls).toBe(2);
        expect(toolbar.top).toBeCloseTo(341.538);
        updateCanvasNodePanelBounds(container, panel, null);
        expect(calls).toBe(3);
        expect(toolbar).toEqual(anchor);
        expect(canvasNodePanelBounds(container)).toEqual([]);
        unsubscribe();
        updateCanvasNodePanelBounds(container, panel, first);
        expect(calls).toBe(3);
        updateCanvasNodePanelBounds(container, panel, null);
    });

    test("node panels stay below every node even when the canvas bottom is crowded", () => {
        const position = getNodePanelPosition(image, { x: 0, y: 0, k: 1 }, { width: 1024, height: 720 }, 680);
        expect(position).toEqual({ left: 12, top: 670, placement: "below" });
    });

    test("node panel keeps its below-node anchor while the node moves and the canvas zooms", () => {
        const source = { ...image, position: { x: 400, y: 100 } };
        const position = getNodePanelPosition(source, { x: 40, y: 20, k: 1.5 }, { width: 1920, height: 1080 }, 680, { x: 20, y: 10 });
        expect(position).toEqual({ left: 465, top: 435, placement: "below" });
    });

    test("正常位置保留节点上方 30px 的锚点，只有工具条上缘越界才翻转", () => {
        const bounds = canvasOverlayBounds({ width: 1024, height: 720 }, { left: 76, top: 64, bottom: 626 });
        const size = { width: 300, height: 44 };
        const anchor = (y: number) => canvasNodeToolbarAnchor(image, { x: 0, y, k: 1 }, bounds, size, []);
        expect(anchor(0)).toEqual({ left: 226, top: 470 });
        expect(anchor(-362)).toEqual({ left: 226, top: 108 });
        expect(anchor(-363)).toEqual({ left: 226, top: 351 });
    });

    test("翻转后按缩放和拖动位置避开提示词面板，空间不足时仍在安全区内", () => {
        const bounds = canvasOverlayBounds({ width: 1024, height: 720 }, { left: 76, top: 64, bottom: 626 });
        const size = { width: 300, height: 44 };
        const viewport = { x: 0, y: -300, k: 0.75 };
        const offset = { x: 120, y: 20 };
        const panel = { left: 76, top: 220, right: 420, bottom: 490 };
        const anchor = (right: number, bottom: number) => canvasNodeToolbarAnchor(image, viewport, bounds, size, [{ ...panel, right, bottom }], offset);
        expect(anchor(420, 490)).toEqual({ left: 578, top: 264 });
        expect(anchor(900, 490)).toEqual({ left: 226, top: 542 });
        expect(anchor(900, 620)).toEqual({ left: 226, top: 212 });
        expect(canvasNodeToolbarAnchor({ ...image, height: 1000 }, viewport, bounds, size, [], offset).top).toBe(bounds.bottom);
    });

    test("toolbar folds against actual available width and unfolds only when measured content fits", () => {
        expect(canvasToolbarLayoutLevel(936, [918, 0, 0], 0)).toBe(0);
        expect(canvasToolbarLayoutLevel(840, [918, 0, 0], 0)).toBe(1);
        expect(canvasToolbarLayoutLevel(450, [918, 520, 0], 1)).toBe(2);
        expect(canvasToolbarLayoutLevel(232, [918, 520, 180], 2)).toBe(2);
        expect(canvasToolbarLayoutLevel(600, [918, 520, 180], 2)).toBe(1);
        expect(canvasToolbarLayoutLevel(936, [918, 520, 180], 1)).toBe(0);
    });
});
