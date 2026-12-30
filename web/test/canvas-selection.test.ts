import { describe, expect, test } from "bun:test";

import {
    applyCanvasSelectionStrategy,
    createCanvasSelectionBounds,
    createCanvasSelectionSpatialIndexCache,
    offsetSelectedNodeBounds,
    resolveCanvasPointerIntent,
    resolveCanvasSelectionPreviewDelta,
    resolveCanvasSelectionStrategy,
    selectedNodesWorldBounds,
} from "@/lib/canvas/canvas-selection";
import { CanvasNodeType, type CanvasNodeData } from "@/types/canvas";
import { moduleGroupSource } from "./helpers/module-group-source";

describe("canvas selection semantics", () => {
    test("maps modifiers to replace, add, toggle, and subtract strategies", () => {
        expect(resolveCanvasSelectionStrategy({ altKey: false, ctrlKey: false, metaKey: false, shiftKey: false })).toBe("replace");
        expect(resolveCanvasSelectionStrategy({ altKey: false, ctrlKey: false, metaKey: false, shiftKey: true })).toBe("add");
        expect(resolveCanvasSelectionStrategy({ altKey: false, ctrlKey: true, metaKey: false, shiftKey: false })).toBe("toggle");
        expect(resolveCanvasSelectionStrategy({ altKey: false, ctrlKey: false, metaKey: true, shiftKey: false })).toBe("toggle");
        expect(resolveCanvasSelectionStrategy({ altKey: true, ctrlKey: true, metaKey: true, shiftKey: true })).toBe("subtract");
    });

    test("双向框选都命中局部重叠的节点，仅贴边或没有面积时不选中", () => {
        const partial = node("partial", 99, 79);
        const index = createCanvasSelectionSpatialIndexCache().get([partial, node("right", 100, 20), node("below", 0, 80)]);
        expect(index.query(createCanvasSelectionBounds(0, 20, 100, 80))).toEqual([partial]);
        expect(index.query(createCanvasSelectionBounds(100, 80, 0, 20))).toEqual([partial]);
        expect(index.query(createCanvasSelectionBounds(0, 90, 120, 90))).toEqual([]);
    });

    test("展开分组按包含可见子项的外框命中，只返回最外层分组", () => {
        const frame = { ...node("group", 0, 0), type: CanvasNodeType.Frame };
        const nested = { ...frame, id: "nested", parentId: frame.id };
        const child = { ...node("child", 150, 70), parentId: nested.id };
        const index = createCanvasSelectionSpatialIndexCache().get([child, nested, frame]);
        expect(index.query(createCanvasSelectionBounds(300, 150, 330, 180))).toEqual([frame]);
        expect(index.query(createCanvasSelectionBounds(-10, -10, 350, 250))).toEqual([frame]);
        expect(index.query(createCanvasSelectionBounds(310, 150, 330, 180))).toEqual([]);
        expect(frame.width).toBe(160);
    });

    test("隐藏的子项不扩展命中范围，展开或解除分组后重建索引", () => {
        const frame = { ...node("group", 0, 0), type: CanvasNodeType.Frame };
        const batch = { ...node("batch", 0, 0, { isBatchRoot: true, imageBatchExpanded: false }), parentId: frame.id };
        const child = { ...node("child", 150, 70, { batchRootId: batch.id }), parentId: frame.id };
        const expanded = { ...batch, metadata: { ...batch.metadata, imageBatchExpanded: true } };
        const collapsed = { ...frame, metadata: { frame: { collapsed: true, expandedWidth: 160, expandedHeight: 90 } } };
        const cache = createCanvasSelectionSpatialIndexCache();
        const outside = createCanvasSelectionBounds(180, 100, 200, 120);
        expect(cache.get([frame, batch, child]).query(outside)).toEqual([]);
        expect(cache.get([collapsed, expanded, child]).query(outside)).toEqual([]);
        expect(cache.get([frame, expanded, child]).query(outside)).toEqual([frame]);
        expect(cache.get([expanded, child]).query(outside)).toEqual([child]);
    });

    test("applies all four selection strategies against the gesture-start snapshot", () => {
        const initial = ["a", "b"];
        const hits = ["b", "c"];

        expect([...applyCanvasSelectionStrategy(initial, hits, "replace")]).toEqual(["b", "c"]);
        expect([...applyCanvasSelectionStrategy(initial, hits, "add")]).toEqual(["a", "b", "c"]);
        expect([...applyCanvasSelectionStrategy(initial, hits, "toggle")]).toEqual(["a", "c"]);
        expect([...applyCanvasSelectionStrategy(initial, hits, "subtract")]).toEqual(["a"]);
    });

    test("derives transient include/remove markers without cloning the full selection", () => {
        const initial = new Set(["a", "b"]);
        const hits = new Set(["b", "c"]);

        expect(resolveCanvasSelectionPreviewDelta(initial, hits, "replace")).toEqual({ includeNodeIds: new Set(["c"]), removeNodeIds: new Set(["a"]) });
        expect(resolveCanvasSelectionPreviewDelta(initial, hits, "add")).toEqual({ includeNodeIds: new Set(["c"]), removeNodeIds: new Set() });
        expect(resolveCanvasSelectionPreviewDelta(initial, hits, "toggle")).toEqual({ includeNodeIds: new Set(["c"]), removeNodeIds: new Set(["b"]) });
        expect(resolveCanvasSelectionPreviewDelta(initial, hits, "subtract")).toEqual({ includeNodeIds: new Set(), removeNodeIds: new Set(["b"]) });
    });

    test("routes default mouse selection without stealing trackpad or temporary hand gestures", () => {
        const pointer = { altKey: false, background: true, boxSelectEnabled: true, button: 0, ctrlKey: false, metaKey: false, pointerType: "mouse", shiftKey: false, spacePressed: false };
        expect(resolveCanvasPointerIntent(pointer)).toBe("select");
        expect(resolveCanvasPointerIntent({ ...pointer, spacePressed: true })).toBe("pan");
        expect(resolveCanvasPointerIntent({ ...pointer, button: 1 })).toBe("pan");
        expect(resolveCanvasPointerIntent({ ...pointer, button: 2 })).toBe("pan");
        expect(resolveCanvasPointerIntent({ ...pointer, pointerType: "touch" })).toBe("pan");
        expect(resolveCanvasPointerIntent({ ...pointer, background: false })).toBe("ignore");
        expect(resolveCanvasPointerIntent({ ...pointer, background: false, button: 2 })).toBe("ignore");
        expect(resolveCanvasPointerIntent({ ...pointer, background: false, spacePressed: true })).toBe("pan");
        expect(resolveCanvasPointerIntent({ ...pointer, background: false, button: 1 })).toBe("pan");
        expect(resolveCanvasPointerIntent({ ...pointer, boxSelectEnabled: false })).toBe("pan");
        expect(resolveCanvasPointerIntent({ ...pointer, boxSelectEnabled: false, shiftKey: true })).toBe("select");
    });

    test("reuses the selectable-node spatial index until the node array changes", () => {
        const nodes: CanvasNodeData[] = [
            node("batch-root", 0, 0, { isBatchRoot: true, imageBatchExpanded: false }),
            node("batch-child", 20, 20, { batchRootId: "batch-root" }),
            { ...node("frame", 300, 0), type: CanvasNodeType.Frame, metadata: { frame: { collapsed: true, expandedWidth: 160, expandedHeight: 90 } } },
            { ...node("frame-child", 320, 20), parentId: "frame" },
            node("visible", 600, 0),
        ];
        const cache = createCanvasSelectionSpatialIndexCache();
        const first = cache.get(nodes);

        expect(cache.get(nodes)).toBe(first);
        expect(first.query({ left: -10, top: -10, right: 1000, bottom: 300 }).map((item) => item.id)).toEqual(["batch-root", "frame", "visible"]);
        expect(cache.get([...nodes])).not.toBe(first);
    });

    test("uses region selection as the page default and commits selection outside pointer-move", async () => {
        const projectSource = await Promise.resolve(moduleGroupSource("pages/canvas/project.tsx"));
        const controllerSource = await Bun.file(new URL("../src/pages/canvas/use-canvas-selection-controller.ts", import.meta.url)).text();
        const canvasSource = await Bun.file(new URL("../src/components/canvas/canvas-viewport.tsx", import.meta.url)).text();
        const graphicsSource = await Bun.file(new URL("../src/components/canvas/canvas-leafer-graphics-layer.tsx", import.meta.url)).text();
        const globalStyles = await Bun.file(new URL("../src/styles/features/canvas-editor.css", import.meta.url)).text();

        expect(projectSource).toContain('useState<CanvasToolMode>("box-select")');
        const pointerMoveBody = controllerSource.slice(controllerSource.indexOf("const handlePointerMove"), controllerSource.indexOf("const finishSelection"));
        expect(pointerMoveBody).not.toContain("setSelectedNodeIds(");
        expect(controllerSource).toContain("updateSelectionPreview(screenToCanvas(clientX, clientY), true)");
        expect(canvasSource).toContain('"canvas-cursor-select"');
        expect(canvasSource).not.toContain('"cursor-crosshair"');
        expect(graphicsSource).toContain('fill: "transparent"');
        expect(graphicsSource).toContain("dashPattern: [4 / scale, 4 / scale]");
        expect(globalStyles).toContain(".canvas-cursor-select");
        expect(globalStyles).not.toContain("filter='drop-shadow");
    });

    test("offsets multi-select bounds with the live drag preview", () => {
        const bounds = selectedNodesWorldBounds([node("a", 100, 40), node("b", 300, 80)]);
        expect(bounds).toEqual({ left: 100, top: 40, width: 360, height: 130, count: 2 });
        expect(offsetSelectedNodeBounds(bounds!, { x: 40, y: -20 })).toEqual({ left: 140, top: 20, width: 360, height: 130, count: 2 });
        expect(selectedNodesWorldBounds([node("a", 100, 40), node("b", 300, 80)], { x: 40, y: -20, nodeIds: new Set(["a", "b"]) })).toEqual({ left: 140, top: 20, width: 360, height: 130, count: 2 });
    });
});

function node(id: string, x: number, y: number, metadata: CanvasNodeData["metadata"] = {}): CanvasNodeData {
    return {
        id,
        type: CanvasNodeType.Image,
        title: id,
        position: { x, y },
        width: 160,
        height: 90,
        metadata,
    };
}
