import { translate } from "@/i18n";
import { buildSkillMentionReferences, SKILL_RUNTIME_PROFILES } from "@/services/skill-runtime";
import { canvasResourceMentionToken, canvasSkillMentionToken, type CanvasResourceReference } from "@/lib/canvas/canvas-resource-references";
import type { Skill } from "@/services/api/skills";
import { creationAttachmentKind, type CreationAttachment, type CreationMode } from "./creation-assets";

export type CreationReference = CanvasResourceReference & {
    attachmentId?: string;
    pinned?: boolean;
};

export function creationSkillID(reference: CreationReference) {
    if (reference.kind !== "skill") return;
    return reference.skill?.skillId || (reference.id.startsWith("skill:") ? reference.id.slice(6) : undefined);
}

export function pinnedCreationSkills(references: CreationReference[] = []) {
    return references.flatMap((reference) => {
        const id = reference.pinned && creationSkillID(reference);
        return id ? [id] : [];
    });
}

export function creationHistoryReferences(references: CreationReference[]): CreationReference[] {
    return references.map((reference) => {
        const skillId = creationSkillID(reference);
        if (!skillId) return reference;
        const { id, nodeId, label, title, pinned } = reference;
        return { id, nodeId, kind: "skill", label, title, active: true, pinned, mentionToken: canvasSkillMentionToken(skillId) };
    });
}

export type CreationReferenceLimits = {
    maxImages: number;
    maxVideos: number;
    maxAudios: number;
};

export function buildCreationMentionReferences(skills: Skill[], attachments: CreationAttachment[] = [], snapshots: CreationReference[] = []) {
    const counts = { image: 0, video: 0, audio: 0, file: 0 };
    const attachmentReferences = attachments.map((attachment) => {
        const kind = creationAttachmentKind(attachment);
        return attachmentReference(attachment, counts[kind]++);
    });
    const skillReferences = buildSkillMentionReferences(skills) as CreationReference[];
    const current = [...attachmentReferences, ...skillReferences];
    const currentIDs = new Set(current.map((reference) => reference.id));
    const restored = snapshots
        .filter((reference) => reference.kind === "skill" && !currentIDs.has(reference.id))
        .map((reference) => {
            const id = creationSkillID(reference);
            return id ? { ...reference, mentionToken: canvasSkillMentionToken(id) } : reference;
        });
    return [...current, ...restored].map((reference) => ({ ...reference, active: true }));
}

export function selectedCreationReferences(prompt: string, references: CreationReference[], pinnedIDs: string[] = []) {
    return references.flatMap((reference) => {
        const id = creationSkillID(reference);
        if (id && pinnedIDs.includes(id)) return [{ ...reference, pinned: true }];
        if (!prompt.includes(canvasResourceMentionToken(reference)) && !prompt.includes(`@${reference.label}`)) return [];
        return [reference.pinned ? { ...reference, pinned: false } : reference];
    });
}

export function creationSkillIssue(prompt: string, selected: CreationReference[], pinnedIDs: string[], installed: Skill[], ready: boolean) {
    const ids = new Set(pinnedIDs);
    for (const match of prompt.matchAll(/@\[skill:([^\]]+)\]/g)) ids.add(match[1]);
    for (const reference of selected) {
        const id = creationSkillID(reference);
        if (id) ids.add(id);
    }
    if (!ids.size) return "";
    const limit = SKILL_RUNTIME_PROFILES.creation.maxSkills;
    if (ids.size > limit) return translate("create.composer.skillLimit", { limit });
    if (!ready) return "";
    if ([...ids].some((id) => !installed.some((skill) => skill.isAdded && skill.skillId === id))) return translate("create.composer.skillMissing");
    return "";
}

export function creationReferenceIssue(attachments: readonly CreationAttachment[], mode: CreationMode, maximum: number, videoLimits?: CreationReferenceLimits, teamMode = false) {
    if (!attachments.length) return "";
    const limits = {
        image: mode === "video" ? (videoLimits?.maxImages ?? 0) : mode === "audio" ? 0 : maximum,
        video: mode === "video" ? (videoLimits?.maxVideos ?? 0) : mode === "text" ? maximum : 0,
        audio: mode === "video" ? (teamMode ? 0 : (videoLimits?.maxAudios ?? 0)) : mode === "image" ? 0 : maximum,
        file: mode === "text" ? maximum : 0,
    };
    const counts = { image: 0, video: 0, audio: 0, file: 0 };
    for (const item of attachments) counts[creationAttachmentKind(item)]++;
    const issues = (["image", "video", "audio", "file"] as const).filter((kind) => counts[kind] > limits[kind]).map((kind) => `${translate(`create.composer.${kind}`)} ${counts[kind]}/${limits[kind]}`);
    if (!issues.length && attachments.length > maximum) issues.push(`${attachments.length}/${maximum}`);
    return issues.length ? `${issues.join(" · ")} — ${translate("create.page.referencesIncompatible")}` : "";
}

