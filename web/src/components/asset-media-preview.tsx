import { useEffect, useRef, useState, type ReactNode } from "react";

import { CachedResourceImage } from "@/components/cached-resource-image";
import { getResourceAccess, resolveResourceAccessURL, resourceIdFromStorageKey } from "@/services/api/resources";
import type { Asset } from "@/stores/use-asset-store";

type AssetMediaPreviewProps = {
    asset?: Asset | null;
    alt: string;
    className?: string;
    fallback?: ReactNode;
    /** 解析授权地址期间显示的内容，缺省与 fallback 相同。 */
    loadingFallback?: ReactNode;
    /** 图片或视频首帧可以显示时调用，供卡片结束加载骨架。 */
    onLoad?: () => void;
    onError?: () => void;
};

function LazyAssetVideoPreview({ src, storageKey, poster, alt, className, onLoad, onError }: { src?: string; storageKey?: string; poster?: string; alt: string; className: string; onLoad?: () => void; onError?: () => void }) {
    const hostRef = useRef<HTMLDivElement>(null);
    const [visible, setVisible] = useState(() => typeof IntersectionObserver === "undefined");
    const [resolvedSrc, setResolvedSrc] = useState(() => (storageKey && resourceIdFromStorageKey(storageKey) ? "" : src || ""));

    useEffect(() => {
        const element = hostRef.current;
        if (!element || typeof IntersectionObserver === "undefined") {
            setVisible(true);
            return;
        }
        // 持续监听进出视口：离开视口后卸载 <video> 释放硬件解码器与显存，避免长列表滚动堆积。
        const observer = new IntersectionObserver(
            (entries) => {
                setVisible(entries.some((entry) => entry.isIntersecting));
            },
            { rootMargin: "240px" },
        );
        observer.observe(element);
        return () => observer.disconnect();
    }, []);

    useEffect(() => {
        if (!visible) return;
        if (!storageKey || !resourceIdFromStorageKey(storageKey)) {
            setResolvedSrc(src || "");
            return;
        }
        let cancelled = false;
        void getResourceAccess(storageKey, "display", "playback")
            .then((access) => {
                if (!cancelled) setResolvedSrc(resolveResourceAccessURL(access.url));
            })
            .catch(() => {
                if (!cancelled) setResolvedSrc(src || "");
            });
        return () => {
            cancelled = true;
        };
    }, [visible, storageKey, src]);

    return (
        <div ref={hostRef} className={className} aria-label={alt}>
            {!visible || !resolvedSrc ? (
                poster ? (
                    <img src={poster} alt={alt} loading="lazy" decoding="async" className={className} onLoad={onLoad} />
                ) : null
            ) : (
                <video
                    src={resolvedSrc}
                    poster={poster}
                    aria-label={alt}
                    muted
                    playsInline
                    preload="metadata"
                    className={className}
                    onLoadedMetadata={(event) => {
                        const video = event.currentTarget;
                        if (poster) onLoad?.();
                        else if (video.currentTime === 0 && video.duration > 0) video.currentTime = Math.min(0.001, video.duration);
                    }}
                    onLoadedData={onLoad}
                    onError={onError}
                />
            )}
        </div>
    );
}

export function AssetMediaPreview({ asset, alt, className = "", fallback = null, loadingFallback = fallback, onLoad, onError }: AssetMediaPreviewProps) {
    if (!asset) return fallback;

    if (asset.kind === "video" && (asset.data.url || asset.data.storageKey)) {
        const poster = asset.coverUrl && asset.coverUrl !== asset.data.url ? asset.coverUrl : undefined;
        return <LazyAssetVideoPreview src={asset.data.url} storageKey={asset.data.storageKey} poster={poster} alt={alt} className={className} onLoad={onLoad} onError={onError} />;
    }

    const storageKey = asset.kind === "image" ? asset.data.storageKey : undefined;
    const imageUrl = asset.coverUrl || (asset.kind === "image" ? asset.data.dataUrl : "");
    if (!imageUrl && !storageKey) return fallback;
    return <CachedResourceImage storageKey={storageKey} src={imageUrl} variant="thumbnail" alt={alt} loading="lazy" decoding="async" className={className} fallback={fallback} loadingFallback={loadingFallback} onLoad={onLoad} onError={onError} />;
}
