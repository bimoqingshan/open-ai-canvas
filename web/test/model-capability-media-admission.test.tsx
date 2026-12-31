import { expect, test } from "bun:test";
import { renderToStaticMarkup } from "react-dom/server";
import { ModelCapabilityEditor } from "@/components/model-capability-editor";
import { defaultModelCapabilityConfig } from "@/lib/model-capabilities";
import { capabilitySnapshot } from "@/pages/admin/components/saved-capability-templates";
import { prepareBackendGenerationTask } from "@/services/api/generation-task";
import { createModelChannel, defaultConfig, encodeChannelModel } from "@/stores/use-config-store";

const image = { id: "first", name: "first.png", type: "image/png", dataUrl: "", storageKey: "resource:first", width: 1280, height: 720 };

function configuredModel(capability: "image" | "video") {
    const protocol = capability === "video" ? "newapi-channel-2" : "openai-image";
    const name = `bounded-${capability}`;
    const profile = defaultModelCapabilityConfig(protocol, name);
    profile[capability]!.references.maxImageAspectRatio = 2.5;
    profile[capability]!.references.minImageWidth = 300;
    if (capability === "video") {
        const video = profile.video!;
        video.references.maxImages = 3;
        video.resolutions = ["720p", "1080p"];
        video.defaultResolution = "720p";
        video.ratios = ["16:9"];
        video.defaultRatio = "16:9";
        video.duration = { selection: "enum", values: [5, 10], default: 5 };
        const base = { maxImages: 2, maxVideos: 0, maxAudios: 0, requiresImage: false, videoRequiresImage: false, audioRequiresImage: false, allowsMute: true };
        video.combinations = [
            { ...base, resolutions: ["720p"], seconds: [5, 10] },
            { ...base, resolutions: ["1080p"], seconds: [5], maxTotalReferences: 1 },
        ];
    }
    const { capabilityConfig } = capabilitySnapshot({ capability, capabilityConfig: profile });
    expect(capabilityConfig?.[capability]?.references).toMatchObject({ minImageWidth: 300, maxImageAspectRatio: 2.5 });
    if (capability === "video") expect(capabilityConfig?.video?.combinations).toEqual(profile.video!.combinations);
    const channel = createModelChannel({
        id: "bounded",
        name: "bounded",
        baseUrl: "https://example.com",
        interfaceType: protocol,
        models: [name],
        modelCosts: [{ model: name, capability, protocol, capabilityConfig, billingMode: "fixed_request", unitPriceMicrocredits: 1 }],
    });
    const config = { ...defaultConfig, channels: [channel], model: encodeChannelModel(channel.id, name), interfaceType: channel.interfaceType, size: "16:9", vquality: "1080p", videoSeconds: "5" };
    return { capabilityConfig, config, protocol };
}

test.each(["image", "video"] as const)("%s 模型在后台可配置参考图宽高比，在准备任务时拒绝超出范围的图片", async (mode) => {
    const { capabilityConfig, config, protocol } = configuredModel(mode);
    const html = renderToStaticMarkup(<ModelCapabilityEditor capability={mode} protocol={protocol} section="references" value={capabilityConfig} />);
    expect(html).toContain("最大宽高比");
    expect(html).toContain("最小宽度");
    if (mode === "video") expect(html).toContain("供货线路组合");
    await expect(prepareBackendGenerationTask({ mode, config, prompt: "全景", referenceImages: [{ ...image, width: 3500 }] })).rejects.toThrow("参考图宽高比");
});

test("创作和画布的公共任务入口按同一条线路核对时长、分辨率与参考素材", async () => {
    const { config } = configuredModel("video");
    const task = { mode: "video" as const, config, prompt: "运镜", referenceImages: [image] };
    await expect(prepareBackendGenerationTask({ ...task, config: { ...config, videoSeconds: "10" } })).rejects.toThrow("没有供货线路");
    await expect(prepareBackendGenerationTask({ ...task, referenceImages: [image, { ...image, id: "second", storageKey: "resource:second" }] })).rejects.toThrow("没有供货线路");
    const prepared = await prepareBackendGenerationTask(task);
    expect(prepared.input).toMatchObject({ config: { vquality: "1080p", videoSeconds: "5" }, referenceImages: [{ storageKey: "resource:first", width: 1280, height: 720 }] });
});
