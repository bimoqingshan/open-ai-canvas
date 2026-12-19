import { lazy, Suspense } from "react";

import type { ThemeAgentOrbState } from "@/themes/types";
import { useThemePack } from "@/themes/use-theme-pack";

const LazyCraneOrb = lazy(() => import("@/themes/yunhe-xianguan/marks").then((module) => ({ default: module.CraneOrb })));

export type AgentOrbState = ThemeAgentOrbState;

/** 「工作中」对应运行和排队；「完成」对应已完成；其余（待命、等审批、失败、取消）都按待命画。 */
export function agentOrbStateForAvatar(avatarState: string): AgentOrbState {
    if (avatarState === "running" || avatarState === "queued") return "work";
    if (avatarState === "completed") return "done";
    return "idle";
}

/** 助手圆球：优先使用当前皮肤主题包的形象，未定义时懒加载云鹤圆窗避免把主题包 CSS 拖入工作区外壳。 */
export function AgentOrb({ size = 60, state = "idle", className }: { size?: number; state?: AgentOrbState; color?: string; className?: string }) {
    const ThemeOrb = useThemePack()?.agentOrb;
    if (ThemeOrb) {
        return <ThemeOrb size={size} state={state} className={className} />;
    }
    return (
        <Suspense fallback={<span className={className} style={{ display: "inline-block", width: size, height: size, borderRadius: "9999px" }} aria-hidden="true" />}>
            <LazyCraneOrb size={size} state={state} className={className} />
        </Suspense>
    );
}
