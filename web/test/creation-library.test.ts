import { describe, expect, test } from "bun:test";
import { remoteAssetToPickerItem, type AssetLibraryPickerItem } from "@/components/assets/asset-library-picker-modal";
import { creationLibraryDisabledReason, creationLibrarySelectionToAttachments, creationPickerMediaKinds, creationPickerMode } from "@/pages/create/creation-library";
import { creationReferenceIssue } from "@/pages/create/creation-references";
import type { Asset } from "@/stores/use-asset-store";

const base = { title: "远端素材", coverUrl: "", tags: [], createdAt: "2026-10-01T00:00:00Z", updatedAt: "2026-10-01T00:00:00Z" };
const image: Asset = { ...base, id: "remote-image", kind: "image", data: { dataUrl: "https://example.com/image.png", width: 1280, height: 720, bytes: 1024, mimeType: "image/png" } };
const video: Asset = { ...base, id: "remote-video", kind: "video", data: { url: "https://example.com/video.mp4", storageKey: "resource:video", width: 1280, height: 720, durationMs: 1000, bytes: 2048, mimeType: "video/mp4" } };
const audio: Asset = { ...base, id: "remote-audio", kind: "audio", data: { url: "https://example.com/audio.mp3", storageKey: "resource:audio", durationMs: 1000, bytes: 512, mimeType: "audio/mpeg" } };

function remoteItem(asset: Asset, mode: "text" | "image" | "video" | "audio" = "text") {
    return remoteAssetToPickerItem(asset, undefined, true, creationLibraryDisabledReason(mode, asset.kind));
}

