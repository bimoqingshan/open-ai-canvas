import { getMediaBlob } from "@/services/file-storage";
import { getImageBlob } from "@/services/image-storage";
import { resourceIdFromStorageKey } from "@/services/api/resources";
import { downloadBrowserMedia, startBrowserDownload } from "@/services/browser-download";
import type { Asset } from "@/stores/use-asset-store";

export type MediaAsset = Extract<Asset, { kind: "image" | "video" | "audio" | "model" }>;

const extensions: Record<string, string> = {
    "image/jpeg": "jpg",
    "image/svg+xml": "svg",
    "image/x-icon": "ico",
    "image/vnd.microsoft.icon": "ico",
    "model/gltf-binary": "glb",
    "model/gltf+json": "gltf",
};
const transferableExtensions = /\.(avif|bmp|gif|heic|heif|ico|jpe?g|png|svg|tiff?|webp|webm|mov|mp4|m4v|mkv|avi|mpe?g|ogv|wav|mp3|m4a|aac|flac|ogg|opus|glb|gltf)$/i;

function normalizedMime(mimeType: string) {
    return mimeType.split(";", 1)[0].trim().toLowerCase();
}

function nativeExtension(asset: MediaAsset, mimeType: string): string | undefined {
    if (asset.kind === "image") return extensions[mimeType] ?? mimeType.match(/^image\/([a-z0-9]+)$/)?.[1];
    if (asset.kind === "model") return extensions[mimeType] ?? asset.data.fileName.match(/\.(glb|gltf)$/i)?.[1].toLowerCase();
    if (asset.kind === "video" && mimeType === "video/mp4") return "mp4";
    if (asset.kind === "audio" && (mimeType === "audio/mpeg" || mimeType === "audio/mp3")) return "mp3";
}

function mediaFileName(asset: MediaAsset, extension: string) {
    const title = asset.title.normalize("NFC").trim().replace(transferableExtensions, "");
    const cleaned = title.replace(/[\x00-\x1f\\/:*?"<>|]/g, "_").replace(/^[. ]+|[. ]+$/g, "");
    const stem = [...cleaned].slice(0, 55).join("").trimEnd() || "asset";
    return `${/^(con|prn|aux|nul|com[1-9]|lpt[1-9])$/i.test(stem.split(".", 1)[0]) ? `_${stem}` : stem}.${extension}`;
}

function mediaUrl(asset: MediaAsset) {
    return asset.kind === "image" ? asset.data.dataUrl : asset.data.url;
}

async function readMediaBlob(asset: MediaAsset) {
    const key = asset.data.storageKey;
    const stored = key ? await (asset.kind === "image" ? getImageBlob(key) : getMediaBlob(key)) : null;
    if (stored?.size) return stored;
    const url = mediaUrl(asset);
    if (!url) throw new Error(`找不到素材文件：${asset.title}`);
    const response = await fetch(url);
    if (!response.ok) throw new Error(`读取素材失败：${asset.title}（${response.status}）`);
    const blob = await response.blob();
    if (!blob.size) throw new Error(`素材文件为空：${asset.title}`);
    return blob;
}

export async function prepareAssetMedia(asset: MediaAsset) {
    let blob = await readMediaBlob(asset);
    let mimeType = normalizedMime(blob.type);
    if (!mimeType || mimeType === "application/octet-stream") mimeType = normalizedMime(asset.data.mimeType);
    if (mimeType === "text/html" || (mimeType === "application/json" && asset.kind !== "model")) throw new Error(`素材文件响应无效：${asset.title}`);

    let extension = nativeExtension(asset, mimeType);
    if (!extension && (asset.kind === "audio" || asset.kind === "video")) {
        const { transcodeAssetMedia } = await import("@/services/asset-media-transcode");
        blob = await transcodeAssetMedia(blob, asset.kind, asset.data.durationMs);
        mimeType = blob.type;
        extension = asset.kind === "audio" ? "mp3" : "mp4";
    }
    if (!extension) throw new Error(`无法识别素材文件格式：${asset.title}`);
    if (extension === "mp3") mimeType = "audio/mpeg";
    if (extension === "glb" || extension === "gltf") mimeType = extension === "glb" ? "model/gltf-binary" : "model/gltf+json";
    return { blob, mimeType, fileName: mediaFileName(asset, extension) };
}

export async function downloadAssetMedia(asset: MediaAsset) {
    const storageKey = asset.data.storageKey;
    const extension = nativeExtension(asset, normalizedMime(asset.data.mimeType));
    if (extension && resourceIdFromStorageKey(storageKey)) {
        await downloadBrowserMedia({ storageKey, fileName: mediaFileName(asset, extension) });
        return;
    }
    const { blob, mimeType, fileName } = await prepareAssetMedia(asset);
    const url = URL.createObjectURL(blob.type === mimeType ? blob : blob.slice(0, blob.size, mimeType));
    try {
        startBrowserDownload(url, fileName);
    } finally {
        setTimeout(() => URL.revokeObjectURL(url), 10_000);
    }
}
