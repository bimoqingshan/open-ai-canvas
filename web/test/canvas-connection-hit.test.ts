import { expect, test } from "bun:test";
import { resolveCanvasConnectionTarget } from "../src/lib/canvas/canvas-connection-hit";
import { buildCanvasSpatialIndex, canvasNodeBounds } from "../src/lib/canvas/canvas-spatial-index";
import { CanvasNodeType, type CanvasNodeData } from "../src/types/canvas";

const front: CanvasNodeData = { id: "front", title: "前景", type: CanvasNodeType.Text, position: { x: 100, y: 200 }, width: 400, height: 300 };
const back = { ...front, id: "back" };
const options = { nodes: [front, back], current: { nodeId: "source", handleType: "source" as const }, point: { x: 300, y: 350 }, radius: 56, bodyNodeId: front.id, scriptScrollTopById: {}, canConnect: () => true };

test("visible node wins regardless of creation order and geometric overlap", () => {
    for (const nodes of [
        [front, back],
        [back, front],
    ]) {
        expect(resolveCanvasConnectionTarget({ ...options, nodes }).nodeId).toBe(front.id);
    }
});

test("an invalid visible body blocks the rear node and the create menu", () => {
    const result = resolveCanvasConnectionTarget({ ...options, canConnect: (node) => node.id !== front.id });
    expect(result.nodeId).toBeNull();
    expect(result.isNearNode).toBe(true);
});

test("port snapping keeps its screen-space radius and blank canvas opens creation", () => {
    for (const scale of [0.25, 1, 4]) {
        const radius = 56 / scale;
        const base = { ...options, nodes: [front], bodyNodeId: null, radius };
        expect(resolveCanvasConnectionTarget({ ...base, point: { x: 100 - radius, y: 350 } }).nodeId).toBe(front.id);
        expect(resolveCanvasConnectionTarget({ ...base, point: { x: 100 - radius - 1, y: 350 } })).toEqual({ nodeId: null, isNearNode: false });
    }
});

test("空间索引候选按端口距离吸附，跳过不兼容和隐藏项，同距保留绘制顺序", () => {
    const nodes = [front, { ...front, id: "far", position: { x: 125, y: 200 } }, { ...back, position: { x: 100, y: 200 } }, { ...front, id: "invalid", position: { x: 90, y: 200 } }, { ...front, id: "hidden", position: { x: 86, y: 200 } }];
    const spatialIndex = buildCanvasSpatialIndex(nodes.map((node) => ({ id: node.id, bounds: canvasNodeBounds(node), value: node.id })));
    const base = { ...options, nodes, spatialIndex, point: { x: 85, y: 350 }, bodyNodeId: null, hiddenNodeIds: new Set(["hidden"]), canConnect: (node: CanvasNodeData) => node.id !== "invalid" };
    expect(resolveCanvasConnectionTarget(base)).toMatchObject({ nodeId: "back", snappedPoint: { x: 100, y: 350 } });
    base.hiddenNodeIds.add("back");
    expect(resolveCanvasConnectionTarget(base)).toMatchObject({ nodeId: "front", snappedPoint: { x: 100, y: 350 } });
    expect(resolveCanvasConnectionTarget({ ...base, canConnect: () => false })).toMatchObject({ nodeId: null, isNearNode: true, rejectedNodeId: "invalid" });
});

test("从输入端反向拖出时线头吸附对方输出端，主体命中仍由指针指向", () => {
    const base = { ...options, current: { nodeId: "source", handleType: "target" as const }, point: { x: 515, y: 350 } };
    expect(resolveCanvasConnectionTarget({ ...base, bodyNodeId: null })).toMatchObject({ nodeId: "back", snappedPoint: { x: 500, y: 350 } });
    expect(resolveCanvasConnectionTarget(base)).not.toHaveProperty("snappedPoint");
});

test("密集端口先按距离筛选，只对找到可连接目标前的候选运行连接策略", () => {
    const nodes = Array.from({ length: 40 }, (_, i) => ({ ...front, id: String(i), position: { x: 100 + i, y: 200 } }));
    const checked: string[] = [];
    const target = resolveCanvasConnectionTarget({
        ...options,
        nodes,
        bodyNodeId: null,
        point: { x: 95, y: 350 },
        canConnect(node) {
            checked.push(node.id);
            return node.id !== "0";
        },
    });
    expect(target.nodeId).toBe("1");
    expect(checked).toEqual(["0", "1"]);
});

test("visible body wins over another node's nearby port in either direction", () => {
    const adjacent = { ...back, position: { x: 520, y: 200 } };
    for (const handleType of ["source", "target"] as const) {
        expect(resolveCanvasConnectionTarget({ ...options, nodes: [front, adjacent], current: { nodeId: "source", handleType }, point: { x: 490, y: 350 } }).nodeId).toBe(front.id);
    }
});

test("an obscured geometric body is not selected without a visible DOM hit", () => {
    expect(resolveCanvasConnectionTarget({ ...options, bodyNodeId: null })).toEqual({ nodeId: null, isNearNode: false });
});

test("script headers without row ports block fall-through to the node behind", () => {
    const result = resolveCanvasConnectionTarget({ ...options, nodes: [{ ...front, type: CanvasNodeType.Script }, back], point: { x: 300, y: 210 } });
    expect(result.nodeId).toBeNull();
    expect(result.isNearNode).toBe(true);
});
