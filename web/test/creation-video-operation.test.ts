import { describe, expect, test } from "bun:test";
import { assignVideoFrames, creationVideoMetadata, creationVideoRequirements } from "@/pages/create/creation-video-frames";
import { modelQuoteRequest } from "@/lib/model-pricing";
import { modelCompatibilityError, resolveVideoOperationForModel, type ModelRequirements } from "@/lib/model-selection";
import { createModelChannel, defaultConfig, encodeChannelModel, type AiConfig } from "@/stores/use-config-store";

function configWithChannel(channel: ReturnType<typeof createModelChannel>, modelKey: string): AiConfig {
    const model = encodeChannelModel(channel.id, modelKey);
    return {
        ...defaultConfig,
        channels: [channel],
        model,
        videoModel: model,
        interfaceType: channel.interfaceType,
    };
}

function videoRequirements(input: Partial<NonNullable<ModelRequirements["input"]>> & { imageCount: number }, extra: Partial<ModelRequirements> = {}): ModelRequirements {
    return {
        capability: "video",
        videoReferenceFallback: true,
        input: {
            textCount: 1,
            imageCount: input.imageCount,
            referenceImageCount: input.referenceImageCount ?? input.imageCount,
            videoCount: input.videoCount ?? 0,
            audioCount: input.audioCount ?? 0,
            characterCount: input.characterCount ?? 0,
        },
        ...extra,
    };
}

