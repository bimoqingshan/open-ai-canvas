import { useCallback, useEffect, useRef, type MutableRefObject } from "react";

import { interpolateViewport } from "@/lib/canvas/canvas-viewport";
import type { ViewportTransform } from "@/types/canvas";

export type CanvasViewportTransitionOptions = {
    /** 默认 220ms，供快捷键、双击等即时导航使用。 */
    duration?: number;
    /** 自动取景允许用户在首帧前或动画途中直接接手。 */
    interruptOnInput?: boolean;
    /** 自定义插值；缺省为位置与缩放同步的 ease-out。 */
    interpolate?: (from: ViewportTransform, to: ViewportTransform, progress: number) => ViewportTransform;
    /** 动画结束（未被打断）后回调。 */
    onComplete?: () => void;
};

export function useCanvasViewportTransition(viewportRef: MutableRefObject<ViewportTransform>, onPreview: (viewport: ViewportTransform) => void, onCommit: (viewport: ViewportTransform) => void) {
    const animationRef = useRef<{ frame: number; removeListeners?: () => void } | null>(null);

    const cancel = useCallback(() => {
        if (animationRef.current === null) return;
        cancelAnimationFrame(animationRef.current.frame);
        animationRef.current.removeListeners?.();
        animationRef.current = null;
    }, []);

    useEffect(() => cancel, [cancel]);

    const transitionTo = useCallback(
        (target: ViewportTransform, options: CanvasViewportTransitionOptions = {}) => {
            cancel();
            const from = viewportRef.current;
            const reducedMotion = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
            if (reducedMotion) {
                viewportRef.current = target;
                onPreview(target);
                onCommit(target);
                options.onComplete?.();
                return;
            }

            const startedAt = performance.now();
            const duration = options.duration ?? 220;
            const interpolate = options.interpolate ?? interpolateViewport;
            const animation: NonNullable<typeof animationRef.current> = { frame: 0 };
            const stop = () => {
                if (animationRef.current !== animation) return;
                cancel();
                onCommit(viewportRef.current);
            };
            if (options.interruptOnInput) {
                window.addEventListener("pointerdown", stop, true);
                window.addEventListener("keydown", stop, true);
                window.addEventListener("wheel", stop, { capture: true, passive: true });
                animation.removeListeners = () => {
                    window.removeEventListener("pointerdown", stop, true);
                    window.removeEventListener("keydown", stop, true);
                    window.removeEventListener("wheel", stop, true);
                };
            }
            // 新导航指令会取消上一段动画，避免快捷键、滚轮和双击争夺视口。
            const step = (now: number) => {
                const next = interpolate(from, target, (now - startedAt) / duration);
                viewportRef.current = next;
                onPreview(next);
                if (now - startedAt >= duration) {
                    animation.removeListeners?.();
                    animationRef.current = null;
                    viewportRef.current = target;
                    onPreview(target);
                    onCommit(target);
                    options.onComplete?.();
                    return;
                }
                animation.frame = requestAnimationFrame(step);
            };
            animationRef.current = animation;
            animation.frame = requestAnimationFrame(step);
            // 关闭小地图或进入编辑时停在当前帧，不能中断随后由其他入口发起的导航。
            return stop;
        },
        [cancel, onCommit, onPreview, viewportRef],
    );

    return { cancelViewportTransition: cancel, transitionViewportTo: transitionTo };
}
