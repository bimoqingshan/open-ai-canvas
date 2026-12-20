import { Button, Popover, Progress, Segmented, Spin } from "antd";
import { CheckCircle2, Clock3 } from "lucide-react";
import { QueueIcon } from "@/components/ui/ecommerce-icons";
import { useCallback, useEffect, useRef, useState } from "react";
import { parseBackendGenerationResult } from "@/services/api/generation-task";
import { listEcommerceProjectPage, projectPlan, type EcommerceProject } from "@/services/api/ecommerce";
import { resolveResourceVariantUrl } from "@/services/api/resources";
import { listGenerationTasks, type GenerationTask } from "@/services/api/task-center";

type QueueRow = { project: EcommerceProject; imageId: string; index: number; task?: GenerationTask };
const finished = (task?: GenerationTask) => task?.status === "succeeded";

function taskThumbnail(task?: GenerationTask) {
    if (!task) return "";
    try {
        const output = task.status === "succeeded" ? parseBackendGenerationResult(task)?.images?.[0] : undefined;
        if (output?.storageKey) return resolveResourceVariantUrl(output.storageKey, "thumbnail");
        if (output?.dataUrl) return output.dataUrl;
    } catch {
        /* Older task results may not contain parseable JSON. */
    }
    return task.previewUrl || "";
}

/** activeCount：当前项目正在生成的图片数，按钮角标实时显示，不必先打开面板。 */
export function EcommerceTaskQueue({ onView, activeCount = 0 }: { onView: (project: EcommerceProject, imageId: string) => void; activeCount?: number }) {
    const [open, setOpen] = useState(false);
    const [tab, setTab] = useState<"active" | "completed">("active");
    const [rows, setRows] = useState<QueueRow[]>([]);
    const [loading, setLoading] = useState(false);
    const [error, setError] = useState("");
    const mountedRef = useRef(true);
    const inFlightRef = useRef(false);
    const abortRef = useRef<AbortController | null>(null);
    useEffect(() => {
        mountedRef.current = true;
        return () => {
            mountedRef.current = false;
            abortRef.current?.abort();
        };
    }, []);
    const refresh = useCallback(async () => {
        if (inFlightRef.current) return;
        inFlightRef.current = true;
        const controller = new AbortController();
        abortRef.current = controller;
        if (open) setLoading(true);
        try {
            const [page, tasks] = await Promise.all([listEcommerceProjectPage(1, 50, controller.signal), listGenerationTasks(100, undefined, undefined, controller.signal)]);
            if (!mountedRef.current || controller.signal.aborted) return;
            const byId = new Map(tasks.map((task) => [task.id, task]));
            const next = page.projects.flatMap((project) => (projectPlan(project)?.images || []).map((image, index) => ({ project, imageId: image.id, index, task: image.taskId ? byId.get(image.taskId) : undefined })));
            setRows(next.slice(0, 100));
            setError("");
        } catch (cause) {
            if (!mountedRef.current || controller.signal.aborted) return;
            if (open) setError(cause instanceof Error ? cause.message : String(cause));
        } finally {
            inFlightRef.current = false;
            if (abortRef.current === controller) abortRef.current = null;
            if (mountedRef.current) setLoading(false);
        }
    }, [open]);
    const active = rows.filter((row) => row.task && !["succeeded", "failed", "cancelled"].includes(row.task.status));
    const badge = Math.max(activeCount, active.length);
    const hasActiveTasks = badge > 0;
    useEffect(() => {
        if (!open) return;
        void refresh();
    }, [open, refresh]);
    useEffect(() => {
        if (!open || !hasActiveTasks) return;
        const tick = () => {
            if (document.hidden) return;
            void refresh();
        };
        const onVisibilityChange = () => {
            if (!document.hidden) void refresh();
        };
        const timer = window.setInterval(tick, 5000);
        document.addEventListener("visibilitychange", onVisibilityChange);
        return () => {
            window.clearInterval(timer);
            document.removeEventListener("visibilitychange", onVisibilityChange);
        };
    }, [hasActiveTasks, open, refresh]);
    // 折叠态直接展示当前项目的 activeCount 角标，避免挂载及每次数量变动都拉取 50 个项目 + 100 条任务。
    useEffect(() => {
        if (!open) abortRef.current?.abort();
    }, [open]);
    const completed = rows.filter((row) => finished(row.task));
    const visible = tab === "active" ? active : completed;
    return (
        <Popover
            open={open}
            onOpenChange={setOpen}
            placement="bottomRight"
            trigger="click"
            overlayClassName="commerce-queue-popover"
            content={
                <div className="commerce-queue-panel">
                    <header>
                        <div>
                            <strong>队列任务</strong>
                            <span>最近 50 个项目的图片进度</span>
                        </div>
                        <Button size="small" onClick={() => void refresh()} loading={loading}>
                            刷新
                        </Button>
                    </header>
                    <Segmented
                        block
                        size="small"
                        value={tab}
                        onChange={(value) => setTab(value as "active" | "completed")}
                        options={[
                            {
                                label: (
                                    <span className="commerce-queue-tab">
                                        进行中<span className="commerce-count-badge is-neutral">{active.length}</span>
                                    </span>
                                ),
                                value: "active",
                            },
                            {
                                label: (
                                    <span className="commerce-queue-tab">
                                        已完成<span className="commerce-count-badge is-neutral">{completed.length}</span>
                                    </span>
                                ),
                                value: "completed",
                            },
                        ]}
                    />
                    <div className="commerce-queue-list" aria-live="polite">
                        {error ? (
                            <p role="alert">{error}</p>
                        ) : visible.length ? (
                            visible.map((row) => {
                                const thumb = taskThumbnail(row.task);
                                return (
                                    <div className="commerce-queue-row" key={`${row.project.id}:${row.imageId}`}>
                                        <div className="commerce-queue-thumb">{thumb ? <img src={thumb} alt="" loading="lazy" decoding="async" /> : finished(row.task) ? <CheckCircle2 size={19} /> : <Clock3 size={18} />}</div>
                                        <div className="commerce-queue-detail">
                                            <strong>
                                                {row.project.name || "电商项目"} · 第 {row.index + 1} 张
                                            </strong>
                                            <span>{finished(row.task) ? "图片生成成功" : row.task?.stage || (row.task?.status === "queued" ? "排队中" : "生成中")}</span>
                                            {!finished(row.task) ? <Progress percent={Math.max(0, Math.min(100, Math.round(row.task?.progress || 0)))} size="small" showInfo={false} /> : null}
                                        </div>
                                        <Button
                                            size="small"
                                            onClick={() => {
                                                setOpen(false);
                                                onView(row.project, row.imageId);
                                            }}
                                        >
                                            查看
                                        </Button>
                                    </div>
                                );
                            })
                        ) : (
                            <div className="commerce-queue-empty">{loading ? <Spin size="small" /> : tab === "active" ? "目前没有进行中的图片" : "暂无已完成图片"}</div>
                        )}
                    </div>
                </div>
            }
        >
            <Button className="commerce-queue-trigger" icon={<QueueIcon size={16} />} aria-label={badge ? `队列任务，${badge} 张图片生成中` : "队列任务"}>
                队列任务
                {badge ? (
                    <span key={badge} className="commerce-queue-badge" aria-hidden="true">
                        {badge > 99 ? "99+" : badge}
                    </span>
                ) : null}
            </Button>
        </Popover>
    );
}
