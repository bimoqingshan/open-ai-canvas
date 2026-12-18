import type { ImgHTMLAttributes, ReactNode } from "react";

import { CachedResourceImage } from "@/components/cached-resource-image";
import { effectiveCanvasImageDpr } from "@/lib/canvas/canvas-device-profile";
import { canvasMediaPreviewVariant, canvasNodeVideoPreviewReference } from "@/lib/canvas/canvas-media-preview";
import type { CanvasNodeData } from "@/types/canvas";

type CanvasVideoPreviewImageProps = Omit<ImgHTMLAttributes<HTMLImageElement>, "src"> & {
    node: CanvasNodeData;
    fallback?: ReactNode;
    loadingFallback?: ReactNode;
    eager?: boolean;
    lazy?: boolean;
    viewportScale?: number;
};

/**
 * Passive video poster image. Persisted posters are always resolved through
 * their resource storage key so remote media is served by OSS/CDN rather than
 * an obsolete platform proxy URL embedded in older canvas snapshots.
 */
export function CanvasVideoPreviewImage({ node, fallback = null, loadingFallback = fallback, eager = false, lazy = false, viewportScale, ...props }: CanvasVideoPreviewImageProps) {
    const preview = canvasNodeVideoPreviewReference(node);
    if (!preview) return <>{fallback}</>;
    const variant = viewportScale === undefined ? "original" : canvasMediaPreviewVariant(node, viewportScale, effectiveCanvasImageDpr());
    return <CachedResourceImage {...props} storageKey={preview.storageKey} src={preview.src} variant={variant} fallback={fallback} loadingFallback={loadingFallback} eager={eager} lazy={lazy} />;
}
