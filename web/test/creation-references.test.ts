import { describe, expect, test } from "bun:test";

import { canvasResourceMentionToken } from "../src/lib/canvas/canvas-resource-references";
import { creationAttachmentKind, creationFileAccepted, creationMediaAspectRatio, creationUploadAccept, type CreationAttachment } from "../src/pages/create/creation-assets";
import {
    buildCreationMentionReferences,
    displayCreationPrompt,
    expandCreationPrompt,
    creationReferenceIssue,
    creationHistoryReferences,
    creationSkillIssue,
    pinnedCreationSkills,
    reconcileCreationAttachmentLimits,
    removeCreationReferenceTokens,
    replaceCreationAttachmentReference,
    selectedCreationReferences,
} from "../src/pages/create/creation-references";

function imageAttachment(id: string): CreationAttachment {
    return {
        id,
        name: `${id}.png`,
        type: "image/png",
        dataUrl: `data:image/png;base64,${id}`,
        previewUrl: `data:image/png;base64,${id}`,
    };
}

function mediaAttachment(id: string, type: string): CreationAttachment {
    return { id, name: id, type, url: `blob:${id}`, storageKey: `${id}:key`, previewUrl: "" };
}

describe("creation references", () => {
    test("技能挂载与 @ 引用去重，跨设备只恢复身份，超过 4 个或已取消安装时拦截", () => {
        const installed = Array.from({ length: 5 }, (_, i) => ({ skillId: "s" + i, skillName: "技能" + i, isAdded: true, description: "说明" })) as Parameters<typeof buildCreationMentionReferences>[0];
        const prompt = "@[skill:s0] @[skill:s1] 完成分镜";
        const references = buildCreationMentionReferences(installed);
        const selected = selectedCreationReferences(prompt, references, ["s0", "s2", "s3"]);
        expect(selected.map((item) => item.id)).toEqual(["skill:s0", "skill:s1", "skill:s2", "skill:s3"]);
        expect(creationSkillIssue(prompt, selected, ["s0", "s2", "s3"], installed, true)).toBe("");
        expect(creationSkillIssue(prompt, selected, ["s0", "s2", "s3", "s4"], installed, true)).toContain("4");
        expect(creationSkillIssue(prompt, selected, ["s0"], installed.slice(1), true)).toContain("不可用");
        const snapshots = creationHistoryReferences(selected);
        expect(snapshots[0]).not.toHaveProperty("skill");
        expect(pinnedCreationSkills(snapshots)).toEqual(["s0", "s2", "s3"]);
        expect(displayCreationPrompt(prompt, snapshots)).toEqual("@技能0 @技能1 完成分镜");
        const restored = buildCreationMentionReferences(installed, [], snapshots);
        expect(selectedCreationReferences(prompt, restored, []).map((item) => item.id)).toEqual(["skill:s0", "skill:s1"]);
    });
    test("切到较低上限的模型后保留全部素材及 @ 引用，切回后立即可用", () => {
        const attachments = [imageAttachment("first"), imageAttachment("second"), imageAttachment("third")];
        const references = buildCreationMentionReferences([], attachments);
        const prompt = references.map(canvasResourceMentionToken).join(" ");
        expect(creationReferenceIssue(attachments, "image", 1)).toContain("3/1");
        expect(creationReferenceIssue(attachments, "image", 3)).toBe("");
        expect(selectedCreationReferences(prompt, buildCreationMentionReferences([], attachments)).map((ref) => ref.attachmentId)).toEqual(["first", "second", "third"]);
    });

    test("超限提示区分类型，团队视频不能绕过音频约束", () => {
        const items = [mediaAttachment("video", "video/mp4"), mediaAttachment("audio", "audio/mpeg")];
        const limits = { maxImages: 2, maxVideos: 1, maxAudios: 1 };
        expect(creationReferenceIssue(items, "image", 5)).toContain("1/0");
        expect(creationReferenceIssue(items, "video", 4, limits)).toBe("");
        expect(creationReferenceIssue(items, "video", 4, limits, true)).toContain("1/0");
        expect(creationReferenceIssue(items, "text", 1)).toContain("2/1");
        expect(creationReferenceIssue(items.slice(1), "audio", 1)).toBe("");
        expect(creationReferenceIssue([], "image", 0)).toBe("");
    });

    test("视频参考内容分别遵守图片、视频和音频上限", () => {
        const attachments = [imageAttachment("image-1"), mediaAttachment("video-1", "video/mp4"), imageAttachment("image-2"), mediaAttachment("audio-1", "audio/mpeg"), mediaAttachment("video-2", "video/mp4")];
        const references = buildCreationMentionReferences([], attachments);
        const result = reconcileCreationAttachmentLimits(attachments, references, { maxImages: 1, maxVideos: 2, maxAudios: 0 });

        expect(result.attachments.map((attachment) => attachment.id)).toEqual(["image-1", "video-1", "video-2"]);
        expect(result.removedReferences.map((reference) => reference.attachmentId)).toEqual(["image-2", "audio-1"]);
    });

    test("视频参考内容在各类型均未超限时保留原数组", () => {
        const attachments = [imageAttachment("image"), mediaAttachment("video", "video/mp4"), mediaAttachment("audio", "audio/mpeg")];
        const result = reconcileCreationAttachmentLimits(attachments, buildCreationMentionReferences([], attachments), { maxImages: 1, maxVideos: 1, maxAudios: 1 });

        expect(result.attachments).toBe(attachments);
        expect(result.removedReferences).toEqual([]);
    });

    test("文本创作允许媒体和常用文档，图片创作仍只接受图片", () => {
        expect(creationFileAccepted("text", { name: "story.pdf", type: "application/pdf" })).toBe(true);
        expect(creationFileAccepted("text", { name: "clip.mp4", type: "video/mp4" })).toBe(true);
        expect(creationFileAccepted("image", { name: "story.pdf", type: "application/pdf" })).toBe(false);
        expect(creationUploadAccept("text")).toContain(".docx");
    });

    test("音频创作独立接受音频文件并拒绝其他参考类型", () => {
        expect(creationFileAccepted("audio", { name: "voice.mp3", type: "audio/mpeg" })).toBe(true);
        expect(creationFileAccepted("audio", { name: "cover.png", type: "image/png" })).toBe(false);
        expect(creationUploadAccept("audio")).toBe("audio/*");
        expect(creationUploadAccept("video", true)).toBe("image/*,video/*");
        expect(creationFileAccepted("video", { name: "voice.mp3", type: "audio/mpeg" }, true)).toBe(false);
    });

    test("文档附件会作为文本资源参与引用", () => {
        const attachment: CreationAttachment = { id: "document", name: "script.pdf", type: "application/pdf", url: "https://example.com/script.pdf", storageKey: "resource:document", bytes: 1024, previewUrl: "" };
        const [reference] = buildCreationMentionReferences([], [attachment]);

        expect(creationAttachmentKind(attachment)).toBe("file");
        expect(reference.kind).toBe("text");
        expect(reference.label).toBe("文件1");
    });

    test("不同附件类型分别按自己的引入顺序编号", () => {
        const audio: CreationAttachment = { id: "audio", name: "audio.mp3", type: "audio/mpeg", url: "blob:audio", storageKey: "audio:key", previewUrl: "" };
        const references = buildCreationMentionReferences([], [imageAttachment("first"), audio, imageAttachment("second")]);

        expect(references.map((reference) => reference.label)).toEqual(["图片1", "音频1", "图片2"]);
    });

    test("媒体占位按本次选择的画幅展示并为异常值提供模式回退", () => {
        expect(creationMediaAspectRatio("16:9", "video")).toBe("16 / 9");
        expect(creationMediaAspectRatio("1:1", "image")).toBe("1 / 1");
        expect(creationMediaAspectRatio("1920x1080", "image")).toBe("1920 / 1080");
        expect(creationMediaAspectRatio("auto", "video")).toBe("16 / 9");
        expect(creationMediaAspectRatio("auto", "image")).toBe("1 / 1");
    });

    test("替换图片时保留目标位置且提示词无需修改", () => {
        const attachments = [imageAttachment("first"), imageAttachment("second"), imageAttachment("third")];
        const references = buildCreationMentionReferences([], attachments);
        const oldToken = canvasResourceMentionToken(references[1]);
        const replacement = imageAttachment("replacement");

        const result = replaceCreationAttachmentReference(`让 ${oldToken} 靠近 ${oldToken}`, attachments, "second", replacement);
        const nextReferences = buildCreationMentionReferences([], result.attachments);
        const replacementReference = nextReferences.find((reference) => reference.attachmentId === replacement.id)!;
        const replacementToken = canvasResourceMentionToken(replacementReference);

        expect(result.attachments.map((attachment) => attachment.id)).toEqual(["first", "replacement", "third"]);
        expect(replacementReference.label).toBe("图片2");
        expect(result.prompt).toBe(`让 ${replacementToken} 靠近 ${replacementToken}`);
        expect(result.prompt).not.toContain(oldToken);
        expect(displayCreationPrompt(result.prompt, nextReferences)).toBe("让 @图片2 靠近 @图片2");
    });

    test("删除中间附件后只移除该附件引用，后续附件仍按稳定身份保留", () => {
        const attachments = ["first", "second", "third", "fourth", "fifth"].map(imageAttachment);
        const references = buildCreationMentionReferences([], attachments);
        const third = references[2];
        const fifth = references[4];
        const prompt = `删除前比较 ${canvasResourceMentionToken(third)} 和 ${canvasResourceMentionToken(fifth)}`;
        const remaining = attachments.filter((attachment) => attachment.id !== "third");
        const nextPrompt = removeCreationReferenceTokens(prompt, [third]);
        const nextReferences = buildCreationMentionReferences([], remaining);

        expect(nextPrompt).not.toContain(canvasResourceMentionToken(third));
        expect(nextPrompt).toContain(canvasResourceMentionToken(fifth));
        expect(selectedCreationReferences(nextPrompt, nextReferences).map((reference) => reference.attachmentId)).toEqual(["fifth"]);
        expect(displayCreationPrompt(nextPrompt, nextReferences)).toBe("删除前比较  和 @图片4");
    });

    test("替换会归一化可见标签并去除已存在的重复附件", () => {
        const attachments = [imageAttachment("source"), imageAttachment("target"), imageAttachment("third")];
        const result = replaceCreationAttachmentReference("让 @图片2 参考 @图片2。", attachments, "target", attachments[0]);
        const references = buildCreationMentionReferences([], result.attachments);
        const sourceReference = references.find((reference) => reference.attachmentId === "source")!;

        expect(result.attachments.map((attachment) => attachment.id)).toEqual(["third", "source"]);
        expect(sourceReference.label).toBe("图片2");
        expect(result.prompt).toBe(`让 ${canvasResourceMentionToken(sourceReference)} 参考 ${canvasResourceMentionToken(sourceReference)}。`);
    });

    test("目标附件不存在时拒绝替换", () => {
        expect(() => replaceCreationAttachmentReference("", [imageAttachment("first")], "missing", imageAttachment("next"))).toThrow("要替换的参考内容不存在");
    });

    test("附件引用展示文件名并保留稳定编号令牌与模型展开协议", () => {
        const named: CreationAttachment = { ...imageAttachment("liman"), name: "  李蔓.jpg  " };
        const unnamed: CreationAttachment = { ...imageAttachment("blank"), name: "   " };
        const references = buildCreationMentionReferences([], [named, unnamed]);

        expect(references[0].label).toBe("图片1");
        expect(references[0].title).toBe("李蔓.jpg");
        expect(references[0].displayLabel).toBe("李蔓.jpg");

        expect(references[1].label).toBe("图片2");
        expect(references[1].title).toBe("图片2");
        expect(references[1].displayLabel).toBe("图片2");

        const prompt = `让 ${canvasResourceMentionToken(references[0])} 与 ${canvasResourceMentionToken(references[1])} 同框`;
        expect(displayCreationPrompt(prompt, references)).toBe("让 @图片1 与 @图片2 同框");
        expect(expandCreationPrompt(prompt, references, [named, unnamed])).toContain("- @图片1：参考图片 1");
        expect(expandCreationPrompt(prompt, references, [named, unnamed])).toContain("让 @图片1 与 @图片2 同框");
    });
});
