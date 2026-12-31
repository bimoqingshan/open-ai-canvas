import { useState } from "react";
import { translate } from "@/i18n";
import { videoReferenceOperation } from "@/lib/canvas/canvas-video-reference-mode";
import { modelCompatibilityError, resolveVideoOperationForModel, type ModelRequirements } from "@/lib/model-selection";
import type { AiConfig } from "@/stores/use-config-store";
import { creationAttachmentKind, type CreationAttachment, type CreationMode } from "./creation-assets";

export type FrameSlot = "first" | "last";
export type CreationVideoMode = "auto" | "all" | "frames";
export type FrameSelection = { mode: CreationVideoMode; first?: string; last?: string };

// 空槽接收普通拖入的图片。删掉首帧时保留尾帧身份。
export function assignVideoFrames(selection: FrameSelection, attachments: CreationAttachment[]) {
    const images = attachments.filter((item) => creationAttachmentKind(item) === "image");
    const first = images.find((item) => item.id === selection.first);
    const last = images.find((item) => item.id === selection.last);
    const free = images.filter((item) => item !== first && item !== last);
    return { first: first || free.shift(), last: last || free.shift() };
}

export function useCreationFrames(mode: CreationMode, attachments: CreationAttachment[], initial: FrameSelection = { mode: "auto" }) {
    const [selection, setSelection] = useState(initial);
    const [picker, setPicker] = useState<FrameSlot>();
    const active = mode === "video" && selection.mode === "frames";
    const { first, last } = assignVideoFrames(selection, attachments);
    if (active && (selection.first !== first?.id || selection.last !== last?.id)) {
        setSelection({ mode: "frames", first: first?.id, last: last?.id });
    }
    const ordered = active && first && last && attachments.length === 2 && attachments[0] !== first ? [first, last] : attachments;
    const assign = (slot: FrameSlot, attachment: CreationAttachment) => {
        const other = slot === "first" ? last : first;
        if (other && (attachment.id === other.id || (attachment.storageKey && attachment.storageKey === other.storageKey))) throw new Error(translate("create.composer.sameFrame"));
        setSelection({ mode: "frames", first: first?.id, last: last?.id, [slot]: attachment.id });
    };
    return { active, selection, setSelection, picker, setPicker, assign, first, last, ordered };
}

export function creationVideoRequirements(mode: CreationVideoMode, attachments: CreationAttachment[], hasPrompt: boolean): ModelRequirements {
    const imageCount = attachments.filter((item) => creationAttachmentKind(item) === "image").length;
    const videoCount = attachments.filter((item) => creationAttachmentKind(item) === "video").length;
    const audioCount = attachments.filter((item) => creationAttachmentKind(item) === "audio").length;
    const hasVisual = imageCount + videoCount > 0;
    return {
        capability: "video",
        input: { textCount: hasPrompt ? 1 : 0, imageCount, referenceImageCount: mode === "frames" ? 0 : imageCount, videoCount, audioCount, characterCount: 0 },
        videoOperation: mode === "auto" || (mode === "all" && !hasVisual && !audioCount) ? undefined : videoReferenceOperation(mode, hasVisual),
        videoReferenceFallback: mode === "auto",
    };
}

export function creationVideoIssue(config: AiConfig, model: string, requirements: ModelRequirements, frames: ReturnType<typeof useCreationFrames>) {
    if (requirements.capability !== "video") return "";
    if (frames.selection.mode === "auto") {
        // 图片数量可能未超限，但三张以上需要支持全能参考，不能再回退成首尾帧。
        if (!frames.ordered.length) return "";
        return modelCompatibilityError(config, model, { capability: "video", input: requirements.input, videoReferenceFallback: true });
    }
    if (frames.active) {
        if (frames.ordered.length > 2 || frames.ordered.some((item) => creationAttachmentKind(item) !== "image")) return translate("create.composer.framesOnly");
        if (!frames.first) return translate("create.composer.needFirstFrame");
        if (frames.last && frames.first.storageKey && frames.first.storageKey === frames.last.storageKey) return translate("create.composer.sameFrame");
    }
    return modelCompatibilityError(config, model, requirements);
}

export function creationVideoMetadata(config: AiConfig, model: string, requirements: ModelRequirements, attachments: CreationAttachment[]) {
    const operation = resolveVideoOperationForModel(config, model, requirements.input!, requirements.videoOperation, requirements.videoReferenceFallback);
    if (requirements.videoOperation !== "image_to_video") return { videoEditOperation: operation };
    return { videoEditOperation: operation, videoStartFrameNodeId: attachments[0].id, videoEndFrameNodeId: attachments[1]?.id };
}
