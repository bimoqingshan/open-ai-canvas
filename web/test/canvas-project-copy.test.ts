import { expect, test } from "bun:test";
import { copyCanvasContent } from "@/lib/canvas/canvas-project-copy";
import { recordCommittedMediaVersion } from "@/lib/canvas/canvas-media-versions";
import type { CanvasProject } from "@/stores/canvas/use-canvas-store";
import { CanvasNodeType } from "@/types/canvas";

test("复制画布保留素材和编辑记录，任务、样片、助手会话与同步版本独立", () => {
    const video = recordCommittedMediaVersion({
        id: "clip",
        type: CanvasNodeType.Video,
        title: "样片",
        position: { x: 0, y: 0 },
        width: 320,
        height: 180,
        metadata: { status: "success", storageKey: "resource:sample", taskId: "sample", videoDraftStage: "draft_ready", videoDraftSourceTaskId: "sample", producedModel: "relay::draft" },
    });
    const source: CanvasProject = {
        id: "original",
        title: "原画布",
        revision: 15,
        createdAt: "2026-01-01",
        updatedAt: "2026-01-01",
        nodes: [video],
        connections: [],
        chatSessions: [],
        activeChatId: null,
        backgroundMode: "dots",
        showImageInfo: false,
        viewport: { x: 0, y: 0, scale: 1 },
        previsScenes: [],
    };
    const copy = copyCanvasContent(source);
    expect(copy).not.toHaveProperty("revision");
    expect(copy).not.toHaveProperty("chatSessions");
    const metadata = copy.nodes[0].metadata!;
    expect(metadata.storageKey).toBe("resource:sample");
    expect(metadata.status).toBe("success");
    expect(metadata.taskId).toBeUndefined();
    expect(metadata.videoDraftSourceTaskId).toBeUndefined();
    const version = metadata.mediaVersions![0];
    expect(version.media.storageKey).toBe("resource:sample");
    expect(version.generation?.videoDraft).toBeUndefined();
    expect(version.generation?.taskId).toBeUndefined();
    expect(video.metadata!.mediaVersions![0].generation?.videoDraft?.stage).toBe("draft_ready");
    copy.nodes[0].position.x = 84;
    expect(video.position.x).toBe(0);
});
