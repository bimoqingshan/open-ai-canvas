import { useTranslation } from "react-i18next";
import { CloudOutlined } from "@ant-design/icons";
import { LoaderCircle, TriangleAlert } from "lucide-react";
import { useSyncProgressStore } from "@/stores/use-sync-progress-store";
import "./canvas-sync-status.css";

export function CanvasSyncStatus({ projectId, onFocusNode }: { projectId: string; onFocusNode?: (nodeId: string) => void }) {
    const { t } = useTranslation();
    const progress = useSyncProgressStore((state) => state.syncingProjects[projectId]);
    if (progress?.errorKind === "resources") {
        const nodeId = progress.missingNodeId;
        const label = progress.message || "画布缺少素材，云端保存已暂停";
        const className = "canvas-sync-status-trigger canvas-sync-status-trigger--pending size-8 shrink-0 rounded-full";
        return nodeId && onFocusNode ? (
            <button type="button" className={className} title={label} aria-label={label} onClick={() => onFocusNode(nodeId)}>
                <TriangleAlert className="size-4" />
            </button>
        ) : (
            <span role="status" className={className} title={label} aria-label={label}>
                <TriangleAlert className="size-4" />
            </span>
        );
    }
    if (progress?.phase === "error" || progress?.localPhase === "error") {
        const label = progress.phase === "error" ? progress.message || progress.localError || t("canvasPage.syncStatus.notSynced") : progress.localError || progress.message || t("canvasPage.syncStatus.notSynced");
        return (
            <span role="status" className="canvas-sync-status-trigger canvas-sync-status-trigger--error inline-flex size-8 shrink-0 items-center justify-center rounded-full" style={{ color: "var(--status-error)" }} title={label} aria-label={label}>
                <TriangleAlert className="size-4" />
            </span>
        );
    }
    const saving = progress?.phase === "pending" || progress?.phase === "saving" || progress?.phase === "uploading" || progress?.localPhase === "pending" || Boolean(progress?.errorKind);
    const tone = saving ? "pending" : progress?.phase === "done" ? "done" : "idle";
    const label = saving ? progress?.message || t("canvasPage.syncStatus.syncing") : progress?.phase === "done" ? t("canvasPage.syncStatus.synced") : t("canvasPage.syncStatus.notSynced");
    return (
        <span className={`canvas-sync-status-trigger canvas-sync-status-trigger--${tone} inline-flex size-8 shrink-0 items-center justify-center rounded-full`} role="status" aria-label={label} title={label}>
            {saving ? <LoaderCircle className="size-4 animate-spin motion-reduce:animate-none" /> : <CloudOutlined className="size-5" />}
        </span>
    );
}
