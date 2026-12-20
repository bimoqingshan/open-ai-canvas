import { cloneElement, Fragment, isValidElement, type ReactElement, type ReactNode } from "react";

import { cn } from "@/lib/utils";
import { AntTooltip } from "./ant-tooltip";

/**
 * Tooltip — 统一气泡提示（基于 AntTooltip 封装，不再额外引入 react-aria-components）。
 *
 * - API 保持 title / placement / delay(ms) / className / triggerClassName / children，title 为空时不渲染浮层。
 * - 启用的原生与自定义交互控件保留单一真实焦点目标，禁用或非交互内容由外层 span 承接悬停。
 */

export type TooltipPlacement = "top" | "topLeft" | "topRight" | "bottom" | "bottomLeft" | "bottomRight" | "left" | "right";

export interface TooltipProps {
    title?: ReactNode;
    placement?: TooltipPlacement;
    /** 首次悬停延迟 ms（默认 500）。 */
    delay?: number;
    className?: string;
    triggerClassName?: string;
    children: ReactNode;
}

export function Tooltip({ title, placement = "top", delay = 500, className, triggerClassName, children }: TooltipProps) {
    if (!title) return <>{children}</>;
    const child = isValidElement<{ disabled?: boolean; loading?: boolean; tabIndex?: number }>(children) ? children : null;
    const directTrigger = Boolean(
        child && child.type !== Fragment && !child.props.disabled && !child.props.loading && (typeof child.type !== "string" || ["button", "a", "input", "select", "textarea", "summary"].includes(child.type) || child.props.tabIndex !== undefined),
    );
    const triggerChild = directTrigger && child ? cloneElement(child as ReactElement<{ tabIndex?: number }>, { tabIndex: child.props.tabIndex ?? 0 }) : children;

    return (
        <AntTooltip title={title} placement={placement} mouseEnterDelay={delay / 1000} classNames={className ? { root: className } : undefined}>
            <span className={cn("inline-flex", triggerClassName)}>{triggerChild}</span>
        </AntTooltip>
    );
}