export function reconcileCreationAttachmentLimits(attachments: CreationAttachment[], references: CreationReference[], limits: CreationReferenceLimits) {
    const remaining = {
        image: Math.max(0, Math.floor(limits.maxImages)),
        video: Math.max(0, Math.floor(limits.maxVideos)),
        audio: Math.max(0, Math.floor(limits.maxAudios)),
    };
    const nextAttachments = attachments.filter((attachment) => {
        const kind = creationAttachmentKind(attachment);
        if (kind === "file" || remaining[kind] <= 0) return false;
        remaining[kind] -= 1;
        return true;
    });
    if (nextAttachments.length === attachments.length) return { attachments, removedReferences: [] as CreationReference[] };

    const retainedIds = new Set(nextAttachments.map((attachment) => attachment.id));
    const removedReferences = references.filter((reference) => reference.attachmentId && !retainedIds.has(reference.attachmentId));
    return { attachments: nextAttachments, removedReferences };
}

export function removeCreationReferenceTokens(value: string, references: CreationReference[]) {
    return references.reduce((current, reference) => current.split(canvasResourceMentionToken(reference)).join("").split(`@${reference.label}`).join(""), value);
}

export function replaceCreationAttachmentReference(prompt: string, attachments: CreationAttachment[], targetAttachmentId: string, replacement: CreationAttachment) {
    const targetIndex = attachments.findIndex((attachment) => attachment.id === targetAttachmentId);
    if (targetIndex < 0) throw new Error(translate("create.references.targetMissing"));
    if (replacement.id === targetAttachmentId) return { prompt, attachments };

    const currentReferences = buildCreationMentionReferences([], attachments);
    const targetReference = currentReferences.find((reference) => reference.attachmentId === targetAttachmentId);
    if (!targetReference) throw new Error(translate("create.references.mentionMissing"));

    const remainingAttachments = attachments.filter((attachment) => attachment.id !== targetAttachmentId && attachment.id !== replacement.id);
    const insertionIndex = Math.min(targetIndex, remainingAttachments.length);
    const nextAttachments = [...remainingAttachments.slice(0, insertionIndex), replacement, ...remainingAttachments.slice(insertionIndex)];
    const replacementReference = buildCreationMentionReferences([], nextAttachments).find((reference) => reference.attachmentId === replacement.id);
    if (!replacementReference) throw new Error(translate("create.references.replacementInvalid"));

    const targetToken = canvasResourceMentionToken(targetReference);
    const replacementToken = canvasResourceMentionToken(replacementReference);
    const normalizedPrompt = replaceVisibleReferenceLabel(prompt, targetReference.label, replacementToken);
    return {
        prompt: normalizedPrompt.split(targetToken).join(replacementToken),
        attachments: nextAttachments,
    };
}

export function displayCreationPrompt(prompt: string, references: CreationReference[]) {
    return references.reduce((value, reference) => value.split(canvasResourceMentionToken(reference)).join(`@${reference.label}`), prompt);
}

export function expandCreationPrompt(prompt: string, references: CreationReference[], attachments: CreationAttachment[] = []) {
    const visiblePrompt = displayCreationPrompt(prompt, references).trim();
    if (!references.length) return visiblePrompt;

    const contexts: string[] = [];
    const mediaMappings: string[] = [];
    const attachmentPositions = new Map(attachments.map((attachment, index) => [attachment.id, index + 1]));
    references.forEach((reference) => {
        if (reference.attachmentId) {
            const position = attachmentPositions.get(reference.attachmentId);
            const kindLabel = reference.kind === "video" ? "视频" : reference.kind === "audio" ? "音频" : reference.kind === "text" ? "文件" : "图片";
            mediaMappings.push(`- @${reference.label}：参考${kindLabel} ${position || 1}`);
            return;
        }
    });

    if (mediaMappings.length) contexts.push(`【资源对应关系】\n${mediaMappings.join("\n")}`);
    return [...contexts, `【创作要求】\n${visiblePrompt}`].filter(Boolean).join("\n\n");
}

function attachmentReference(attachment: CreationAttachment, index: number): CreationReference {
    const kind = creationAttachmentKind(attachment);
    const prefix = kind === "video" ? "视频" : kind === "audio" ? "音频" : kind === "file" ? "文件" : "图片";
    const label = `${prefix}${index + 1}`;
    const name = attachment.name?.trim();
    return {
        id: `upload:${attachment.id}`,
        nodeId: `upload:${attachment.id}`,
        kind: kind === "file" ? "text" : kind,
        label,
        title: name || label,
        // 保留编号 label 用于提示词展开与兼容替换，展示层优先显示附件名称。
        displayLabel: name || label,
        previewUrl: attachment.previewUrl || ("dataUrl" in attachment ? attachment.dataUrl : attachment.url),
        storageKey: attachment.storageKey,
        active: true,
        attachmentId: attachment.id,
        mentionToken: `@[attachment:${attachment.id}]`,
    };
}

function replaceVisibleReferenceLabel(value: string, label: string, replacementToken: string) {
    const escapedLabel = label.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
    return value.replace(new RegExp(`@${escapedLabel}(?=$|\\s|[,.!?;:，。！？；：、)\\]}】）])`, "gu"), replacementToken);
}
