import { describe, expect, test } from "bun:test";
import { buildNodeGenerationContext } from "@/components/canvas/canvas-node-generation";
import { buildVideoGenerationMetadata } from "@/lib/canvas/canvas-project-generation";
import { canvasVideoReferenceMode } from "@/lib/canvas/canvas-video-reference-mode";
import { prepareBackendGenerationTask } from "@/services/api/generation-task";
import { createModelChannel, defaultConfig, encodeChannelModel } from "@/stores/use-config-store";
import { CanvasNodeType, type CanvasNodeData, type CanvasNodeMetadata } from "@/types/canvas";

const channel = createModelChannel({ id: "canvas-video", name: "方舟", interfaceType: "volcengine-ark-video", models: ["seedance-2.0"] });
const model = encodeChannelModel(channel.id, "seedance-2.0");
const config = { ...defaultConfig, channels: [channel], model, videoModel: model, interfaceType: channel.interfaceType };

function videoNode(metadata: CanvasNodeMetadata = {}): CanvasNodeData {
    return { id: "shot", type: CanvasNodeType.Video, title: "场景", position: { x: 0, y: 0 }, width: 240, height: 135, metadata };
}

async function prepare(metadata: CanvasNodeMetadata, imageIds: string[], prompt = "镜头拉远") {
    const source = videoNode(metadata);
    const images = imageIds.map((id) => ({ ...source, id, type: CanvasNodeType.Image, metadata: { storageKey: `resource:${id}`, content: `https://media.example/${id}.png` } }));
    const connections = images.map(({ id }) => ({ id: `to-${id}`, fromNodeId: id, toNodeId: source.id }));
    const context = buildNodeGenerationContext(source.id, [...images, source], connections, prompt, [], true);
    const task = await prepareBackendGenerationTask({ mode: "video", config, prompt: context.prompt, referenceImages: context.referenceImages, metadata: buildVideoGenerationMetadata(source, context, config) });
    return { task, ids: context.referenceImages.map((image) => image.id) };
}