describe("creation remote library", () => {
    test("个人图像和视频草稿能先选媒体，提交前仍按所选模式和模型检查", () => {
        const limits = { maxImages: 0, maxVideos: 0, maxAudios: 0 };
        for (const mode of ["image", "video"] as const) {
            const picker = creationPickerMode(mode, false);
            expect(creationPickerMediaKinds(picker, limits)).toEqual(["image", "video", "audio"]);
            const items = [video, image, audio].map((asset) => remoteAssetToPickerItem(asset, undefined, true, creationLibraryDisabledReason(picker, asset.kind, limits)));
            const ids = items.map(({ id }) => id);
            const attachments = creationLibrarySelectionToAttachments(ids, items, picker, limits);
            expect(attachments.map(({ id }) => id)).toEqual(ids.map((id) => `asset:${id}`));
            expect(creationReferenceIssue(attachments, mode, 0, limits)).toContain("1/0");
            expect(creationReferenceIssue(attachments, "video", 3, { maxImages: 1, maxVideos: 1, maxAudios: 1 })).toBe("");
            expect(() => creationLibrarySelectionToAttachments([video.id], [{ ...items[0], disabledReason: "素材不可用" }], picker, limits)).toThrow("素材不可用");
        }
        expect(creationPickerMediaKinds(creationPickerMode("audio", false))).toEqual(["audio"]);
        expect(creationPickerMediaKinds(creationPickerMode("video", true))).toEqual(["image"]);
        expect(creationPickerMediaKinds(creationPickerMode("image", false, true), limits, true)).toEqual(["image"]);
        expect(creationPickerMediaKinds(creationPickerMode("video", false, true), limits, true)).toEqual([]);
    });

    test("团队文本创作只允许插入文本，其他模式仍可选各自的媒体", () => {
        const text: Asset = { ...base, id: "team-text", kind: "text", data: { content: "开场旁白" } };
        const item = remoteAssetToPickerItem(text, undefined, true, creationLibraryDisabledReason("text", text.kind, undefined, true));
        expect(item.disabledReason).toBeUndefined();
        for (const media of [image, video, audio]) {
            expect(creationLibraryDisabledReason("text", media.kind, undefined, true)).toBeTruthy();
        }
        expect(creationLibraryDisabledReason("image", "image", undefined, true)).toBeUndefined();
        expect(creationLibraryDisabledReason("audio", "audio", undefined, true)).toBeUndefined();
        const limits = { maxImages: 1, maxVideos: 1, maxAudios: 1 };
        expect(creationLibraryDisabledReason("video", "video", limits, true)).toBeUndefined();
        expect(creationLibraryDisabledReason("video", "audio", limits, true)).toBeTruthy();
    });

    test("uncached remote media can be selected and converted without a local asset record", () => {
        const items = [remoteItem(image), remoteItem(video), remoteItem(audio)];
        expect(items.every((item) => !item.disabledReason)).toBe(true);
        const attachments = creationLibrarySelectionToAttachments([audio.id, image.id, video.id], items, "text");
        expect(attachments.map((item) => item.id)).toEqual([`asset:${audio.id}`, `asset:${image.id}`, `asset:${video.id}`]);
        expect(attachments.map((item) => item.type)).toEqual(["audio/mpeg", "image/png", "video/mp4"]);
        expect(attachments[0].url).toBe(audio.data.url);
        expect(attachments[1].url).toBe(image.data.dataUrl);
        expect(attachments[2].storageKey).toBe(video.data.storageKey);
    });

    test("unselected items from other pages are not added to the references", () => {
        const attachments = creationLibrarySelectionToAttachments([video.id, image.id], [remoteItem(image), remoteItem(audio), remoteItem(video)], "text");
        expect(attachments.map((item) => item.id)).toEqual([`asset:${video.id}`, `asset:${image.id}`]);
    });

    test("other callers still reject uncached assets unless they accept remote records", () => {
        expect(remoteAssetToPickerItem(image, undefined, false).disabledReason).toBe("此素材不适用于当前操作");
        const known = { ...remoteItem(image), disabledReason: "素材不可用" };
        expect(remoteAssetToPickerItem(image, known, true).disabledReason).toBe("素材不可用");
    });

    test("image creation applies the same media restrictions before selection and on confirmation", () => {
        expect(remoteItem(image, "image").disabledReason).toBeUndefined();
        expect(remoteItem(video, "image").disabledReason).toBe("图片创作仅支持参考图");
        expect(remoteItem(audio, "image").disabledReason).toBe("图片创作仅支持参考图");
        expect(() => creationLibrarySelectionToAttachments([image.id, video.id], [remoteItem(image), remoteItem(video)], "image")).toThrow("图片创作仅支持参考图");
    });

    test("audio creation only accepts audio references", () => {
        expect(remoteItem(audio, "audio").disabledReason).toBeUndefined();
        expect(remoteItem(image, "audio").disabledReason).toBe("音频创作仅支持参考音频");
        expect(() => creationLibrarySelectionToAttachments([image.id], [remoteItem(image)], "audio")).toThrow("音频创作仅支持参考音频");
    });

    test("video creation revalidates changed model capabilities on confirmation", () => {
        const limits = { maxImages: 1, maxVideos: 1, maxAudios: 0 };
        expect(creationLibraryDisabledReason("video", "image", limits)).toBeUndefined();
        expect(creationLibraryDisabledReason("video", "video", limits)).toBeUndefined();
        expect(remoteAssetToPickerItem(audio, undefined, true, creationLibraryDisabledReason("video", "audio", limits)).disabledReason).toBe("当前视频模型不支持参考音频");
        expect(() => creationLibrarySelectionToAttachments([audio.id], [remoteItem(audio)], "video", limits)).toThrow("当前视频模型不支持参考音频");
        expect(creationLibrarySelectionToAttachments([video.id], [remoteItem(video)], "video", limits)[0].id).toBe(`asset:${video.id}`);
    });

    test("missing, disabled and unsupported records fail explicitly", () => {
        expect(() => creationLibrarySelectionToAttachments([image.id, "missing"], [remoteItem(image)], "text")).toThrow("所选素材已不存在");
        expect(() => creationLibrarySelectionToAttachments([image.id], [{ ...remoteItem(image), disabledReason: "素材不可用" }], "text")).toThrow("素材不可用");
        const text: Asset = { ...base, id: "remote-text", kind: "text", data: { content: "参考文本" } };
        expect(remoteItem(text).disabledReason).toBe("此类型素材暂不支持作为创作参考");
        expect(() => creationLibrarySelectionToAttachments([text.id], [remoteAssetToPickerItem(text, undefined, true)], "text")).toThrow("此类型素材暂不支持作为创作参考");
    });

    test("plugin assets are still converted alongside remote library assets", () => {
        const external: AssetLibraryPickerItem = {
            id: "external:eagle:image",
            title: "Eagle 图片",
            category: "external:eagle",
            kindLabel: "图片",
            external: { sourceId: "eagle", sourceName: "Eagle", item: { id: "image", title: "Eagle 图片", kind: "image", fileUrl: "https://example.com/external.png" } },
        };
        const attachments = creationLibrarySelectionToAttachments([external.id, image.id], [remoteItem(image), external], "text");
        expect(attachments.map((item) => item.id)).toEqual([external.id, `asset:${image.id}`]);
        expect(attachments[0].url).toBe("https://example.com/external.png");
    });
});
