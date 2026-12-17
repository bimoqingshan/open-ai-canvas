import { useEffect, useState } from "react";

const REDUCED_MOTION_QUERY = "(prefers-reduced-motion: reduce)";

function readPrefersReducedMotion() {
    if (typeof window === "undefined" || typeof window.matchMedia !== "function") return false;
    return window.matchMedia(REDUCED_MOTION_QUERY).matches;
}

/** 轻量订阅系统减动效偏好，避免仅为读取 reduced-motion 引入整套 motion/react 运行时。 */
export function usePrefersReducedMotion() {
    const [reducedMotion, setReducedMotion] = useState(readPrefersReducedMotion);

    useEffect(() => {
        if (typeof window === "undefined" || typeof window.matchMedia !== "function") return;
        const media = window.matchMedia(REDUCED_MOTION_QUERY);
        setReducedMotion(media.matches);
        const update = (event: MediaQueryListEvent) => setReducedMotion(event.matches);
        if (typeof media.addEventListener === "function") {
            media.addEventListener("change", update);
            return () => media.removeEventListener("change", update);
        }
        media.addListener(update);
        return () => media.removeListener(update);
    }, []);

    return reducedMotion;
}
