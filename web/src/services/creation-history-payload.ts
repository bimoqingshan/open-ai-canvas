import type { CreationConversation, CreationMessage } from "@/pages/create/creation-types";
import type { HistoryDetail } from "./api/creation-history";

const messageFields =
    "id role mode content reasoning createdAt status model resultStorageKeys error generationErrorCode generationOperation attachments references settings taskIds clientOperationId retryOf attemptGroupId generationStage generationEffectKeys errorKind mediaRecoverable syncInterrupted".split(
        " ",
    );
const referenceFields = "id name type storageKey previewStorageKey bytes width height durationMs nodeId kind label title text active sourceType assetId category mentionToken attachmentId toolId toolType toolIcon".split(" ");
const skillFields = ["id", "nodeId", "kind", "label", "title", "text", "active", "pinned", "mentionToken"];

function pick(value: Record<string, unknown>, keys: string[]) {
    return Object.fromEntries(keys.filter((key) => value[key] !== undefined).map((key) => [key, value[key]]));
}

function historyImageParameters(raw: string) {
    let options: unknown;
    try {
        options = JSON.parse(raw);
    } catch {
        throw new Error("创作历史的图片参数格式无效");
    }
    if (!options || typeof options !== "object" || Array.isArray(options)) throw new Error("创作历史的图片参数必须是对象");
    const entries = Object.entries(options);
    for (const [name, value] of entries) {
        if (!/^[A-Za-z][A-Za-z0-9_]{0,63}$/.test(name) || /^(config|apikey|secretkey|authorization|cookie|headers|baseurl|token|accesstoken|refreshtoken)$/i.test(name.replaceAll("_", ""))) throw new Error("创作历史包含不支持的图片参数");
        if (typeof value !== "string" && typeof value !== "boolean" && !Number.isFinite(value)) throw new Error("创作历史的图片参数值无效");
    }
    return entries.length ? raw : undefined;
}

// Compare the durable contract, never signed/display URLs or provider configuration snapshots.
export function historyMessagePayload(message: CreationMessage): Record<string, unknown> {
    const payload = pick(message as unknown as Record<string, unknown>, messageFields);
    if (message.attachments) payload.attachments = message.attachments.map((item) => pick(item, referenceFields));
    if (message.references) {
        payload.references = message.references.map((item) => {
            if (item.kind !== "skill") return pick(item, referenceFields);
            const reference = pick(item, skillFields);
            if (!/^skill:[a-zA-Z0-9_:-]{1,160}$/.test(item.id) || (item.pinned !== undefined && typeof item.pinned !== "boolean")) throw new Error("创作历史包含无效的技能引用");
            const token = `@[${item.id}]`;
            if (item.mentionToken !== undefined && item.mentionToken !== token) throw new Error("创作历史的技能引用与标识不一致");
            if (item.skill) reference.mentionToken = token;
            return reference;
        });
    }
    if (message.settings) {
        const settings = pick(message.settings, ["ratio", "seconds", "quality", "videoQuality", "count", "imageResolution", "videoReferenceMode"]);
        if (Object.values(settings).some((value) => typeof value !== "string")) throw new Error("创作历史的生成参数无效");
        const { imageParameters, videoReferenceMode } = message.settings;
        if (videoReferenceMode !== undefined && !["auto", "all", "frames"].includes(videoReferenceMode)) throw new Error("创作历史的视频参考模式无效");
        if (imageParameters !== undefined && imageParameters !== "") {
            if (typeof imageParameters !== "string") throw new Error("创作历史的图片参数格式无效");
            const options = historyImageParameters(imageParameters);
            if (options) settings.imageParameters = options;
        }
        payload.settings = settings;
    }
    return payload;
}

export function historyFingerprint(value: unknown): string {
    if (Array.isArray(value)) return `[${value.map(historyFingerprint).join(",")}]`;
    if (value && typeof value === "object")
        return `{${Object.entries(value)
            .filter(([, v]) => v !== undefined)
            .sort(([a], [b]) => a.localeCompare(b))
            .map(([k, v]) => `${JSON.stringify(k)}:${historyFingerprint(v)}`)
            .join(",")}}`;
    return JSON.stringify(value) ?? "null";
}

export function historyMetadata(conversation: Pick<CreationConversation, "title" | "canvasId">) {
    return { title: conversation.title, ...(conversation.canvasId ? { canvasId: conversation.canvasId } : {}) };
}

export function conversationFromHistory(detail: HistoryDetail): CreationConversation {
    return { id: detail.id, title: detail.title, updatedAt: detail.updatedAt, ...(detail.canvasId ? { canvasId: detail.canvasId } : {}), messages: detail.messages.filter((item) => !item.deleted).map((item) => item.data as CreationMessage) };
}
