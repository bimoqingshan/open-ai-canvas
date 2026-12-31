import type { ExternalAssetPickerReference } from "@/lib/plugins/plugin-types";
import { resourceIdFromStorageKey } from "@/services/api/resources";
import type { BrowserMediaDownload } from "@/services/browser-download";
import type { Asset } from "@/stores/use-asset-store";

const FILE_NAME_PART_LIMIT = 80;

const MIME_EXTENSIONS: Record<string, string> = {
    "image/png": "png",
    "image/jpeg": "jpg",
    "image/jpg": "jpg",
    "image/webp": "webp",
    "image/gif": "gif",
    "image/avif": "avif",
    "image/svg+xml": "svg",
    "video/mp4": "mp4",
    "video/webm": "webm",
    "video/quicktime": "mov",
    "video/ogg": "ogv",
    "video/mpeg": "mpeg",
    "video/x-m4v": "m4v",
    "video/x-msvideo": "avi",
    "video/x-matroska": "mkv",
    "audio/mpeg": "mp3",
    "audio/mp3": "mp3",
    "audio/mp4": "m4a",
    "audio/x-m4a": "m4a",
    "audio/wav": "wav",
    "audio/x-wav": "wav",
    "audio/wave": "wav",
    "audio/vnd.wave": "wav",
    "audio/aac": "aac",
    "audio/flac": "flac",
    "audio/x-flac": "flac",
    "audio/ogg": "ogg",
    "audio/opus": "opus",
    "model/gltf-binary": "glb",
    "model/gltf+json": "gltf",
};

const KNOWN_MEDIA_EXTENSIONS = new Set([...Object.values(MIME_EXTENSIONS), "jpeg", "mpg"]);

function downloadUrl(raw?: string) {
    const url = raw?.trim();
    return url && /^(?:https?:\/\/|blob:|\.{0,2}\/|data:(?:image|video|audio|model)\/)/i.test(url) ? url : undefined;
}

export type AssetDownloadCandidate = {
    title: string;
    mediaType?: string;
    storageKey?: string;
    url?: string;
    asset?: Asset;
    external?: ExternalAssetPickerReference;
};

export type AssetBatchDownloadNotice = {
    level: "success" | "warning" | "error";
    text: string;
};

/** 从素材库条目、项目资产或外部插件条目解析浏览器原片直下参数；纯内联文本素材返回 null。 */
export function resolveAssetMediaDownload(candidate: AssetDownloadCandidate): BrowserMediaDownload | null {
    if (candidate.external) {
        const externalItem = candidate.external.item;
        const url = downloadUrl(externalItem.fileUrl);
        if (!url || externalItem.kind === "text") return null;
        return {
            url,
            fileName: buildAssetDownloadFileName({
                title: candidate.title || externalItem.title,
                kind: externalItem.kind,
                mimeType: externalItem.mimeType,
                url,
            }),
        };
    }

    const asset = candidate.asset;
    if (asset?.kind === "text" || candidate.mediaType === "text") return null;
    // 选择器里的 imageUrl 可能仅是视频海报，用资产自己的原片地址。
    const image = !asset || asset.kind === "entity" || asset.kind === "image";
    const assetKey = asset?.kind === "entity" ? asset.data.coverStorageKey : asset?.data.storageKey;
    const storageKey = [assetKey, image ? candidate.storageKey : undefined].find((key) => resourceIdFromStorageKey(key))?.trim();
    const assetUrl = asset?.kind === "image" ? asset.data.dataUrl : asset?.kind === "entity" ? undefined : asset?.data.url;
    const url = downloadUrl(assetUrl || (image ? candidate.url : undefined));
    if (!storageKey && !url) return null;

    const rawKind = asset?.kind || candidate.mediaType || "";
    const kind = rawKind === "entity" ? "image" : rawKind;
    const mimeType = asset && "mimeType" in asset.data ? asset.data.mimeType : undefined;
    const rawFileName = asset?.kind === "model" ? asset.data.fileName : undefined;

    return {
        fileName: buildAssetDownloadFileName({
            title: candidate.title || asset?.title || "",
            kind,
            mimeType,
            fileName: rawFileName,
            url,
        }),
        ...(storageKey ? { storageKey } : undefined),
        ...(url ? { url } : undefined),
    };
}