describe("首页与灵感广场视频模式默认全能参考与回退", () => {
    test("同样两张图片可显式切换首尾帧和全能参考，报价和请求操作一致", () => {
        const channel = createModelChannel({ id: "ark", scope: "system", interfaceType: "volcengine-ark-video", models: ["seedance-2.0"], modelCosts: [{ model: "seedance-2.0", capability: "video", unitPriceMicrocredits: 100 }] });
        const config = configWithChannel(channel, "seedance-2.0");
        const images = ["first", "last"].map((id) => ({ id, name: id, type: "image/png", previewUrl: "", dataUrl: "", storageKey: "resource:" + id }));
        for (const mode of ["all", "frames"] as const) {
            const requirements = creationVideoRequirements(mode, images, true);
            const operation = mode === "frames" ? "image_to_video" : "reference_to_video";
            const metadata = creationVideoMetadata(config, config.videoModel, requirements, images);
            expect(modelCompatibilityError(config, config.videoModel, requirements)).toBe("");
            expect(modelQuoteRequest(config, config.videoModel, "video", requirements)?.intent.operation).toBe(operation);
            expect(metadata.videoEditOperation).toBe(operation);
            if (mode === "frames") expect(metadata).toMatchObject({ videoStartFrameNodeId: "first", videoEndFrameNodeId: "last" });
            else expect(metadata).not.toHaveProperty("videoStartFrameNodeId");
        }
        expect(assignVideoFrames({ mode: "frames", last: "last" }, images.slice(1))).toEqual({ first: undefined, last: images[1] });
        expect(assignVideoFrames({ mode: "frames", last: "last" }, [images[1], images[0]])).toEqual({ first: images[0], last: images[1] });
    });
    test("同时支持全能参考和图生视频的模型默认走 reference_to_video", () => {
        const channel = createModelChannel({
            id: "ark-sys",
            scope: "system",
            interfaceType: "volcengine-ark-video",
            models: ["seedance-2.0"],
            modelCosts: [{ model: "seedance-2.0", capability: "video", unitPriceMicrocredits: 100 }],
        });
        const config = configWithChannel(channel, "seedance-2.0");
        const model = config.videoModel;

        for (const imageCount of [1, 2]) {
            const requirements = videoRequirements({ imageCount });
            expect(resolveVideoOperationForModel(config, model, requirements.input!, undefined, true)).toBe("reference_to_video");
            expect(modelCompatibilityError(config, model, requirements)).toBe("");
            expect(modelQuoteRequest(config, model, "video", requirements)?.intent.operation).toBe("reference_to_video");
        }

        const zeroImages = videoRequirements({ imageCount: 0 });
        expect(resolveVideoOperationForModel(config, model, zeroImages.input!, undefined, true)).toBe("text_to_video");

        const audioOnly = videoRequirements({ imageCount: 0, audioCount: 1 });
        expect(resolveVideoOperationForModel(config, model, audioOnly.input!, undefined, true)).toBe("audio_to_video");
    });

    test("含两种操作的逻辑模型默认走 reference_to_video，报价意图同步", () => {
        const channel = createModelChannel({
            id: "public",
            scope: "system",
            interfaceType: "volcengine-ark-video",
            models: ["logical-omni"],
            modelCosts: [
                {
                    model: "logical-omni",
                    logicalModelId: "lm-omni",
                    capability: "video",
                    unitPriceMicrocredits: 100,
                    logicalCapabilitySpec: {
                        capability: "video",
                        operations: ["text_to_video", "image_to_video", "reference_to_video"],
                        inputs: {
                            text: { min: 0, max: 1 },
                            image: { min: 0, max: 9 },
                        },
                    },
                },
            ],
        });
        const config = configWithChannel(channel, "logical-omni");
        const model = config.videoModel;
        const requirements = videoRequirements({ imageCount: 1 });

        expect(resolveVideoOperationForModel(config, model, requirements.input!, undefined, true)).toBe("reference_to_video");
        expect(modelCompatibilityError(config, model, requirements)).toBe("");
        expect(modelQuoteRequest(config, model, "video", requirements)?.intent.operation).toBe("reference_to_video");
    });

    test("仅支持 reference_to_video 的模型传单图直接通过", () => {
        const channel = createModelChannel({
            id: "order-sys",
            scope: "system",
            interfaceType: "video-order-v1",
            models: ["order-video"],
            modelCosts: [{ model: "order-video", capability: "video", unitPriceMicrocredits: 100 }],
        });
        const config = configWithChannel(channel, "order-video");
        const model = config.videoModel;
        const requirements = videoRequirements({ imageCount: 1 });

        expect(resolveVideoOperationForModel(config, model, requirements.input!, undefined, true)).toBe("reference_to_video");
        expect(modelCompatibilityError(config, model, requirements)).toBe("");
        expect(modelQuoteRequest(config, model, "video", requirements)?.intent.operation).toBe("reference_to_video");
    });

    test("仅支持 image_to_video 的模型在 1-2 张纯图时回退，视频参考或超 2 张图不回退", () => {
        const veoChannel = createModelChannel({
            id: "veo-sys",
            scope: "system",
            interfaceType: "gemini-veo",
            models: ["veo-3"],
            modelCosts: [{ model: "veo-3", capability: "video", unitPriceMicrocredits: 100 }],
        });
        const veoConfig = configWithChannel(veoChannel, "veo-3");
        const veoModel = veoConfig.videoModel;

        const oneImage = videoRequirements({ imageCount: 1 });
        expect(resolveVideoOperationForModel(veoConfig, veoModel, oneImage.input!, undefined, true)).toBe("image_to_video");
        expect(modelCompatibilityError(veoConfig, veoModel, oneImage)).toBe("");
        expect(modelQuoteRequest(veoConfig, veoModel, "video", oneImage)?.intent.operation).toBe("image_to_video");

        const withVideo = videoRequirements({ imageCount: 1, videoCount: 1 });
        expect(resolveVideoOperationForModel(veoConfig, veoModel, withVideo.input!, undefined, true)).toBe("reference_to_video");
        expect(modelCompatibilityError(veoConfig, veoModel, withVideo)).not.toBe("");

        const threeImages = videoRequirements({ imageCount: 3 });
        expect(resolveVideoOperationForModel(veoConfig, veoModel, threeImages.input!, undefined, true)).toBe("reference_to_video");
        expect(modelCompatibilityError(veoConfig, veoModel, threeImages)).not.toBe("");

        const logicalI2vChannel = createModelChannel({
            id: "public-i2v",
            scope: "system",
            interfaceType: "gemini-veo",
            models: ["logical-i2v"],
            modelCosts: [
                {
                    model: "logical-i2v",
                    logicalModelId: "lm-i2v",
                    capability: "video",
                    unitPriceMicrocredits: 100,
                    logicalCapabilitySpec: {
                        capability: "video",
                        operations: ["text_to_video", "image_to_video"],
                        inputs: {
                            text: { min: 0, max: 1 },
                            image: { min: 0, max: 2 },
                        },
                    },
                },
            ],
        });
        const logicalI2vConfig = configWithChannel(logicalI2vChannel, "logical-i2v");
        const logicalI2vModel = logicalI2vConfig.videoModel;

        expect(resolveVideoOperationForModel(logicalI2vConfig, logicalI2vModel, oneImage.input!, undefined, true)).toBe("image_to_video");
        expect(modelCompatibilityError(logicalI2vConfig, logicalI2vModel, oneImage)).toBe("");
        expect(modelQuoteRequest(logicalI2vConfig, logicalI2vModel, "video", oneImage)?.intent.operation).toBe("image_to_video");
        expect(resolveVideoOperationForModel(logicalI2vConfig, logicalI2vModel, threeImages.input!, undefined, true)).toBe("reference_to_video");
        expect(modelCompatibilityError(logicalI2vConfig, logicalI2vModel, threeImages)).not.toBe("");
    });
});
