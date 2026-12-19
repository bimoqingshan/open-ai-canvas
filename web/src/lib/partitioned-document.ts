import { nanoid } from "nanoid";
import type { StateStorage } from "zustand/middleware";

type Item = { id: string };
type Collection = "projects" | "assets" | "conversations";
type Part = { id: string; key: string; size: number };
type Index = { partsV1: Part[]; field: Collection; header: Record<string, unknown> };
const prefix = '{"partsV1":';
const encoded = new WeakMap<Item, string>();

export function indexOfDocument(value: string | null) {
    return value?.startsWith(prefix) ? (JSON.parse(value) as Index) : null;
}

export async function loadDocument(storage: StateStorage, name: string, raw: string | null): Promise<string | null> {
    const index = indexOfDocument(raw);
    if (!index) return raw;
    const records = await Promise.all(
        index.partsV1.map(async (part) => {
            const value = await storage.getItem(name + ":part:" + part.key);
            if (value === null) return null;
            const item = JSON.parse(value);
            if (item.id !== part.id) throw new Error("本地文档分片标识不一致");
            return item;
        }),
    );
    if (records.includes(null)) {
        // 另一标签页可能已在读取过程中提交新索引并回收了旧分片。
        const current = await storage.getItem(name);
        if (current !== raw) return loadDocument(storage, name, current);
        throw new Error("本地文档缺少分片，已停止覆盖");
    }
    const data = { [index.field]: records };
    return JSON.stringify({ ...index.header, ...(index.field === "conversations" ? data : { state: data }) });
}

export async function removeDocumentParts(storage: StateStorage, name: string, raw: string | null, keep = new Set<string>()) {
    const index = indexOfDocument(raw);
    if (!index) return;
    await Promise.all(
        index.partsV1
            .filter((part) => !keep.has(part.key))
            .map(async (part) => {
                try {
                    await storage.removeItem(name + ":part:" + part.key);
                } catch (error) {
                    console.warn("回收本地旧分片失败", error);
                }
            }),
    );
}

// 调用方持有原有的跨标签页写锁。先写不可变分片，再以一次索引替换提交整份文档。
export async function saveDocument(storage: StateStorage, name: string, raw: string | null, field: Collection, items: Item[], header: Record<string, unknown>, previous?: Item[]) {
    const old = indexOfDocument(raw);
    const prior = new Map(old?.partsV1.map((part, i) => [part.id, { part, item: previous?.[i] }]));
    const added: string[] = [];
    const parts: Part[] = [];
    let size = 0;
    try {
        for (const item of items) {
            const last = prior.get(item.id);
            if (last && last.item === item) {
                parts.push(last.part);
                size += last.part.size;
                continue;
            }
            const value = encoded.get(item) ?? JSON.stringify(item);
            encoded.set(item, value);
            size += value.length;
            if (last && !last.item && last.part.size === value.length && (await storage.getItem(name + ":part:" + last.part.key)) === value) {
                parts.push(last.part);
                continue;
            }
            const key = nanoid();
            await storage.setItem(name + ":part:" + key, value);
            added.push(key);
            parts.push({ id: item.id, key, size: value.length });
        }
        const index = JSON.stringify({ partsV1: parts, field, header } satisfies Index);
        await storage.setItem(name, index);
        await removeDocumentParts(storage, name, raw, new Set(parts.map((part) => part.key)));
        return { index, size, partSizes: new Map(parts.map((part) => [part.id, part.size])) };
    } catch (error) {
        await Promise.allSettled(added.map((key) => storage.removeItem(name + ":part:" + key)));
        throw error;
    }
}
