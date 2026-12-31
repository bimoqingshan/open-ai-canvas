import { expect, test } from "bun:test";
import { renderToStaticMarkup } from "react-dom/server";
import { ModelCapabilityEditor } from "@/components/model-capability-editor";
import { AudioSettingsPanel } from "@/components/audio-settings-panel";
import { canvasThemes } from "@/lib/canvas-theme";
import type { AudioCapabilityConfig } from "@/lib/model-capabilities";
import { prepareBackendGenerationTask, submitBackendGenerationTask } from "@/services/api/generation-task";
import { createModelChannel, defaultConfig, encodeChannelModel } from "@/stores/use-config-store";

const audio: AudioCapabilityConfig = {
    promptMaxChars: 4,
    promptLengthUnit: "utf16",
    requiredOptions: ["audioInstructions"],
    instructionsMaxChars: 2,
    lyricsMaxChars: 2,
    options: { audioVoice: { values: ["nova"] }, audioSpeed: { min: 0.5, max: 2, step: 0.25 }, audioFormat: { values: ["wav"] } },
};

function speechOptions(profile = audio) {
    const name = "tts";
    const channel = createModelChannel({
        id: "speech",
        name: "语音",
        scope: "system",
        models: [name],
        interfaceType: "openai-audio",
        modelCosts: [{ model: name, capability: "audio", protocol: "openai-audio", unitPriceMicrocredits: 1, capabilityConfig: { version: 1, audio: profile } }],
    });
    const config = { ...defaultConfig, channels: [channel], model: encodeChannelModel(channel.id, name), audioVoice: "nova", audioFormat: "wav", audioSpeed: "1.25", audioInstructions: "轻声" };
    return { mode: "audio" as const, prompt: "你好🎧", config, metadata: { audioLyrics: "唱🎧" } };
}

test("音频模型编辑器使用保存的限制展示参数", () => {
    const html = renderToStaticMarkup(<ModelCapabilityEditor capability="audio" value={{ version: 1, audio }} />);
    for (const label of ["UTF-16 单元", "独立歌词最长字符数", "nova", "最低语速", "必须填写演绎指令"]) expect(html).toContain(label);
});

test("声音设置提示必填项并标记超出范围的格式和语速", () => {
    const { config } = speechOptions();
    const html = renderToStaticMarkup(<AudioSettingsPanel config={config} theme={Object.values(canvasThemes)[0]} onConfigChange={() => {}} />);
    expect(html).toContain("声音指令（必填）");
    expect(html).toContain('aria-required="true"');
    expect(html).toMatch(/<input(?=[^>]*value="mp3")(?=[^>]*disabled)[^>]*>/);
    expect(html).not.toMatch(/<input(?=[^>]*value="wav")(?=[^>]*disabled)[^>]*>/);
});

test("音频预检和请求采用相同的音色、格式、语速与字符计数，个人音色保留档案 ID", async () => {
    const request = speechOptions();
    const task = await prepareBackendGenerationTask(request);
    expect(task.input).toMatchObject({ mode: "audio", config: { audioVoice: "nova", audioFormat: "wav", audioSpeed: "1.25", audioInstructions: "轻声", capabilityConfig: { audio } } });
    const profileTask = await prepareBackendGenerationTask({ ...request, config: { ...request.config, audioVoice: "profile:owned" } });
    expect(profileTask.input).toMatchObject({ config: { voiceProfileId: "owned" } });
    await prepareBackendGenerationTask({ ...speechOptions({ ...audio, promptLengthUnit: "" }), prompt: "你好🎧🎧" });
});

test("音频请求超限时提交入口不会调用任务服务", async () => {
    const request = speechOptions();
    let submissions = 0;
    const dependencies = {
        createTask: async () => {
            submissions++;
            throw new Error("unexpected task");
        },
        waitTask: async () => {
            throw new Error("unexpected wait");
        },
        createId: () => "unused",
    };
    const submit = (patch: Partial<typeof request.config>) => submitBackendGenerationTask({ ...request, config: { ...request.config, ...patch } }, dependencies);
    await expect(submit({ audioVoice: "other" })).rejects.toThrow("音色");
    await expect(submit({ audioFormat: "mp3" })).rejects.toThrow("音频格式");
    await expect(submit({ audioSpeed: "2.5" })).rejects.toThrow("语速");
    await expect(submit({ audioSpeed: "1.1" })).rejects.toThrow("步长");
    await expect(submit({ audioInstructions: " " })).rejects.toThrow("要求填写演绎指令");
    await expect(submit({ audioInstructions: "轻声说" })).rejects.toThrow("演绎指令长度");
    await expect(submitBackendGenerationTask({ ...request, prompt: "你好呀🎧" }, dependencies)).rejects.toThrow("UTF-16");
    await expect(submitBackendGenerationTask({ ...request, metadata: { audioLyrics: "春天里" } }, dependencies)).rejects.toThrow("歌词");
    await expect(submitBackendGenerationTask({ ...request, metadata: { audioLyrics: 123 } }, dependencies)).rejects.toThrow("歌词必须为文本");
    expect(submissions).toBe(0);
});

test("逻辑模型有一条音频线路可用即允许提交", async () => {
    const request = speechOptions();
    const model = request.config.channels[0].modelCosts![0];
    model.logicalModelId = "logical";
    model.logicalCapabilitySpec = { version: 1, capability: "audio" };
    const strict = { version: 1 as const, capability: "audio" as const, ...audio, promptMaxChars: 1 };
    model.logicalCapabilityProfiles = [strict, { ...strict, promptMaxChars: 4 }];
    await prepareBackendGenerationTask(request);
    model.logicalCapabilityProfiles = [strict];
    await expect(prepareBackendGenerationTask(request)).rejects.toThrow("UTF-16");
});
