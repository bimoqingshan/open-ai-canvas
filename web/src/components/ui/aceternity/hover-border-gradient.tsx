import { type ComponentPropsWithoutRef, type CSSProperties, type ElementType, type ReactNode } from "react";

import { cn } from "@/lib/utils";
import "./hover-border-gradient.css";

type HoverBorderGradientProps<T extends ElementType = "button"> = {
    as?: T;
    containerClassName?: string;
    className?: string;
    duration?: number;
    clockwise?: boolean;
    children?: ReactNode;
} & Omit<ComponentPropsWithoutRef<T>, "as" | "children">;

// Aceternity Hover Border Gradient：中性墨色描边，使用纯 CSS transform 合成动画避免定时 setState 与模糊重绘。
export function HoverBorderGradient<T extends ElementType = "button">({ children, containerClassName, className, as, duration = 2.2, clockwise = true, ...props }: HoverBorderGradientProps<T>) {
    const Tag = (as || "button") as any;
    const style = {
        "--hbg-duration": `${Math.max(0.4, duration)}s`,
        "--hbg-direction": clockwise ? "normal" : "reverse",
        ...(props as { style?: CSSProperties }).style,
    } as CSSProperties;

    return (
        <Tag {...(props as any)} style={style} className={cn("hover-border-gradient group relative flex h-min w-full content-center items-center overflow-hidden bg-[var(--user-surface)] p-px transition-colors duration-[250ms]", containerClassName)}>
            <div className={cn("relative z-10 w-full rounded-[inherit]", className)}>{children}</div>
            <div aria-hidden className="hover-border-gradient-ring pointer-events-none absolute inset-0 z-0 overflow-hidden rounded-[inherit]" />
            <div aria-hidden className="pointer-events-none absolute inset-px z-[1] rounded-[inherit] bg-[var(--user-surface)]" />
        </Tag>
    );
}
