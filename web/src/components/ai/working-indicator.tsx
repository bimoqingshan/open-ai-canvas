import type { CSSProperties } from "react";
import { motion, useReducedMotion } from "motion/react";

import "./working-indicator.css";

/**
 * WorkingDots: diagonal wave dot-matrix "busy" indicator.
 *
 * Form absorbed from boardui agent-thinking (wave variant) — no UI assets or
 * extra dependencies; reduced-motion renders a static frame. The grid is drawn
 * with `bg-current`, so it inherits whatever text color the caller provides
 * (canvas theme accents, CSS vars, etc.).
 */
export function WorkingDots({
    cols = 3,
    rows = 3,
    dotSize = 4,
    gap = 2,
    tickMs = 90,
    minOpacity = 0.14,
    trail: _trail = 0.32,
    className,
}: {
    cols?: number;
    rows?: number;
    dotSize?: number;
    gap?: number;
    tickMs?: number;
    minOpacity?: number;
    trail?: number;
    className?: string;
}) {
    const reducedMotion = useReducedMotion();
    const count = cols * rows;
    const cycleMs = Math.max(1, tickMs) * 8;
    return (
        <span aria-hidden className={`grid shrink-0 ${className ?? ""}`} style={{ gridTemplateColumns: `repeat(${cols}, ${dotSize}px)`, gap, "--wd-min-opacity": minOpacity } as CSSProperties}>
            {Array.from({ length: count }, (_, index) => {
                const col = index % cols;
                const row = Math.floor(index / cols);
                // Normalized diagonal position, scaled so the wave front turns
                // back before reaching the far corner (3/4 for a 3x3 grid,
                // matching the original canvas indicator pixel-for-pixel).
                const n = Math.max(cols, rows);
                const normalized = (col / Math.max(1, cols - 1) + row / Math.max(1, rows - 1)) / 2;
                const scalar = normalized * (n / (n + 1));
                return (
                    <span
                        key={index}
                        className={`rounded-[4px] bg-current${reducedMotion ? "" : " working-dot-animated"}`}
                        style={{
                            width: dotSize,
                            height: dotSize,
                            opacity: reducedMotion ? minOpacity : undefined,
                            animationDuration: reducedMotion ? undefined : `${cycleMs}ms`,
                            animationDelay: reducedMotion ? undefined : `${-(scalar * cycleMs)}ms`,
                        }}
                    />
                );
            })}
        </span>
    );
}

/**
 * WorkingGlow: busy outline rendered over a control that is still working
 * (send button, composer capsule). Only a 1px ring breathes in opacity; no
 * blurred halo, so busy states stay quiet and match the button standard in
 * docs/ui-design-system.md §3.0. Color accepts a hex value or a CSS variable.
 * Disabled under prefers-reduced-motion. Caller positions it: wrap the control
 * in a `relative` container and pass the matching border radius.
 */
export function WorkingGlow({ active, color, radius = 0, className }: { active: boolean; color: string; radius?: number | string; className?: string }) {
    const reducedMotion = useReducedMotion();
    if (!active || reducedMotion) return null;
    return (
        <motion.div
            aria-hidden
            className={className}
            style={{ position: "absolute", inset: 0, borderRadius: radius, pointerEvents: "none", boxShadow: `0 0 0 1px ${color}` }}
            animate={{ opacity: [0.2, 0.75, 0.2] }}
            transition={{ duration: 1.6, repeat: Infinity, ease: "easeInOut" }}
        />
    );
}
