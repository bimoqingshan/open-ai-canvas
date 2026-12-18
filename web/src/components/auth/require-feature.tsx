import { useEffect, useState, type ReactNode } from "react";
import { Button } from "antd";
import { useNavigate } from "react-router";

import { WorkspacePage } from "@/components/layout/workspace-page";
import { WorkspaceErrorState, WorkspaceLoadingState, WorkspaceState } from "@/components/layout/workspace-state";
import { refreshFeatureAvailability } from "@/lib/feature-availability";
import { useUserStore } from "@/stores/use-user-store";

type FeatureKey = "shortDramaEnabled" | "taskCenterEnabled" | "creditsEnabled" | "teamsEnabled" | "frontendModelsEnabled" | "pluginCenterEnabled" | "imageWorkbenchEnabled" | "videoWorkbenchEnabled" | "assetsEnabled";

const featureNames: Record<FeatureKey, string> = {
    shortDramaEnabled: "短剧创作",
    taskCenterEnabled: "任务中心",
    creditsEnabled: "积分中心",
    teamsEnabled: "团队空间",
    frontendModelsEnabled: "前台模型",
    pluginCenterEnabled: "插件中心",
    imageWorkbenchEnabled: "生图",
    videoWorkbenchEnabled: "视频",
    assetsEnabled: "资产库",
};

export function RequireFeature({ feature, children }: { feature: FeatureKey; children: ReactNode }) {
    const navigate = useNavigate();
    const user = useUserStore((state) => state.user);
    const features = useUserStore((state) => state.features);
    const [checking, setChecking] = useState(() => !useUserStore.getState().features[feature]);
    const [error, setError] = useState("");
    const [retryNonce, setRetryNonce] = useState(0);

    useEffect(() => {
        let cancelled = false;
        const alreadyEnabled = useUserStore.getState().features[feature];
        setError("");
        setChecking(!alreadyEnabled);
        refreshFeatureAvailability()
            .catch((reason) => {
                if (cancelled) return;
                // 当前特性本地已放行时，后台刷新失败不应直接卸载已挂载的工作区；仅在未放行时展示重试错误页。
                if (useUserStore.getState().features[feature]) {
                    console.warn("后台刷新功能开放状态失败，沿用当前已知状态", reason);
                    return;
                }
                setError(reason instanceof Error ? reason.message : "读取功能开放状态失败");
            })
            .finally(() => {
                if (!cancelled) setChecking(false);
            });
        return () => {
            cancelled = true;
        };
    }, [feature, retryNonce, user?.id]);

    if (checking)
        return (
            <WorkspacePage>
                <WorkspaceLoadingState label="正在确认功能状态" detail={featureNames[feature]} rows={3} />
            </WorkspacePage>
        );
    if (error)
        return (
            <WorkspacePage>
                <WorkspaceErrorState
                    title="无法确认功能状态"
                    description={error}
                    actionLabel="重试"
                    onRetry={() => {
                        setError("");
                        setChecking(true);
                        setRetryNonce((value) => value + 1);
                    }}
                />
            </WorkspacePage>
        );
    if (!features[feature]) {
        // 管理员页面返回到管理后台首页，用户页面返回到创作台
        const isAdminFeature = feature === "frontendModelsEnabled";
        const backPath = isAdminFeature ? "/admin" : "/";
        const backLabel = isAdminFeature ? "返回管理后台" : "返回创作台";

        return (
            <WorkspacePage>
                <WorkspaceState
                    kind="forbidden"
                    icon="settings"
                    title={`${featureNames[feature]}暂未开放`}
                    description="当前功能已由平台管理员关闭。"
                    action={
                        <Button type="primary" onClick={() => navigate(backPath, { replace: true })}>
                            {backLabel}
                        </Button>
                    }
                />
            </WorkspacePage>
        );
    }
    return children;
}
