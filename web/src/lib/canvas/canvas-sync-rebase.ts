import type { CanvasProject } from "@/stores/canvas/use-canvas-store";
import { mergeCanvasText } from "@/lib/canvas/canvas-plain-text-merge";

export type CanvasRichTextMerger = (before: Record<string, unknown>, remote: Record<string, unknown>, local: Record<string, unknown>) => { richText: Record<string, unknown>; content: string };

let richTextMerger: CanvasRichTextMerger | null = null;
let richTextMergerPromise: Promise<CanvasRichTextMerger> | null = null;

export function registerCanvasRichTextMerger(merger: CanvasRichTextMerger) {
    richTextMerger = merger;
}

export function isCanvasRichTextMergerLoaded() {
    return richTextMerger !== null;
}

export function ensureCanvasRichTextMergerLoaded(): Promise<CanvasRichTextMerger> {
    if (richTextMerger) return Promise.resolve(richTextMerger);
    if (!richTextMergerPromise) {
        richTextMergerPromise = import("@/lib/canvas/canvas-text-merge")
            .then((mod) => {
                richTextMerger = mod.mergeCanvasRichText;
                return mod.mergeCanvasRichText;
            })
            .catch((error) => {
                richTextMergerPromise = null;
                throw error;
            });
    }
    return richTextMergerPromise;
}

export function needsCanvasRichTextRebase(baseline: CanvasProject | undefined, remote: CanvasProject, local: CanvasProject): boolean {
    if (!baseline) return false;
    const remoteNodes = new Map(remote.nodes.map((node) => [node.id, node]));
    for (const edited of local.nodes) {
        if (!["text", "script"].includes(edited.type)) continue;
        const incoming = remoteNodes.get(edited.id);
        if (incoming?.metadata?.richText?.type === "doc" && edited.metadata?.richText?.type === "doc" && !equal(incoming.metadata.richText, edited.metadata.richText)) {
            return true;
        }
    }
    return false;
}

const equal = (a: unknown, b: unknown): boolean => {
    if (Object.is(a, b)) return typeof a !== "number" || !Number.isNaN(a);
    if (typeof a === "number" && typeof b === "number") return a === b;
    if (a === null || b === null || typeof a !== "object" || typeof b !== "object") return false;
    if (Array.isArray(a) !== Array.isArray(b)) return false;
    if (Array.isArray(a) && Array.isArray(b)) {
        if (a.length !== b.length) return false;
        for (let i = 0; i < a.length; i += 1) {
            if (!equal(a[i], b[i])) return false;
        }
        return true;
    }
    const left = a as Record<string, unknown>;
    const right = b as Record<string, unknown>;
    let leftDefined = 0;
    for (const key in left) {
        if (!Object.prototype.hasOwnProperty.call(left, key)) continue;
        const lv = left[key];
        if (lv === undefined) continue;
        leftDefined += 1;
        if (!Object.prototype.hasOwnProperty.call(right, key) || !equal(lv, right[key])) return false;
    }
    let rightDefined = 0;
    for (const key in right) {
        if (!Object.prototype.hasOwnProperty.call(right, key)) continue;
        if (right[key] !== undefined) rightDefined += 1;
    }
    return leftDefined === rightDefined;
};
const record = (value: unknown): value is Record<string, unknown> => Boolean(value && typeof value === "object" && !Array.isArray(value));
const identified = (items: unknown[]): items is { id: string }[] => items.every((item) => record(item) && typeof item.id === "string");

// Reapply authored fields to a fresh server baseline. Non-text scalar edits
// keep the current editor's value; authored text uses the common baseline below.
// Absence in an unverified cache is never interpreted as a deletion.
function rebaseValue(before: unknown, remote: unknown, local: unknown, verified: boolean): unknown {
    if (verified && equal(before, local)) return remote;
    if (verified && Object.is(before, remote)) return local;
    if (equal(remote, local)) return remote;
    if (record(remote) && record(local)) {
        const base = record(before) ? before : {};
        const result = { ...remote };
        for (const key of new Set([...Object.keys(base), ...Object.keys(local)])) {
            if (["__proto__", "constructor", "prototype"].includes(key)) throw new Error("无效的画布同步字段");
            const value = rebaseValue(base[key], remote[key], local[key], verified);
            if (value === undefined) delete result[key];
            else result[key] = value;
        }
        return result;
    }
    if (Array.isArray(remote) && Array.isArray(local) && identified(remote) && identified(local) && (before === undefined || (Array.isArray(before) && identified(before)))) {
        const base = new Map((Array.isArray(before) ? before : []).map((item) => [item.id, item]));
        const current = new Map(remote.map((item) => [item.id, item]));
        const edited = new Map(local.map((item) => [item.id, item]));
        const baseOrder = [...base.keys()].filter((id) => edited.has(id));
        const localOrder = local.map((item) => item.id).filter((id) => base.has(id));
        const order = verified && !equal(baseOrder, localOrder) ? [...edited.keys(), ...current.keys()] : [...current.keys(), ...edited.keys()];
        return [...new Set(order)].flatMap((id) => {
            const old = base.get(id);
            const incoming = current.get(id);
            const edit = edited.get(id);
            // Never resurrect a server-deleted object through a late edit.
            if (verified && old && (!incoming || !edit)) return [];
            const value = rebaseValue(old, incoming, edit, verified);
            return value === undefined ? [] : [value];
        });
    }
    if (!verified && local === undefined) return remote;
    return local;
}

