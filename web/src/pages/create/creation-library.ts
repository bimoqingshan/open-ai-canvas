import { translate } from "@/i18n";
import type { AssetLibraryPickerItem } from "@/components/assets/asset-library-picker-modal";
import type { CreationMode } from "@/lib/creation-mode";
import type { CreationReferenceLimits } from "./creation-references";
import { creationAttachmentFromAsset, creationAttachmentFromAudioAsset, creationAttachmentFromExternalAsset, creationAttachmentFromVideoAsset, type CreationAttachment } from "./creation-assets";

export type CreationPickerMode = CreationMode | "media";

// 个人图片和视频草稿可先选素材。首尾帧、团队与音频的专用入口仍按用途筛选。
export function creationPickerMode(mode: CreationMode, frames: boolean, teamMode = false): CreationPickerMode {
    if (frames) return "image";
    if (!teamMode && (mode === "image" || mode === "video")) return "media";
    return mode;
}

export function creationLibraryDisabledReason(mode: CreationPickerMode, kind: string | undefined, videoLimits?: CreationReferenceLimits, teamMode = false) {
    if (teamMode && mode === "text") return kind === "text" ? undefined : translate("create.library.selectTeamText");
    if (kind !== "image" && kind !== "video" && kind !== "audio") return translate("create.library.unsupportedKind");
    if (mode === "image") return kind === "image" ? undefined : translate("create.library.imageOnly");
    if (mode === "audio") return kind === "audio" ? undefined : translate("create.library.audioOnly");
    if (teamMode && kind === "audio") return "团队空间暂不支持此模式的音频参考";
    if (mode !== "video") return undefined;

    const maximum = kind === "image" ? videoLimits?.maxImages : kind === "video" ? videoLimits?.maxVideos : videoLimits?.maxAudios;
    if ((maximum || 0) > 0) return undefined;
    return kind === "video" ? translate("create.library.videoModelNoVideo") : kind === "audio" ? translate("create.library.videoModelNoAudio") : translate("create.library.videoModelNoImage");
}

export function creationPickerMediaKinds(mode: CreationPickerMode, videoLimits?: CreationReferenceLimits, teamMode = false) {
    return (["image", "video", "audio"] as const).filter((kind) => !creationLibraryDisabledReason(mode, kind, videoLimits, teamMode));
}

export function creationLibrarySelectionToAttachments(ids: string[], items: AssetLibraryPickerItem[], mode: CreationPickerMode, videoLimits?: CreationReferenceLimits, teamMode = false): CreationAttachment[] {
    const itemsById = new Map(items.map((item) => [item.id, item]));
    return ids.map((id) => {
        const item = itemsById.get(id);
        if (!item) throw new Error(translate("create.library.selectionMissing"));
        const kind = item.external?.item.kind || item.asset?.kind;
        const disabledReason = item.disabledReason || creationLibraryDisabledReason(mode, kind, videoLimits, teamMode);
        if (disabledReason) throw new Error(translate("create.library.itemDisabled", { title: item.title, reason: disabledReason }));
        if (item.external) return creationAttachmentFromExternalAsset(item.external);
        const asset = item.asset;
        if (asset?.kind === "image") return creationAttachmentFromAsset(asset);
        if (asset?.kind === "video") return creationAttachmentFromVideoAsset(asset);
        if (asset?.kind === "audio") return creationAttachmentFromAudioAsset(asset);
        throw new Error(translate("create.library.selectionMissing"));
    });
}