export function buildAssetDownloadFileName({ title, kind, mimeType, fileName, url }: { title?: string; kind?: string; mimeType?: string; fileName?: string; url?: string }): string {
    const extension = extensionFromMimeType(mimeType) || extensionFromFileName(fileName) || extensionFromUrl(url) || extensionFromFileName(title) || defaultExtensionForKind(kind);

    const name = (title || fileName || "").trim();
    const stem = extensionFromFileName(name) ? name.slice(0, name.lastIndexOf(".")) : name;
    const base = safeFileNamePart(stem, defaultTitleForKind(kind));
    return extension ? `${base}.${extension}` : base;
}

export function deduplicateDownloadFileNames<T extends BrowserMediaDownload>(items: T[]): T[] {
    const used = new Set<string>();
    return items.map((item) => {
        const key = item.fileName.toLowerCase();
        if (!used.has(key)) {
            used.add(key);
            return item;
        }
        const dot = item.fileName.lastIndexOf(".");
        const hasExt = dot > 0 && dot < item.fileName.length - 1;
        const stem = hasExt ? item.fileName.slice(0, dot) : item.fileName;
        const ext = hasExt ? item.fileName.slice(dot) : "";
        let index = 2;
        let candidate = `${stem} (${index})${ext}`;
        while (used.has(candidate.toLowerCase())) {
            index += 1;
            candidate = `${stem} (${index})${ext}`;
        }
        used.add(candidate.toLowerCase());
        return { ...item, fileName: candidate };
    });
}

export function formatAssetBatchDownloadNotice({ started, failures, skipped }: { started: number; failures: string[]; skipped: number }): AssetBatchDownloadNotice {
    const skippedNote = skipped ? `，跳过 ${skipped} 个不支持下载的素材` : "";
    if (!started) {
        return {
            level: "error",
            text: `下载失败：${failures[0] || "所选素材没有可下载的媒体文件"}`,
        };
    }
    if (failures.length) {
        return {
            level: "warning",
            text: `已请求下载 ${started} 个文件，${failures.length} 个失败：${failures[0]}${skippedNote}`,
        };
    }
    return {
        level: "success",
        text: `已请求浏览器下载 ${started} 个文件${skippedNote}`,
    };
}

function extensionFromMimeType(mimeType?: string): string | undefined {
    const normalized = mimeType?.split(";", 1)[0]?.trim().toLowerCase();
    return normalized ? MIME_EXTENSIONS[normalized] : undefined;
}

function extensionFromFileName(fileName?: string): string | undefined {
    const trimmed = fileName?.trim();
    if (!trimmed) return undefined;
    const raw = trimmed.match(/\.([a-z0-9]+)$/i)?.[1]?.toLowerCase();
    if (!raw || !KNOWN_MEDIA_EXTENSIONS.has(raw)) return undefined;
    if (raw === "jpeg") return "jpg";
    if (raw === "mpg") return "mpeg";
    return raw;
}

function extensionFromUrl(url?: string): string | undefined {
    const trimmed = url?.trim();
    if (!trimmed) return undefined;
    const dataMime = trimmed.match(/^data:([^;,]+)/i)?.[1];
    if (dataMime) return extensionFromMimeType(dataMime);
    const path = trimmed.split(/[?#]/, 1)[0];
    return extensionFromFileName(path);
}

function defaultExtensionForKind(kind?: string): string | undefined {
    if (kind === "video") return "mp4";
    if (kind === "audio") return "mp3";
    if (kind === "image") return "png";
    if (kind === "model") return "glb";
    return undefined;
}

function defaultTitleForKind(kind?: string): string {
    if (kind === "video") return "视频素材";
    if (kind === "audio") return "音频素材";
    if (kind === "image") return "图片素材";
    if (kind === "model") return "模型素材";
    return "素材";
}

function safeFileNamePart(value: string, fallback: string): string {
    const normalized = value
        .trim()
        .replace(/[\\/:*?"<>|\u0000-\u001f]/g, "_")
        .replace(/_+/g, "_")
        .replace(/\s+/g, " ")
        .replace(/^_+|_+$/g, "")
        .slice(0, FILE_NAME_PART_LIMIT)
        .replace(/[. ]+$/g, "");
    if (!normalized) return fallback;
    return /^(con|prn|aux|nul|com[1-9]|lpt[1-9])$/i.test(normalized) ? `_${normalized}` : normalized;
}
