import { useEffect, useRef, useState, type ImgHTMLAttributes, type ReactNode } from "react";

import { getResourceAccess, resolveResourceAccessURL, resourceIdFromStorageKey, type ResourceAccessVariant } from "@/services/api/resources";
import { getActiveUserScope } from "@/lib/user-scope";
import { resolveImageUrl } from "@/services/image-storage";
import { prepareCanvasImage } from "@/services/canvas-image-loader";

type CachedResourceImageProps = Omit<ImgHTMLAttributes<HTMLImageElement>, "src"> & {
    storageKey?: string;
    src?: string;
    fallback?: ReactNode;
    loadingFallback?: ReactNode;
    eager?: boolean;
    lazy?: boolean;
    variant?: ResourceAccessVariant;
};

const viewportObserverCallbacks = new WeakMap<Element, () => void>();
let sharedViewportObserver: IntersectionObserver | null = null;

function observeViewportEntry(element: Element, onVisible: () => void) {
    if (!sharedViewportObserver) {
        sharedViewportObserver = new IntersectionObserver(
            (entries) => {
                for (const entry of entries) {
                    if (!entry.isIntersecting) continue;
                    const callback = viewportObserverCallbacks.get(entry.target);
                    if (callback) {
                        viewportObserverCallbacks.delete(entry.target);
                        sharedViewportObserver?.unobserve(entry.target);
                        callback();
                    }
                }
            },
            { rootMargin: "240px" },
        );
    }
    viewportObserverCallbacks.set(element, onVisible);
    sharedViewportObserver.observe(element);
    return () => {
        viewportObserverCallbacks.delete(element);
        sharedViewportObserver?.unobserve(element);
    };
}

/**
 * 远程资源图片统一使用 OSS/CDN 授权地址。
 * Blob 缓存仍可用于导出、抽帧等字节处理，但不作为媒体展示 src，避免把
 * `blob:http(s)://...` 泄露到节点、素材库和浏览器媒体链路中。
 */
export function CachedResourceImage({ storageKey, src = "", fallback = null, loadingFallback = fallback, eager = false, lazy = false, variant = "original", onError, ...props }: CachedResourceImageProps) {
    const resourceId = resourceIdFromStorageKey(storageKey);
    const remoteResource = Boolean(resourceId);
    const localImageResource = Boolean(storageKey && storageKey.startsWith("image:"));
    const scope = getActiveUserScope();
    const identity = `${scope}:${variant}:${resourceId || storageKey || src}`;
    const targetRef = useRef<HTMLSpanElement>(null);
    const retryControllerRef = useRef<AbortController | null>(null);
    const [nearViewport, setNearViewport] = useState(eager || (!remoteResource && !lazy));
    const [displayed, setDisplayed] = useState<{ identity: string; src: string } | null>(null);
    const displayedRef = useRef(displayed);
    displayedRef.current = displayed;
    const [failedIdentity, setFailedIdentity] = useState("");
    const cachedSrc = displayed?.identity === identity ? displayed.src : "";

    useEffect(() => {
        if ((!remoteResource && !lazy) || eager) {
            setNearViewport(true);
            return;
        }
        const image = targetRef.current;
        if (!image || typeof IntersectionObserver === "undefined") {
            setNearViewport(true);
            return;
        }
        return observeViewportEntry(image, () => setNearViewport(true));
    }, [eager, lazy, remoteResource]);

    useEffect(() => {
        return () => {
            retryControllerRef.current?.abort();
            retryControllerRef.current = null;
        };
    }, [identity]);

    useEffect(() => {
        if ((remoteResource || lazy) && !nearViewport) return;
        const controller = new AbortController();
        let cancelled = false;
        const isCurrent = () => !cancelled && !controller.signal.aborted && getActiveUserScope() === scope;
        const load = async () => {
            let candidate = src;
            if (remoteResource && resourceId) {
                try {
                    const access = await getResourceAccess(storageKey, "display", variant);
                    candidate = resolveResourceAccessURL(access.url);
                } catch (error) {
                    if (variant !== "thumbnail") throw error;
                    const access = await getResourceAccess(storageKey, "display", "original");
                    candidate = resolveResourceAccessURL(access.url);
                }
            } else if (localImageResource && storageKey) {
                candidate = (await resolveImageUrl(storageKey, src)) || src;
            }
            if (!candidate) throw new Error("图片地址为空");
            try {
                await prepareCanvasImage(candidate, controller.signal);
            } catch (error) {
                if (controller.signal.aborted || !isCurrent() || (error instanceof DOMException && error.name === "AbortError")) return;
                if (!remoteResource || variant !== "thumbnail") {
                    if (candidate !== src && src) {
                        await prepareCanvasImage(src, controller.signal);
                        candidate = src;
                    } else {
                        throw error;
                    }
                } else {
                    const access = await getResourceAccess(storageKey, "display", "original");
                    const originalURL = resolveResourceAccessURL(access.url);
                    if (!originalURL || originalURL === candidate) throw error;
                    await prepareCanvasImage(originalURL, controller.signal);
                    candidate = originalURL;
                }
            }
            if (isCurrent()) {
                setDisplayed({ identity, src: candidate });
                setFailedIdentity("");
            }
        };
        void load().catch(() => {
            if (isCurrent() && displayedRef.current?.identity !== identity) setFailedIdentity(identity);
        });
        return () => {
            cancelled = true;
            controller.abort();
        };
    }, [identity, lazy, localImageResource, nearViewport, remoteResource, resourceId, scope, src, storageKey, variant]);

    const handleImgError = (e: React.SyntheticEvent<HTMLImageElement, Event>) => {
        if (localImageResource && storageKey && cachedSrc.startsWith("blob:")) {
            retryControllerRef.current?.abort();
            const controller = new AbortController();
            retryControllerRef.current = controller;
            void resolveImageUrl(storageKey)
                .then((url) => {
                    if (controller.signal.aborted) return;
                    if (url && url !== cachedSrc) {
                        void prepareCanvasImage(url, controller.signal)
                            .then(() => {
                                if (!controller.signal.aborted) setDisplayed({ identity, src: url });
                            })
                            .catch(() => {
                                if (!controller.signal.aborted) {
                                    setFailedIdentity(identity);
                                    onError?.(e);
                                }
                            });
                        return;
                    }
                    setFailedIdentity(identity);
                    onError?.(e);
                })
                .catch(() => {
                    if (!controller.signal.aborted) {
                        setFailedIdentity(identity);
                        onError?.(e);
                    }
                });
            return;
        }
        setFailedIdentity(identity);
        onError?.(e);
    };

    if (failedIdentity === identity && fallback) return <>{fallback}</>;
    if (!remoteResource && !lazy) return <img {...props} src={cachedSrc || undefined} onError={handleImgError} />;
    return (
        <span ref={targetRef} className="cached-resource-image-shell">
            {cachedSrc ? <img {...props} src={cachedSrc} onError={handleImgError} /> : failedIdentity === identity ? fallback : loadingFallback}
        </span>
    );
}
