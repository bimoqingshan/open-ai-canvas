import { nanoid } from "nanoid";
import type { ThinkingRequest } from "@/lib/text-thinking";
import type { CreationAttachment, CreationMode } from "./creation-assets";
import type { CreationReference } from "./creation-references";
import type { CreationSettings } from "./creation-types";

export type HomeCreationDraft = {
    prompt: string;
    mode: CreationMode;
    model: string;
    attachments: CreationAttachment[];
    references: CreationReference[];
    pinnedSkillIDs?: string[];
    settings: CreationSettings & { imageResolution: string; imageParameters: string };
    textStreaming: boolean;
    textThinking: ThinkingRequest;
};

// 路由历史只带一次性标识，提示词和参考素材留在当前标签页内存。
let pending: { id: string; scope: string; draft: HomeCreationDraft } | undefined;

export function queueHomeCreation(scope: string, draft: HomeCreationDraft) {
    const id = nanoid();
    pending = { id, scope, draft };
    return { homeCreationId: id };
}

export function takeHomeCreation(id: string, scope: string) {
    if (pending?.id !== id) return;
    const launch = pending;
    pending = undefined;
    if (launch.scope === scope) return launch.draft;
}
