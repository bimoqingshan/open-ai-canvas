import { afterEach, describe, expect, test } from "bun:test";
import { fetchVoiceTranscriptionStatus, transcribeVoiceAudio } from "../src/services/api/audio";
import { apiClient } from "../src/services/api/request";

const originalAdapter = apiClient.defaults.adapter;

afterEach(() => {
    apiClient.defaults.adapter = originalAdapter;
});

describe("voice transcription", () => {
    test("only switches to browser recognition when the backend reports it is unavailable", async () => {
        for (const available of [true, false]) {
            apiClient.defaults.adapter = async (config) => {
                expect(config.url).toBe("/audio/transcriptions/status");
                return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data: { available } } };
            };
            expect(await fetchVoiceTranscriptionStatus()).toBe(available);
        }
        apiClient.defaults.adapter = async () => {
            throw new Error("disconnected");
        };
        await expect(fetchVoiceTranscriptionStatus()).rejects.toThrow();
    });

    test("uploads multipart audio and language through the session client", async () => {
        apiClient.defaults.adapter = async (config) => {
            expect(config.url).toBe("/audio/transcriptions");
            expect(config.data).toBeInstanceOf(FormData);
            expect(config.data.get("file").name).toBe("voice.ogg");
            expect(config.data.get("language")).toBe("zh");
            return { config, headers: {}, status: 200, statusText: "OK", data: { code: 0, data: { text: "  一只戴墨镜的猫  ", duration: 1.8 } } };
        };
        const blob = new Blob(["OggS-audio"], { type: "audio/ogg;codecs=opus" });
        expect(await transcribeVoiceAudio(blob, { language: "zh" })).toEqual({ text: "一只戴墨镜的猫", duration: 1.8 });
    });

    test("rejects empty audio and unsuccessful business responses", async () => {
        await expect(transcribeVoiceAudio(new Blob())).rejects.toThrow("未录到有效语音");
        apiClient.defaults.adapter = async (config) => ({ config, headers: {}, status: 200, statusText: "OK", data: { code: 503, msg: "语音转文字服务暂未配置" } });
        await expect(transcribeVoiceAudio(new Blob(["audio"]))).rejects.toThrow("语音转文字服务暂未配置");
    });
});
