import { describe, expect, test } from "bun:test";
import { canvasContentFit, canvasNavigableNodes } from "@/lib/canvas/canvas-content-fit";
import { isCanvasViewportEmpty } from "@/lib/canvas/canvas-empty-viewport";
import { getCanvasNodesBounds, viewportForBounds } from "@/lib/canvas/canvas-viewport";
import { CanvasNodeType, type CanvasNodeData } from "@/types/canvas";

const size = { width: 1200, height: 800 };
const image = (x: number, y: number): CanvasNodeData => ({ type: CanvasNodeType.Image, title: "图", id: `${x},${y}`, position: { x, y }, width: 360, height: 240 });
const main = [image(0, 0), image(420, 0), image(0, 320), image(420, 320)];

describe("画布适屏", () => {
    for (const [x, y] of [
        [30_000, 0],
        [-30_000, 0],
        [0, 30_000],
        [0, -30_000],
    ]) {
        test(`主体与位于 ${x},${y} 的离群图可以分别访问`, () => {
            const far = image(x, y);
            const nodes = [...main, far];
            const fit = canvasContentFit(nodes, size, false)!;
            expect(fit.regions[0].viewport.k).toBe(0.05);
            expect(isCanvasViewportEmpty(nodes, fit.regions[0].viewport, size)).toBe(true);
            const active = fit.regions[fit.active];
            expect(active.label).toBe("主体");
            expect(nodes.filter((node) => !isCanvasViewportEmpty([node], active.viewport, size))).toEqual(main);
            expect(isCanvasViewportEmpty([far], fit.regions.find((r) => r.label === "远处")!.viewport, size)).toBe(false);
        });
    }
    test("均衡双组不自动跳到其中一侧", () => {
        const nodes = [...main, ...main.map((node) => image(30000 + node.position.x, node.position.y))];
        const fit = canvasContentFit(nodes, size, false)!;
        expect(fit.active).toBe(0);
        expect(fit.regions.map((r) => [r.label, r.count])).toEqual([
            ["全部", 8],
            ["左侧", 4],
            ["右侧", 4],
        ]);
    });
    test("有选中时保留完整边界", () => {
        const nodes = [...main, image(30000, 0)];
        expect(canvasContentFit(nodes, size, true)?.regions).toEqual([{ count: 5, label: "全部", viewport: viewportForBounds(getCanvasNodesBounds(nodes)!, size, { padding: 88 }) }]);
    });
    test("中心已有节点，无需推荐远处", () => {
        expect(canvasContentFit([...main, image(30000, 0), image(15000, 0)], size, false)?.regions.length).toBe(1);
    });
    test("空白、单卡和未布局的容器", () => {
        expect(canvasContentFit([], size, false)).toBeNull();
        expect(canvasContentFit(main, { ...size, width: 0 }, false)).toBeNull();
        expect(canvasContentFit([main[0]], size, false)?.regions[0].viewport).toEqual({ k: 1, x: 420, y: 280 });
    });
    test("忽略隐藏于分组和批次内的项，放过已失去父项的普通卡", () => {
        const frame = { ...image(0, 0), type: CanvasNodeType.Frame, metadata: { frame: { collapsed: true } } } as CanvasNodeData;
        const nodes = [frame, { ...image(400, 0), parentId: frame.id }, { ...image(800, 0), metadata: { batchRootId: frame.id } }, { ...image(1200, 0), parentId: "missing" }];
        expect(canvasNavigableNodes(nodes)).toEqual([frame, nodes[3]]);
    });
});
