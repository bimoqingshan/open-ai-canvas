import { Check, CirclePlay, LockKeyhole, ShieldCheck } from "lucide-react";
import type { AgentPermissionMode } from "@/services/api/agent";

// Lightweight permission metadata split out of canvas-cloud-agent-settings.tsx so
// canvas-cloud-agent-panel-parts.tsx doesn't pull the full AntD settings view into the initial chunk.
export const permissionOptions: Array<{ value: AgentPermissionMode; label: string; short: string; description: string; icon: typeof ShieldCheck; color: string }> = [
    { value: "read_only", label: "只读", short: "只读", description: "只分析和建议", icon: LockKeyhole, color: "var(--status-loading)" },
    { value: "request_approval", label: "请求审批", short: "审批", description: "写入和生成前确认", icon: ShieldCheck, color: "var(--status-warning)" },
    { value: "auto", label: "自动执行", short: "自动", description: "自动执行画布编辑，收费媒体生成仍需确认", icon: CirclePlay, color: "var(--status-success)" },
];

export function agentPermissionLabel(mode: AgentPermissionMode) {
    return permissionOptions.find((option) => option.value === mode)?.label || "请求审批";
}

export function agentPermissionShortLabel(mode: AgentPermissionMode) {
    return permissionOptions.find((option) => option.value === mode)?.short || "审批";
}

export function agentPermissionVisual(mode: AgentPermissionMode) {
    const option = permissionOptions.find((item) => item.value === mode) || permissionOptions[0];
    return { color: option.color, soft: `color-mix(in srgb, ${option.color} 12%, transparent)`, icon: option.icon };
}

export function agentPermissionMenuItems(mode: AgentPermissionMode, onChange: (mode: AgentPermissionMode) => void) {
    return permissionOptions.map((option) => ({
        key: option.value,
        label: <span>{option.label}</span>,
        icon: mode === option.value ? <Check className="size-3.5" style={{ color: option.color }} /> : <option.icon className="size-3.5" style={{ color: option.color }} />,
        onClick: () => onChange(option.value),
    }));
}
