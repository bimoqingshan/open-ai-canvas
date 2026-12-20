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

const assetVideoVisibilityCallbacks = new WeakMap<Element, (visible: boolean) => void>();
let sharedAssetVideoObserver: IntersectionObserver | null = null;
function getSharedAssetVideoObserver() {
    if (sharedAssetVideoObserver || typeof IntersectionObserver === "undefined") return sharedAssetVideoObserver;
    // 持续监听进出视口：离开视口后卸载 <video> 释放硬件解码器与显存，避免长列表滚动堆积。
    sharedAssetVideoObserver = new IntersectionObserver(
        (entries) => {
            for (const entry of entries) {
                assetVideoVisibilityCallbacks.get(entry.target)?.(entry.isIntersecting);
            }
        },
        { rootMargin: "240px" },
    );
    return sharedAssetVideoObserver;
}

// 限制无封面视频首帧探测并发数，避免长列表同时拉起大量硬件解码器。
const MAX_CONCURRENT_VIDEO_PROBES = 3;
let activeVideoProbes = 0;
const videoProbeWaiters: Array<() => void> = [];
function acquireVideoProbeSlot(onGrant: () => void) {
    if (activeVideoProbes < MAX_CONCURRENT_VIDEO_PROBES) {
        activeVideoProbes++;
        onGrant();
        return () => releaseVideoProbeSlot();
    }
    let cancelled = false;
    let granted = false;
    const grant = () => {
        if (cancelled) return false;
        granted = true;
        activeVideoProbes++;
        onGrant();
        return true;
    };
    const wrapped = () => {
        void grant();
    };
    videoProbeWaiters.push(wrapped);
    return () => {
        cancelled = true;
        if (granted) {
            releaseVideoProbeSlot();
            return;
        }
        const index = videoProbeWaiters.indexOf(wrapped);
        if (index >= 0) videoProbeWaiters.splice(index, 1);
    };
}
function releaseVideoProbeSlot() {
    activeVideoProbes = Math.max(0, activeVideoProbes - 1);
    while (activeVideoProbes < MAX_CONCURRENT_VIDEO_PROBES && videoProbeWaiters.length > 0) {
        const next = videoProbeWaiters.shift();
        next?.();
    }
}

function LazyAssetVideoPreview({ src, storageKey, poster, alt, className, onLoad, onError }: { src?: string; storageKey?: string; poster?: string; alt: string; className: string; onLoad?: () => void; onError?: () => void }) {
    const hostRef = useRef<HTMLDivElement>(null);
    const [visible, setVisible] = useState(() => typeof IntersectionObserver === "undefined");
    const [probeReady, setProbeReady] = useState(() => Boolean(poster));
    const [resolvedSrc, setResolvedSrc] = useState(() => (storageKey && resourceIdFromStorageKey(storageKey) ? "" : src || ""));
    const probeReleaseRef = useRef<(() => void) | null>(null);

    useEffect(() => {
        const element = hostRef.current;
        const observer = getSharedAssetVideoObserver();
        if (!element || !observer) {
            setVisible(true);
            return;
        }
        assetVideoVisibilityCallbacks.set(element, (nextVisible) => setVisible(nextVisible));
        observer.observe(element);
        return () => {
            assetVideoVisibilityCallbacks.delete(element);
            observer.unobserve(element);
        };
    }, []);

    useEffect(() => {
        if (poster) {
            setProbeReady(true);
            return;
        }
        if (!visible) {
            probeReleaseRef.current?.();
            probeReleaseRef.current = null;
            setProbeReady(false);
            return;
        }
        const release = acquireVideoProbeSlot(() => setProbeReady(true));
        probeReleaseRef.current = release;
        return () => {
            probeReleaseRef.current?.();
            probeReleaseRef.current = null;
            setProbeReady(false);
        };
    }, [visible, poster]);

    useEffect(() => {
        if (!visible || !probeReady) return;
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
    }, [visible, probeReady, storageKey, src]);

    const releaseProbe = () => {
        if (poster || !probeReleaseRef.current) return;
        const release = probeReleaseRef.current;
        probeReleaseRef.current = null;
        release();
    };

    return (
        <div ref={hostRef} className={className} aria-label={alt}>
            {!visible || !probeReady || !resolvedSrc ? (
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
                    onLoadedData={() => {
                        releaseProbe();
                        onLoad?.();
                    }}
                    onError={() => {
                        releaseProbe();
                        onError?.();
                    }}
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
