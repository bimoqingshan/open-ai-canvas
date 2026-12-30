import type { BackendGenerationResult } from "@/services/api/generation-task";
import type { GenerationTaskOutput } from "@/services/api/task-center";

export type GeneratedMediaFile = {
    dataUrl: string;
    storageKey?: string;
    resourceId?: string;
    durationMs?: number;
    bytes?: number;
    mimeType?: string;
};

// 多结果列表已含首条，单数字段只让旧任务和只接收一项的调用方继续工作。
export function generationMediaList<T>(items: T[] | undefined, single: T | undefined): T[] {
    return Array.isArray(items) && items.length ? items : single ? [single] : [];
}

export function generationMediaGroups(result: BackendGenerationResult, taskType: string) {
    const groups: Array<{ kind: GenerationTaskOutput["mediaType"]; files: GeneratedMediaFile[] }> = [
        { kind: "image", files: result.images || [] },
        { kind: "video", files: generationMediaList(result.videos, result.video) },
        { kind: "audio", files: generationMediaList(result.audios, result.audio) },
    ];
    // 画布绑定第 0 项。混合输出时先放任务主类型，其余类型也按各自返回顺序归档。
    const primary = taskType.startsWith("video_") ? "video" : groups.find(({ kind }) => taskType === `canvas_${kind}`)?.kind || result.mode;
    return groups.filter(({ files }) => Array.isArray(files) && files.length).sort((left, right) => Number(right.kind === primary) - Number(left.kind === primary));
}
