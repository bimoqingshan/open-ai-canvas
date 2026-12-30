import { expect, test } from "bun:test";

import { referenceReorderPreviewIds, referenceReorderScrollSpeed, referenceReorderShift, referenceReorderTargetIndex } from "../src/lib/canvas/canvas-reference-reorder";

test("参考排序跨过半格左右对称换位，落点限制在两端", () => {
    expect(referenceReorderTargetIndex(1, 35, 72, 4)).toBe(1);
    expect(referenceReorderTargetIndex(1, 36, 72, 4)).toBe(2);
    expect(referenceReorderTargetIndex(1, -36, 72, 4)).toBe(0);
    expect(referenceReorderTargetIndex(0, 500, 72, 4)).toBe(3);
    expect(referenceReorderTargetIndex(3, -500, 72, 4)).toBe(0);
});

test("参考排序预览与让位方向一致，不改写原顺序", () => {
    const ids = ["a", "b", "c", "d"];
    expect(referenceReorderPreviewIds(ids, 0, 2)).toEqual(["b", "c", "a", "d"]);
    expect(referenceReorderPreviewIds(ids, 3, 1)).toEqual(["a", "d", "b", "c"]);
    expect(ids.map((_, index) => referenceReorderShift(index, 0, 2))).toEqual([0, -1, -1, 0]);
    expect(ids.map((_, index) => referenceReorderShift(index, 3, 1))).toEqual([0, 1, 1, 0]);
    expect(ids).toEqual(["a", "b", "c", "d"]);
});

test("参考架只在指针接近边缘时滚动，移出轨道后速度有上限", () => {
    expect(referenceReorderScrollSpeed(200, 100, 300)).toBe(0);
    expect(referenceReorderScrollSpeed(115, 100, 300)).toBeLessThan(0);
    expect(referenceReorderScrollSpeed(285, 100, 300)).toBeGreaterThan(0);
    expect(referenceReorderScrollSpeed(700, 100, 300)).toBe(12);
    expect(referenceReorderScrollSpeed(120, 100, 140)).toBe(0);
});
