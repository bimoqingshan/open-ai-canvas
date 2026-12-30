import { expect, test } from "bun:test";
import { calculateNodeAlignment, createNodeAlignmentContext } from "../src/lib/canvas/canvas-project-domain";
import { CanvasNodeType, type CanvasNodeData } from "../src/types/canvas";

const moving: CanvasNodeData = { id: "moving", title: "移动", type: CanvasNodeType.Text, position: { x: 0, y: 0 }, width: 80, height: 40 };
const target = { ...moving, id: "target", position: { x: 200, y: 300 }, width: 300, height: 180 };
const origin = { id: moving.id, ...moving.position };

test("不同尺寸的节点可右对左、下对上反向拼接，保持原有缩放阈值", () => {
    const context = createNodeAlignmentContext([moving, target], [origin]);
    expect(calculateNodeAlignment(context, { x: 115, y: 264 }, 7)).toEqual({ offset: { x: 120, y: 260 }, guides: { vertical: 200, horizontal: 300 } });
    expect(calculateNodeAlignment(context, { x: 505, y: 477 }, 7)).toEqual({ offset: { x: 500, y: 480 }, guides: { vertical: 500, horizontal: 480 } });
    expect(calculateNodeAlignment(context, { x: 115, y: 264 }, 7 / 2).offset).toEqual({ x: 115, y: 264 });
    expect(calculateNodeAlignment(context, { x: 309, y: 368 }, 7)).toEqual({ offset: { x: 310, y: 370 }, guides: { vertical: 350, horizontal: 390 } });
    expect(calculateNodeAlignment(context, { x: 352, y: 391 }, 7).offset).toEqual({ x: 352, y: 391 });
});

test("多选以整体边界贴齐，不吸附折叠批图内的隐藏节点", () => {
    const second = { ...moving, id: "second", position: { x: 50, y: 20 } };
    const hidden = { ...moving, id: "hidden", position: { x: 199, y: 301 }, metadata: { batchRootId: target.id } };
    const context = createNodeAlignmentContext([moving, second, target, hidden], [origin, { id: second.id, ...second.position }]);
    expect(calculateNodeAlignment(context, { x: 69, y: 241 }, 7)).toEqual({ offset: { x: 70, y: 240 }, guides: { vertical: 200, horizontal: 300 } });
});