describe("画布视频提示词模式与实际任务", () => {
    test("无连线是文生视频；即使上次提交的是文生，连一张图片也使用全能参考", async () => {
        expect(canvasVideoReferenceMode(videoNode(), false)).toBe("text");
        expect((await prepare({}, [])).task).toMatchObject({ operation: "text_to_video", input: { referenceImages: [], metadata: { videoEditOperation: "text_to_video" } } });
        const previous = { videoEditOperation: "text_to_video" } as const;
        expect(canvasVideoReferenceMode(videoNode(previous), true)).toBe("all");
        expect((await prepare(previous, ["forest"])).task).toMatchObject({ operation: "reference_to_video", input: { referenceImages: [{ id: "forest" }], metadata: { videoEditOperation: "reference_to_video", videoStartFrameNodeId: undefined } } });
    });

    test("帧模式只发送指定的首尾帧；交换帧后，正文引用按真实图片顺序重编号", async () => {
        const { task, ids } = await prepare({ videoReferenceMode: "frames", videoStartFrameNodeId: "end", videoEndFrameNodeId: "start" }, ["start", "unused", "end"], "从 @图片3 转到 @图片1");
        expect(ids).toEqual(["end", "start"]);
        expect(task).toMatchObject({
            operation: "image_to_video",
            prompt: "从 @图片1 转到 @图片2",
            input: { referenceImages: [{ id: "end" }, { id: "start" }], metadata: { videoEditOperation: "image_to_video", videoStartFrameNodeId: "end", videoEndFrameNodeId: "start" } },
        });
    });

    test("兼容旧画布已保存的帧节点，且尾帧可留空", async () => {
        expect((await prepare({ videoStartFrameNodeId: "start" }, ["other", "start"])).ids).toEqual(["start"]);
        expect((await prepare({ videoEndFrameNodeId: "end" }, ["end"])).task).toMatchObject({ operation: "image_to_video", input: { metadata: { videoEndFrameNodeId: "end" } } });
    });

    test("手动选文生不拆连线、不夹带旧帧；全能参考也不提交旧帧角色", async () => {
        expect((await prepare({ videoReferenceMode: "text", videoStartFrameNodeId: "old" }, ["forest"])).task).toMatchObject({ operation: "text_to_video", input: { referenceImages: [], metadata: { videoStartFrameNodeId: undefined } } });
        expect((await prepare({ videoReferenceMode: "all", videoEndFrameNodeId: "old" }, ["forest"])).task).toMatchObject({ operation: "reference_to_video", input: { metadata: { videoEndFrameNodeId: undefined } } });
    });

    test("断线、同图双帧或提示词引用了不会发送的素材时，生成前给出原因", async () => {
        await expect(prepare({ videoReferenceMode: "frames", videoStartFrameNodeId: "missing" }, ["other"])).rejects.toThrow("首帧图片已断开");
        await expect(prepare({ videoReferenceMode: "frames", videoStartFrameNodeId: "same", videoEndFrameNodeId: "same" }, ["same"])).rejects.toThrow("同一张");
        await expect(prepare({ videoReferenceMode: "frames", videoStartFrameNodeId: "start" }, ["start", "other"], "参照 @图片2")).rejects.toThrow("首尾帧以外");
        await expect(prepare({ videoReferenceMode: "text" }, ["forest"], "参照 @图片1")).rejects.toThrow("文生视频不使用媒体引用");
    });

    test("工作流字段映射与专用的视频编辑操作不接入三段模式", () => {
        expect(canvasVideoReferenceMode(videoNode({ workflowProvider: "runninghub" }), true)).toBeUndefined();
        expect(canvasVideoReferenceMode(videoNode({ videoEditOperation: "inpaint" }), true)).toBeUndefined();
    });

    test("短剧投送的剧情段视频节点同样严格区分首尾帧与全能参考", async () => {
        const metadata: CanvasNodeMetadata = { videoStartFrameNodeId: "previous", videoEditOperation: "image_to_video", dramaRef: { kind: "segment", id: "segment", projectId: "drama" } };
        expect((await prepare(metadata, ["cast", "previous"])).ids).toEqual(["previous"]);
        await expect(prepare(metadata, ["cast", "previous"], "参考 @图片1")).rejects.toThrow("首尾帧以外");
        expect((await prepare({ ...metadata, videoEditOperation: "reference_to_video" }, ["cast", "previous"], "参考 @图片1")).task).toMatchObject({
            operation: "reference_to_video",
            input: { referenceImages: [{ id: "cast" }, { id: "previous" }], metadata: { videoStartFrameNodeId: undefined } },
        });
        expect((await prepare({ ...metadata, videoReferenceMode: "all" }, ["cast", "previous"], "参考 @图片1")).task).toMatchObject({
            operation: "reference_to_video",
            input: { referenceImages: [{ id: "cast" }, { id: "previous" }], metadata: { videoStartFrameNodeId: undefined } },
        });
    });

    test("视频 Config 节点同样收紧为只发送首尾帧图片", async () => {
        const source: CanvasNodeData = {
            id: "cfg-video",
            type: CanvasNodeType.Config,
            title: "视频配置",
            position: { x: 0, y: 0 },
            width: 240,
            height: 135,
            metadata: { generationMode: "video", videoStartFrameNodeId: "start", videoEndFrameNodeId: "end" },
        };
        const img = (id: string): CanvasNodeData => ({ ...source, id, type: CanvasNodeType.Image, metadata: { storageKey: `resource:${id}`, content: `https://media.example/${id}.png` } });
        const clip: CanvasNodeData = { ...source, id: "clip", type: CanvasNodeType.Video, metadata: { storageKey: "resource:clip", content: "https://media.example/clip.mp4" } };
        const audio: CanvasNodeData = { ...source, id: "voice", type: CanvasNodeType.Audio, metadata: { storageKey: "resource:voice", content: "https://media.example/voice.mp3" } };
        const nodes = [img("extra"), img("start"), img("end"), clip, audio, source];
        const connections = ["extra", "start", "end", "clip", "voice"].map((id) => ({ id: `to-${id}`, fromNodeId: id, toNodeId: source.id }));
        const context = buildNodeGenerationContext(source.id, nodes, connections, "过渡镜头", [], true);
        expect(context.referenceImages.map((image) => image.id)).toEqual(["start", "end"]);
        expect(context.referenceVideos).toEqual([]);
        expect(context.referenceAudios).toEqual([]);
        expect(() => buildNodeGenerationContext(source.id, nodes, connections, "参考 @图片1", [], true)).toThrow("首尾帧以外");
        const task = await prepareBackendGenerationTask({ mode: "video", config, prompt: context.prompt, referenceImages: context.referenceImages, metadata: buildVideoGenerationMetadata(source, context, config) });
        expect(task).toMatchObject({ operation: "image_to_video", input: { referenceImages: [{ id: "start" }, { id: "end" }], metadata: { videoStartFrameNodeId: "start", videoEndFrameNodeId: "end" } } });

        const allSource: CanvasNodeData = { ...source, metadata: { generationMode: "video" } };
        const allContext = buildNodeGenerationContext(allSource.id, [...nodes.slice(0, -1), allSource], connections, "全能参考", [], true);
        expect(allContext.referenceImages.map((image) => image.id)).toEqual(["extra", "start", "end"]);
        expect(allContext.referenceVideos.map((video) => video.id)).toEqual(["clip"]);
        expect(allContext.referenceAudios.map((item) => item.id)).toEqual(["voice"]);
        const allTask = await prepareBackendGenerationTask({
            mode: "video",
            config,
            prompt: allContext.prompt,
            referenceImages: allContext.referenceImages,
            referenceVideos: allContext.referenceVideos,
            referenceAudios: allContext.referenceAudios,
            metadata: buildVideoGenerationMetadata(allSource, allContext, config),
        });
        expect(allTask).toMatchObject({ operation: "reference_to_video", input: { metadata: { videoStartFrameNodeId: undefined, videoEndFrameNodeId: undefined } } });
    });

    test("buildVideoGenerationMetadata 拒绝首尾帧混入多余图片、视频或音频", () => {
        const source = videoNode({ videoReferenceMode: "frames", videoStartFrameNodeId: "start" });
        const image = (id: string) => ({ id, name: `${id}.png`, type: "image/png", dataUrl: "", storageKey: `resource:${id}` });
        const video = { id: "clip", name: "clip.mp4", type: "video/mp4", url: "", storageKey: "resource:clip" };
        const audio = { id: "voice", name: "voice.mp3", type: "audio/mpeg", url: "", storageKey: "resource:voice" };
        expect(() => buildVideoGenerationMetadata(source, { referenceImages: [image("start"), image("extra")], referenceVideos: [], referenceAudios: [] }, config)).toThrow("仅允许提交首尾帧图片");
        expect(() => buildVideoGenerationMetadata(source, { referenceImages: [image("start")], referenceVideos: [video], referenceAudios: [] }, config)).toThrow("仅允许提交首尾帧图片");
        expect(() => buildVideoGenerationMetadata(source, { referenceImages: [image("start")], referenceVideos: [], referenceAudios: [audio] }, config)).toThrow("仅允许提交首尾帧图片");
        expect(() => buildVideoGenerationMetadata(videoNode({ videoReferenceMode: "frames", videoStartFrameNodeId: "same", videoEndFrameNodeId: "same" }), { referenceImages: [image("same")], referenceVideos: [], referenceAudios: [] }, config)).toThrow(
            "同一张",
        );
    });
});
