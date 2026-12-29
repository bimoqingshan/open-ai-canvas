import assert from "node:assert/strict";
import { test } from "bun:test";
import { canvasEdgePanVelocity } from "../src/lib/canvas/canvas-edge-pan";

const rect = { left: 0, top: 0, width: 1000, height: 800 };

test("指针在画布中间不平移", () => {
    assert.deepEqual(canvasEdgePanVelocity({ x: 500, y: 400 }, rect), { x: 0, y: 0 });
});

test("连线拖到右边缘朝右平移，越靠边越快", () => {
    const near = canvasEdgePanVelocity({ x: 976, y: 400 }, rect);
    const edge = canvasEdgePanVelocity({ x: 1000, y: 400 }, rect);
    assert.ok(near.x < 0);
    assert.ok(edge.x < near.x);
    assert.equal(edge.y, 0);
});

test("左上边缘朝左上平移，超出容器继续加速但有上限", () => {
    assert.deepEqual(canvasEdgePanVelocity({ x: -100, y: -100 }, rect), { x: 720, y: 720 });
});

test("小容器守卫：轴向不超过两倍边缘区不平移", () => {
    assert.deepEqual(canvasEdgePanVelocity({ x: 0, y: 0 }, { left: 0, top: 0, width: 96, height: 96 }), { x: 0, y: 0 });
    assert.equal(canvasEdgePanVelocity({ x: 0, y: 400 }, { left: 0, top: 0, width: 96, height: 800 }).x, 0);
});
