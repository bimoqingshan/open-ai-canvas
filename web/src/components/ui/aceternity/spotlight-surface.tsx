import { motion, useMotionTemplate, useMotionValue, useReducedMotion, type HTMLMotionProps } from "motion/react";
import { forwardRef, useCallback, useEffect, useRef, type PointerEvent as ReactPointerEvent, type ReactNode } from "react";

import { cn } from "@/lib/utils";

type SpotlightSurfaceProps = Omit<HTMLMotionProps<"div">, "children"> & {
    children?: ReactNode;
    spotlightColor: string;
    spotlightRadius?: number;
    contentClassName?: string;
};

const viewportInvalidators = new Set<() => void>();
let viewportListening = false;

function invalidateSpotlightRects() {
    viewportInvalidators.forEach((invalidate) => invalidate());
}

function subscribeViewportInvalidation(callback: () => void) {
    viewportInvalidators.add(callback);
    if (!viewportListening && typeof window !== "undefined") {
        window.addEventListener("resize", invalidateSpotlightRects, { passive: true });
        window.addEventListener("scroll", invalidateSpotlightRects, { capture: true, passive: true });
        viewportListening = true;
    }
    return () => {
        viewportInvalidators.delete(callback);
        if (viewportListening && viewportInvalidators.size === 0 && typeof window !== "undefined") {
            window.removeEventListener("resize", invalidateSpotlightRects);
            window.removeEventListener("scroll", invalidateSpotlightRects, true);
            viewportListening = false;
        }
    };
}

// 基于 Aceternity Card Spotlight 改造：只保留中性指针高光，避免高频工具面板持续动画。
export const SpotlightSurface = forwardRef<HTMLDivElement, SpotlightSurfaceProps>(function SpotlightSurface({ children, className, contentClassName, spotlightColor, spotlightRadius = 220, onPointerEnter, onPointerLeave, onPointerMove, ...props }, ref) {
    const mouseX = useMotionValue(0);
    const mouseY = useMotionValue(0);
    const rectRef = useRef<DOMRect | null>(null);
    const unsubscribeViewportRef = useRef<(() => void) | null>(null);
    const reducedMotion = useReducedMotion();
    const maskImage = useMotionTemplate`radial-gradient(${spotlightRadius}px circle at ${mouseX}px ${mouseY}px, black, transparent 78%)`;

    const clearRect = useCallback(() => {
        rectRef.current = null;
    }, []);

    const stopViewportTracking = useCallback(() => {
        unsubscribeViewportRef.current?.();
        unsubscribeViewportRef.current = null;
        rectRef.current = null;
    }, []);

    useEffect(() => stopViewportTracking, [stopViewportTracking]);

    const updatePointer = (event: ReactPointerEvent<HTMLDivElement>, refreshRect = false) => {
        const bounds = refreshRect || !rectRef.current ? (rectRef.current = event.currentTarget.getBoundingClientRect()) : rectRef.current;
        mouseX.set(event.clientX - bounds.left);
        mouseY.set(event.clientY - bounds.top);
    };

    return (
        <motion.div
            ref={ref}
            className={cn("group/spotlight relative isolate", className)}
            onPointerEnter={(event) => {
                if (!unsubscribeViewportRef.current) {
                    unsubscribeViewportRef.current = subscribeViewportInvalidation(clearRect);
                }
                updatePointer(event, true);
                onPointerEnter?.(event);
            }}
            onPointerMove={(event) => {
                updatePointer(event);
                onPointerMove?.(event);
            }}
            onPointerLeave={(event) => {
                stopViewportTracking();
                onPointerLeave?.(event);
            }}
            {...props}
        >
            <motion.span
                aria-hidden
                className="pointer-events-none absolute -inset-px z-0 rounded-[inherit] opacity-0 transition-opacity duration-150 group-hover/spotlight:opacity-100"
                style={{ backgroundColor: spotlightColor, maskImage, WebkitMaskImage: maskImage, opacity: reducedMotion ? 0 : undefined }}
            />
            <div className={cn(contentClassName ?? "relative z-[1] flex min-h-0 flex-1 flex-col")}>{children}</div>
        </motion.div>
    );
});
