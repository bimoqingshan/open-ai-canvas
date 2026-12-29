import { describe, expect, test } from "bun:test";

import { canvasBillingInfo, canvasLogRows, canvasTaskTiming, supportLogText } from "@/lib/canvas/canvas-task-details";
import { projectBackendSafeTaskLog, type GenerationTask } from "@/services/api/task-center";

const task: GenerationTask = {
    id: "video-test",
    type: "canvas_video",
    status: "failed",
    prompt: "private prompt",
    inputJson: JSON.stringify({ config: { model: "internal channel" } }),
    attempts: 1,
    createdAt: "2026-12-29T10:00:00Z",
    startedAt: "2026-12-29T10:00:05Z",
    completedAt: "2026-12-29T10:01:00Z",
    updatedAt: "2026-12-29T10:01:00Z",
};
const hold = { amountMicrocredits: 2_000_000, reservedMicrocredits: 2_000_000, refundedMicrocredits: 0 };

describe("canvas task details", () => {
    test("separates missing, reserved and charged amounts", () => {
        expect(canvasBillingInfo(undefined, false, true).amount).toBe("—");
        expect(canvasBillingInfo({ ...hold, status: "reserved" })).toEqual({ amount: "待结算", note: "已冻结 2 积分" });
        expect(canvasBillingInfo({ ...hold, status: "settled" }).amount).toBe("—");
        expect(canvasBillingInfo({ ...hold, status: "settled", chargedMicrocredits: 500_000, refundedMicrocredits: 1_500_000 })).toEqual({ amount: "0.5 积分", note: "已结算 · 退回 1.5 积分" });
    });

    test("uses execution time and refuses negative terminal durations", () => {
        expect(canvasTaskTiming(task)).toMatchObject({ from: task.startedAt, until: task.completedAt });
        expect(canvasTaskTiming({ ...task, completedAt: task.createdAt }).from).toBeUndefined();
    });

    test("collapses duplicate messages in the view and copies both projected logs without the raw task or payload", () => {
        const logs = ["任务结果保存失败", "后台任务处理失败"].map((message, index) => projectBackendSafeTaskLog(task.id, { message, level: "error", payload: "stage=failed private-payload", createdAt: task.completedAt }, index));
        expect(canvasLogRows(logs, task.createdAt)).toHaveLength(1);
        const copy = supportLogText(task, "保存失败", undefined, logs);
        expect(copy).toContain(task.id);
        expect(copy).toContain("任务结果保存失败");
        expect(copy).toContain("后台任务处理失败");
        for (const value of [task.prompt, "internal channel", "private-payload"]) expect(copy).not.toContain(value);
    });
});
