import { describe, expect, spyOn, test } from "bun:test";
import axios from "axios";

import { apiClient } from "@/services/api/request";
import { ResourceUploadError } from "@/services/api/resources";
import * as imageStorage from "@/services/image-storage";
import { useUserStore } from "@/stores/use-user-store";
import { clearPermanentMediaUploadFailures, ensureRemoteResourceReferences, restoreRemoteTextNodeContents, uploadLocalStorageKey } from "@/services/user-data-sync-media";

describe("画布资源引用同步", () => {
    test("文本节点保留正文，只同步资源定位键", async () => {
        const node = {
            type: "text",
            metadata: {
                content: "这是上传文件的正文",
                prompt: "这是上传文件的正文",
                storageKey: "resource:text-file",
                mimeType: "text/plain",
            },
        };

        const synced = await ensureRemoteResourceReferences(node);

        expect(synced.metadata.content).toBe(node.metadata.content);
        expect(synced.metadata.prompt).toBe(node.metadata.prompt);
        expect(synced.metadata.storageKey).toBe("resource:text-file");
    });

    test("媒体节点仍将展示字段转换为资源地址", async () => {
        const node = {
            type: "image",
            metadata: {
                content: "blob:image",
                storageKey: "resource:image-file",
            },
        };

        const synced = await ensureRemoteResourceReferences(node);

        expect(synced.metadata.content).toContain("/resources/image-file/file");
    });

    test("加载旧画布时恢复已被保存成资源 URL 的文本正文", async () => {
        const project = {
            nodes: [
                {
                    type: "text",
                    metadata: {
                        content: "/api/resources/text-file/file",
                        prompt: "上传文件的原始正文",
                        storageKey: "resource:text-file",
                    },
                },
            ],
        };

        const restored = await restoreRemoteTextNodeContents(project, async () => null);

        expect(restored.nodes[0].metadata.content).toBe("上传文件的原始正文");
    });

    test("没有可恢复的 prompt 时从资源文件读取正文", async () => {
        const project = {
            nodes: [{ type: "text", metadata: { content: "/api/resources/text-file/file", storageKey: "resource:text-file" } }],
        };

        const restored = await restoreRemoteTextNodeContents(project, async () => "从资源恢复的正文");

        expect(restored.nodes[0].metadata.content).toBe("从资源恢复的正文");
        expect(restored.nodes[0].metadata.prompt).toBe("从资源恢复的正文");
    });

    test("缓存 400/413/415 永久上传失败，避免后台同步风暴；限额变化或清理后可重试，403/500 不缓存", async () => {
        clearPermanentMediaUploadFailures();
        const previousAdapter = apiClient.defaults.adapter;
        const previousLimits = { ...useUserStore.getState().runtimeLimits };
        const blobSpy = spyOn(imageStorage, "getImageBlob").mockResolvedValue(new Blob(["img"], { type: "image/png" }));
        let calls = 0;
        let nextStatus = 400;
        let nextMsg = "单个上传文件必须小于 100MB";
        apiClient.defaults.adapter = async (config) => {
            calls += 1;
            throw new axios.AxiosError(`Request failed with status code ${nextStatus}`, "ERR_BAD_REQUEST", config, undefined, {
                data: { code: nextStatus, data: null, msg: nextMsg },
                status: nextStatus,
                statusText: "Error",
                headers: {},
                config,
            });
        };
        try {
            const key = "image:test-user:oversized-1";
            // 首次 400 请求发网并缓存。
            await expect(uploadLocalStorageKey(key, {})).rejects.toMatchObject({ name: "ResourceUploadError", status: 400, permanent: true, message: nextMsg });
            expect(calls).toBe(1);
            // 第二次直接命中缓存，不再发网。
            await expect(uploadLocalStorageKey(key, {})).rejects.toBeInstanceOf(ResourceUploadError);
            expect(calls).toBe(1);

            // 后台提高单文件上限后自动失效缓存并允许重试。
            useUserStore.setState({ runtimeLimits: { ...useUserStore.getState().runtimeLimits, resourceUploadMB: 200 } });
            await expect(uploadLocalStorageKey(key, {})).rejects.toMatchObject({ status: 400, permanent: true });
            expect(calls).toBe(2);

            // 显式清理缓存后也允许重试。
            clearPermanentMediaUploadFailures();
            await expect(uploadLocalStorageKey(key, {})).rejects.toMatchObject({ status: 400, permanent: true });
            expect(calls).toBe(3);

            // 403 与 500 不应被永久失败缓存屏蔽。
            for (const status of [403, 500]) {
                nextStatus = status;
                nextMsg = `error-${status}`;
                const statusKey = `image:test-user:non-cached-${status}`;
                const before = calls;
                await expect(uploadLocalStorageKey(statusKey, {})).rejects.toMatchObject({ status });
                await expect(uploadLocalStorageKey(statusKey, {})).rejects.toMatchObject({ status });
                expect(calls - before).toBe(2);
            }
        } finally {
            clearPermanentMediaUploadFailures();
            useUserStore.setState({ runtimeLimits: previousLimits });
            blobSpy.mockRestore();
            apiClient.defaults.adapter = previousAdapter;
        }
    });
});
