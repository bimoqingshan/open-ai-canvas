import { afterEach, expect, test } from "bun:test";
import { apiClient } from "@/services/api/request";
import { applyDramaAssetImport, DRAMA_ASSET_PACKAGE_FORMAT, planDramaAssetImport, type DramaAssetPackage } from "@/services/drama-asset-import";

const originalAdapter = apiClient.defaults.adapter;
afterEach(() => {
    apiClient.defaults.adapter = originalAdapter;
});

test("短剧导入按预览版本写入，冲突的剧情段保留新内容，其余剧情段仍能导入", async () => {
    const pkg: DramaAssetPackage = {
        file: new Blob(),
        manifest: {
            format: DRAMA_ASSET_PACKAGE_FORMAT,
            version: 1,
            exportedAt: "2026-10-01",
            drama: { name: "山水", aspectRatio: "16:9" },
            includes: { media: false, prompts: true },
            cast: [],
            episodes: [
                {
                    number: 1,
                    title: "日出",
                    shots: [],
                    segments: [
                        { index: 0, title: "开场", videoPrompt: "晨光" },
                        { index: 1, title: "转场", videoPrompt: "薄雾" },
                    ],
                },
            ],
        },
        entry: () => undefined,
    };
    const writes: unknown[] = [];
    apiClient.defaults.adapter = async (config) => {
        const ok = (data: unknown) => ({ config, status: 200, statusText: "", headers: {}, data: { code: 0, data } });
        if (config.method === "get" && config.url === "/dramas/proj")
            return ok({
                project: { id: "proj" },
                production: { status: "draft", settings: { reviewMode: "auto" } },
                episodes: [{ id: "ep1", number: 1, stage: "queued", stats: { segments: 2, promptReady: 0, videoReady: 0, videoGenerated: 0, failed: 0 } }],
                inbox: [],
                inboxCount: 0,
                inboxFailureCount: 0,
                inboxRetryCounts: { images: 0, videos: 0 },
                jobCounts: {},
            });
        if (config.method === "get" && config.url === "/dramas/proj/episodes/ep1")
            return ok({
                segments: [
                    { index: 0, videoPrompt: "旧版", revision: 7 },
                    { index: 1, videoPrompt: "", revision: 0 },
                ],
            });
        if (config.method === "patch") {
            writes.push(JSON.parse(String(config.data)));
            if (config.url === "/dramas/proj/episodes/ep1/segments/0") return { config, status: 409, statusText: "", headers: {}, data: { code: 409, reason: "drama_segment_changed", msg: "segment changed" } };
            if (config.url === "/dramas/proj/episodes/ep1/segments/1") return ok({ saved: true });
        }
        throw new Error(`unexpected request: ${config.method} ${config.url}`);
    };
    const plan = await planDramaAssetImport("proj", pkg, { castText: false, castImages: false, shotPrompts: false, segmentPrompts: true });
    const result = await applyDramaAssetImport("proj", pkg, plan);
    expect(writes).toEqual([
        { videoPromptOverride: "晨光", expectedRevision: 7 },
        { videoPromptOverride: "薄雾", expectedRevision: 0 },
    ]);
    expect(result.succeeded).toBe(1);
    expect(result.failed).toHaveLength(1);
    expect(result.failed[0]!.label).toContain("第 1 段");
    expect(result.failed[0]!.message).toContain("重新预览");
});