export function rebaseCanvasLocalEdits(baseline: CanvasProject | undefined, remote: CanvasProject, local: CanvasProject): CanvasProject {
    const merged = { ...(rebaseValue(baseline, remote, local, Boolean(baseline)) as CanvasProject) };
    const oldNodes = new Map(baseline?.nodes.map((node) => [node.id, node]));
    const remoteNodes = new Map(remote.nodes.map((node) => [node.id, node]));
    const localNodes = new Map(local.nodes.map((node) => [node.id, node]));
    merged.nodes = merged.nodes.map((node) => {
        const old = oldNodes.get(node.id);
        const incoming = remoteNodes.get(node.id);
        if (!incoming) return node;
        const edited = localNodes.get(node.id);
        if ((baseline && Object.is(old, edited)) || Object.is(incoming, edited)) return node;
        if (baseline && edited) {
            const text = (before: unknown, other: unknown, current: unknown) => (typeof other === "string" && typeof current === "string" && (before === undefined || typeof before === "string") ? mergeCanvasText(before || "", other, current) : current);
            const metadata = { ...node.metadata };
            for (const field of ["prompt", "composerContent", ...(["text", "script", "markdown"].includes(node.type) ? ["content"] : [])] as const) {
                const key = field as "prompt" | "composerContent" | "content";
                if (typeof incoming.metadata?.[key] === "string" && typeof edited.metadata?.[key] === "string") metadata[key] = text(old?.metadata?.[key], incoming.metadata[key], edited.metadata[key]) as string;
            }
            if (metadata.generationSpec && incoming.metadata?.generationSpec && edited.metadata?.generationSpec) {
                metadata.generationSpec = { ...metadata.generationSpec, prompt: text(old?.metadata?.generationSpec?.prompt, incoming.metadata.generationSpec.prompt, edited.metadata.generationSpec.prompt) as string };
            }
            if (["text", "script"].includes(node.type) && incoming.metadata?.richText?.type === "doc" && edited.metadata?.richText?.type === "doc" && !equal(incoming.metadata.richText, edited.metadata.richText)) {
                const base = old?.metadata?.richText;
                const before = base?.type === "doc" ? base : { type: "doc", content: (old?.metadata?.content || "").split("\n").map((line) => ({ type: "paragraph", ...(line ? { content: [{ type: "text", text: line }] } : {}) })) };
                if (richTextMerger) {
                    Object.assign(metadata, richTextMerger(before, incoming.metadata.richText, edited.metadata.richText));
                } else {
                    const mergedContent = typeof metadata.content === "string" ? metadata.content : String(text(old?.metadata?.content, incoming.metadata.content, edited.metadata.content) || "");
                    metadata.content = mergedContent;
                    metadata.richText = { type: "doc", content: mergedContent.split("\n").map((line) => ({ type: "paragraph", ...(line ? { content: [{ type: "text", text: line }] } : {}) })) };
                }
            }
            node = { ...node, title: text(old?.title, incoming.title, edited.title) as string, metadata: node.metadata || Object.keys(metadata).length ? metadata : undefined };
        }
        // 同步修复会单独改写素材绑定。媒体未变时沿用服务端的修复，避免下一次保存又写回旧 ID。
        const assetId = incoming.metadata?.assetId;
        if (assetId && assetId !== node.metadata?.assetId && incoming.type === node.type && ["image", "video", "audio"].includes(node.type)) {
            const current = node.metadata;
            const sameMedia = current?.storageKey || incoming.metadata?.storageKey
                ? current?.storageKey === incoming.metadata?.storageKey
                : Boolean(current?.content) && current?.content === incoming.metadata?.content;
            if (sameMedia) node = { ...node, metadata: { ...current, assetId } };
        }
        const oldTask = old?.metadata?.taskId;
        const remoteTask = incoming.metadata?.taskId;
        const remoteTime = Date.parse(incoming.metadata?.taskUpdatedAt || "");
        const localTime = Date.parse(node.metadata?.taskUpdatedAt || "");
        if (remoteTask === oldTask && !(remoteTask && remoteTask === node.metadata?.taskId && Number.isFinite(remoteTime) && (!Number.isFinite(localTime) || remoteTime > localTime))) return node;
        // Task bindings/results follow the server; authored title, prompt and
        // geometry still survive a task replacement or newer terminal result.
        const metadata = { ...node.metadata };
        const keys = new Set([...Object.keys(metadata), ...Object.keys(incoming.metadata || {})]);
        for (const key of keys) {
            if (!key.startsWith("task") && !["status", "content", "storageKey", "assetId", "richText"].includes(key)) continue;
            const value = incoming.metadata?.[key as keyof typeof incoming.metadata];
            if (value === undefined) delete (metadata as Record<string, unknown>)[key];
            else (metadata as Record<string, unknown>)[key] = value;
        }
        return { ...node, metadata };
    });
    const ids = new Set(merged.nodes.map((node) => node.id));
    return {
        ...merged,
        id: remote.id,
        revision: remote.revision,
        updatedAt: remote.updatedAt,
        remoteContentHash: remote.remoteContentHash,
        viewport: local.viewport,
        connections: merged.connections.filter((connection) => ids.has(connection.fromNodeId) && ids.has(connection.toNodeId)),
    };
}
