import { useEffect, useState, type VideoHTMLAttributes } from "react";
import { FileText, Image as ImageIcon, Maximize2, Music2, X } from "lucide-react";

import { CachedResourceImage } from "@/components/cached-resource-image";
import { CanvasImagePreview } from "@/components/canvas/canvas-image-preview";
import { AppModal } from "@/components/ui/product/app-modal";
import { getResourceAccess, resolveResourceAccessURL, resolveResourceUrl, resourceIdFromStorageKey } from "@/services/api/resources";
import { creationAttachmentKind, type CreationAttachment } from "./creation-assets";
import { conversationTimeFormatter } from "./creation-types";

export function CreationSignedVideo({ storageKey, src = "", ...props }: Omit<VideoHTMLAttributes<HTMLVideoElement>, "src"> & { storageKey?: string; src?: string }) {
    const resourceId = resourceIdFromStorageKey(storageKey);
    const [resolvedSrc, setResolvedSrc] = useState(resourceId ? "" : src);

    useEffect(() => {
        if (!storageKey || !resourceId) {
            setResolvedSrc(src);
            return;
        }
        let cancelled = false;
        void getResourceAccess(storageKey, "display", "playback")
            .then((access) => {
                if (!cancelled) setResolvedSrc(resolveResourceAccessURL(access.url) || src);
            })
            .catch(() => {
                if (!cancelled) setResolvedSrc(src);
            });
        return () => {
            cancelled = true;
        };
    }, [storageKey, resourceId, src]);

    const effectiveSrc = resolvedSrc || (!resourceId ? src : "");
    return <video {...props} src={effectiveSrc || undefined} />;
}

export function CreationMediaPreviewModal({ url, storageKey, type, onClose }: { url: string; storageKey?: string; type: "image" | "video"; onClose: () => void }) {
    if (type === "image") return <CanvasImagePreview storageKey={storageKey} src={url} alt="媒体预览" onClose={onClose} />;

    return (
        <AppModal flush open={Boolean(url || storageKey)} title={null} footer={null} centered destroyOnHidden width="min(1160px, calc(100vw - 32px))" onCancel={onClose} className="creation-media-preview-modal">
            {url || storageKey ? <CreationSignedVideo controls autoPlay className="creation-media-preview-video" storageKey={storageKey} src={url} /> : null}
        </AppModal>
    );
}

export function CreationAttachmentThumbnail({ item, onPreview, onRemove }: { item: CreationAttachment; onPreview: (type: "image" | "video", url: string, storageKey?: string) => void; onRemove: (id: string) => void }) {
    const kind = creationAttachmentKind(item);
    const previewable = kind === "image" || kind === "video";
    const url = (kind === "video" ? item.url : item.previewUrl) || "";
    const imageUrl = kind === "image" ? resolveResourceUrl(item.storageKey, item.previewUrl) : "";
    const previewUrl = kind === "image" ? imageUrl : url;
    const content =
        kind === "video" ? (
            <CreationSignedVideo storageKey={item.storageKey} src={item.url} poster={item.previewUrl !== item.url ? item.previewUrl : undefined} muted playsInline preload="metadata" aria-label={item.name} />
        ) : kind === "image" ? (
            <CachedResourceImage
                storageKey={item.storageKey}
                src={imageUrl}
                variant="thumbnail"
                alt={item.name}
                loading="lazy"
                decoding="async"
                fallback={
                    <span className="creation-chat-file-icon">
                        <ImageIcon />
                    </span>
                }
            />
        ) : (
            <span className="creation-chat-file-icon">
                {kind === "audio" ? <Music2 /> : <FileText />}
                <em>{item.name}</em>
            </span>
        );
    return (
        <div className="creation-reference-card-content">
            {previewable ? (
                <button type="button" className="creation-reference-card-preview" title={item.name} onClick={() => onPreview(kind === "video" ? "video" : "image", previewUrl, item.storageKey)} aria-label={`放大预览 ${item.name}`} disabled={!previewUrl}>
                    {content}
                    <span aria-hidden="true">
                        <Maximize2 />
                    </span>
                </button>
            ) : (
                <div className="creation-reference-card-preview is-file" title={item.name} aria-label={item.name}>
                    {content}
                </div>
            )}
            <button
                type="button"
                className="creation-reference-card-remove"
                onPointerDownCapture={(event) => event.stopPropagation()}
                onMouseDownCapture={(event) => event.stopPropagation()}
                onClick={(event) => {
                    event.stopPropagation();
                    onRemove(item.id);
                }}
                aria-label={`移除 ${item.name}`}
            >
                <X />
            </button>
        </div>
    );
}

export function formatMessageTime(value: string) {
    const timestamp = new Date(value).getTime();
    return Number.isFinite(timestamp) ? conversationTimeFormatter.format(timestamp) : "";
}
