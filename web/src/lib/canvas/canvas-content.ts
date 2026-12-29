import { canonicalize } from "json-canonicalize";
import type { CanvasProject } from "@/stores/canvas/use-canvas-store";

// These fields describe local viewing / synchronization, not an edit to the document.
export function canvasContentSnapshot(project: CanvasProject) {
    const { viewport: _viewport, updatedAt: _updatedAt, revision: _revision, remoteContentHash: _hash, ...content } = project;
    return {
        ...content,
        projectId: content.projectId || undefined,
        activeChatId: content.activeChatId || undefined,
        starterMode: content.starterMode || undefined,
        chatSessions: content.chatSessions?.length ? content.chatSessions : undefined,
        previsScenes: content.previsScenes?.length ? content.previsScenes : undefined,
        timeline: content.timeline || undefined,
    };
}

// 新连线按出现顺序追加到末尾。仅删除或尾部追加无需额外排序，中间插入则需要。
export function canvasOrderChanged(base: readonly { id: string }[], next: readonly { id: string }[]) {
    if (base === next || !base.length) return false;
    const positions = new Map(base.map(({ id }, index) => [id, index]));
    let last = -1;
    for (const { id } of next) {
        const position = positions.get(id) ?? base.length;
        if (position < last) return true;
        last = position;
    }
    return false;
}

export function sameCanvasContent(left: CanvasProject | undefined, right: CanvasProject | undefined) {
    if (left === right) return true;
    if (!left || !right) return false;
    return sameJsonValue(canvasContentSnapshot(left), canvasContentSnapshot(right));
}

function isPlainObject(value: object): value is Record<string, unknown> {
    const proto = Object.getPrototypeOf(value);
    return proto === Object.prototype || proto === null;
}

/**
 * 与 RFC 8785 json-canonicalize 等价的结构比较：忽略对象中值为 undefined 的键，
 * 数组中的 undefined 视作 null，在首个差异字段处立即短路，避免无界缓存整颗节点的序列化字符串。
 */
export function sameJsonValue(left: unknown, right: unknown): boolean {
    if (left === right) return true;
    if (left === null || right === null || typeof left !== "object" || typeof right !== "object") {
        if (typeof left === "number" && typeof right === "number" && Number.isNaN(left) && Number.isNaN(right)) return true;
        return false;
    }
    if (Array.isArray(left)) {
        if (!Array.isArray(right) || left.length !== right.length) return false;
        for (let index = 0; index < left.length; index += 1) {
            const leftItem = left[index] === undefined ? null : left[index];
            const rightItem = right[index] === undefined ? null : right[index];
            if (!sameJsonValue(leftItem, rightItem)) return false;
        }
        return true;
    }
    if (Array.isArray(right)) return false;
    if (!isPlainObject(left) || !isPlainObject(right)) {
        return canonicalize(left) === canonicalize(right);
    }
    let leftDefinedCount = 0;
    for (const key of Object.keys(left)) {
        const leftValue = left[key];
        if (leftValue === undefined) continue;
        leftDefinedCount += 1;
        if (!Object.prototype.hasOwnProperty.call(right, key)) return false;
        const rightValue = right[key];
        if (rightValue === undefined) return false;
        if (!sameJsonValue(leftValue, rightValue)) return false;
    }
    let rightDefinedCount = 0;
    for (const key of Object.keys(right)) {
        if (right[key] !== undefined) rightDefinedCount += 1;
    }
    return leftDefinedCount === rightDefinedCount;
}

type ContentSnapshot = ReturnType<typeof canvasContentSnapshot>;
const contentHashes = new WeakMap<CanvasProject["nodes"], { content: ContentSnapshot; hash: Promise<string> }>();

// Store updates are immutable. Reuse a hash across viewport/revision-only copies;
// any content field/reference change invalidates it. Weak keys bound its lifetime.
export function canvasContentHash(project: CanvasProject): Promise<string> {
    const content = canvasContentSnapshot(project);
    const cached = contentHashes.get(project.nodes);
    if (cached && sameContentReferences(cached.content, content)) return cached.hash;
    const hash = hashContent(content);
    contentHashes.set(project.nodes, { content, hash });
    void hash.catch(() => {
        if (contentHashes.get(project.nodes)?.hash === hash) contentHashes.delete(project.nodes);
    });
    return hash;
}

function sameContentReferences(a: ContentSnapshot, b: ContentSnapshot) {
    const keys = Object.keys(a) as (keyof ContentSnapshot)[];
    return keys.length === Object.keys(b).length && keys.every((key) => a[key] === b[key]);
}

async function hashContent(content: ContentSnapshot) {
    const serialized = canonicalize(content);
    // LAN HTTP deployments may lack Web Crypto. Keep an exact baseline there;
    // a lossy checksum could incorrectly discard an unsaved draft during login.
    if (!globalThis.crypto?.subtle) return `json:${serialized}`;
    const bytes = new TextEncoder().encode(serialized);
    const digest = await crypto.subtle.digest("SHA-256", bytes);
    return Array.from(new Uint8Array(digest), (value) => value.toString(16).padStart(2, "0")).join("");
}
