import { useQuery, useQueryClient } from "@tanstack/react-query";
import { App, Button } from "antd";
import { AntTooltip as Tooltip } from "@/components/ui/base/tooltip/ant-tooltip";
import { AlertCircle, CheckCircle2, Clock3, Copy, Crosshair, Loader2, XCircle } from "lucide-react";

import { AppModal } from "@/components/ui/product/app-modal";
import { formatCredits as formatReservedCredits } from "@/constant/credits";
import { dramaKeys } from "@/lib/drama/drama-query-keys";
import { getDramaJob, recoverDramaJob, type DramaJob, type DramaJobAttempt, type DramaJobDetail, type DramaJobTask, type DramaSafeRewritePreview } from "@/services/api/drama";

import { formatCredits, MediaThumb, useResourceMediaUrl } from "../drama-shared";

export const JOB_KIND_LABEL: Record<DramaJob["kind"], string> = {
    bible: "作品圣经",
    plan: "分集规划",
    cast_image: "参考图",
    cast_extract: "补全新设定",
    script: "剧本与分镜",
    segment_prompt: "段视频提示词",
    segment_video: "段视频",
    render: "合成成片",
    compose: "手动合成成片",
};

export const JOB_STATUS_LABEL: Record<string, string> = {
    queued: "排队中",
    running: "生成中",
    succeeded: "已完成",
    failed: "失败",
    canceled: "已取消",
    cancelled: "已取消",
    rejected: "提交被拒绝",
    auto_rewrite: "输出校验未通过，已排队重写",
    keyframe_fallback: "关键帧不可用，已切回常规视频生成",
};

export function JobStatusIcon({ status }: { status: string }) {
    if (status === "running") return <Loader2 className="size-3.5 animate-spin text-[var(--workspace-accent)]" />;
    if (status === "succeeded") return <CheckCircle2 className="size-3.5 text-[var(--status-success)]" />;
    if (status === "failed" || status === "rejected") return <XCircle className="size-3.5 text-[var(--status-error)]" />;
    if (status === "canceled" || status === "cancelled") return <XCircle className="size-3.5 opacity-35" />;
    return <Clock3 className="size-3.5 opacity-50" />;
}

export function formatJobTime(value?: string) {
    if (!value) return "—";
    const date = new Date(value);
    if (Number.isNaN(date.getTime())) return "—";
    const today = new Date();
    const sameDay = date.toDateString() === today.toDateString();
    return date.toLocaleString("zh-CN", sameDay ? { hour: "2-digit", minute: "2-digit", second: "2-digit" } : { month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit" });
}

export function formatJobElapsed(start?: string, end?: string, now = Date.now()) {
    if (!start) return "—";
    const startedAt = new Date(start).getTime();
    const finishedAt = end ? new Date(end).getTime() : now;
    const ms = finishedAt - startedAt;
    if (!Number.isFinite(ms) || ms < 0) return "—";
    const seconds = Math.floor(ms / 1000);
    return seconds >= 60 ? `${Math.floor(seconds / 60)} 分 ${seconds % 60} 秒` : `${seconds} 秒`;
}

function formatActivityStage(stage?: string) {
    switch (stage) {
        case "后端接管任务":
            return "正在准备";
        case "调用生成模型":
            return "模型正在思考";
        case "作品创作中":
        case "上游生成中":
            return "正在生成";
        default:
            return stage || "处理中";
    }
}

function formatTextChars(chars?: number) {
    return chars ? `已输出约 ${chars.toLocaleString("zh-CN")} 字` : "";
}

export function formatDramaJobActivity(job: DramaJob) {
    return formatTextChars(job.textChars) || formatActivityStage(job.providerStage || job.taskStage);
}

export function formatDramaTaskActivity(task: DramaJobTask) {
    return formatTextChars(task.textChars) || formatActivityStage(task.stage);
}

function elapsed(start?: string, end?: string) {
    if (!start || !end) return "";
    const ms = new Date(end).getTime() - new Date(start).getTime();
    if (!Number.isFinite(ms) || ms < 0) return "";
    const seconds = Math.round(ms / 1000);
    return seconds >= 60 ? `${Math.floor(seconds / 60)} 分 ${seconds % 60} 秒` : `${seconds} 秒`;
}

const PARAM_LABEL: Record<string, string> = {
    size: "尺寸",
    imageResolution: "分辨率",
    quality: "质量",
    count: "张数",
    videoSeconds: "时长（秒）",
    vquality: "清晰度",
    videoGenerateAudio: "同步生成声音",
};

const recoveryActions = {
    repair_json: { reason: "上次输出的格式有误", label: "整理原输出", title: "重新整理原输出？", confirm: "确认整理", description: "整理上次输出的格式。", success: "整理请求已提交" },
    redraw_image: { reason: "参考图画幅不符", label: "用备用模型重绘", title: "重绘画幅不符的参考图？", confirm: "确认重绘", description: "按作品要求重绘一张参考图。", success: "重绘请求已提交" },
    safe_rewrite: {
        reason: "内容未通过审核，可生成一次合规修改建议",
        label: "合规润色",
        title: "生成合规润色候选？",
        confirm: "生成候选",
        description: "生成一次修改建议，按文本模型计费。预览并确认后才会重新生成媒体，届时单独计费并重新审核。",
        success: "润色请求已提交，可稍后返回作业详情查看候选",
    },
    apply_safe_rewrite: {
        reason: "请核对润色稿和原有参考素材",
        label: "采用并重新生成",
        title: "用这版润色稿重新生成？",
        confirm: "确认重新生成",
        description: "沿用原任务的参考素材和参数重新生成，媒体任务另计费，仍须通过审核。此次修改只用于本次生成，不覆盖作品原稿。",
        success: "重新生成请求已提交",
    },
};

function SafeRewritePreview({ preview }: { preview: DramaSafeRewritePreview }) {
    return (
        <section className="space-y-2 rounded-lg bg-muted p-3 text-sm" aria-label="合规润色预览">
            <strong>原提示词</strong>
            <p className="max-h-44 overflow-y-auto break-words whitespace-pre-wrap">{preview.originalPrompt}</p>
            {preview.status === "pending" && <p role="status">正在生成润色稿，暂未重新生成媒体。可关闭后再回来查看。</p>}
            {preview.candidatePrompt && (
                <>
                    <strong>润色稿</strong>
                    <p className="max-h-44 overflow-y-auto break-words whitespace-pre-wrap">{preview.candidatePrompt}</p>
                    <small className="text-muted-foreground">关闭后保留候选，原稿不变。重新生成媒体需另付费并再次审核。</small>
                </>
            )}
            {preview.error && (
                <p role="alert" className="text-destructive">
                    {preview.error}
                </p>
            )}
        </section>
    );
}

export function JobDetailModal({ projectId, job, onClose, onLocate }: { projectId: string; job?: DramaJob; onClose: () => void; onLocate: (job: DramaJob) => void }) {
    const { modal, message } = App.useApp();
    const queryClient = useQueryClient();
    const detailKey = ["drama", projectId, "job", job?.id];
    const query = useQuery({
        queryKey: detailKey,
        queryFn: ({ signal }) => getDramaJob(projectId, job!.id, signal),
        enabled: Boolean(job),
        refetchInterval: (state) => (state.state.data?.job.status === "running" || state.state.data?.job.status === "queued" || state.state.data?.safeRewrite?.status === "pending" ? 3_000 : false),
        refetchIntervalInBackground: false,
    });
    const detail = query.data;
    const current = detail?.job || job;
    const status = current?.cancelable ? "queued" : current?.status;
    const recovery = status === "failed" && !query.isError ? detail?.recovery : undefined;
    const action = recovery && recoveryActions[recovery.action];
    const chargeHint = recovery && recovery.reservedMicrocredits > 0 ? `预计冻结 ${formatReservedCredits(recovery.reservedMicrocredits)} 积分，可能再次扣除积分。` : "本次不冻结积分。";
    const confirmRecovery = () => {
        if (!current || !recovery || !action) return;
        modal.confirm({
            title: action.title,
            content: `将使用「${recovery.modelLabel}」${action.description}${chargeHint}原请求记录会保留。仅处理这条作业，已暂停的作品不会自动继续。`,
            okText: action.confirm,
            cancelText: "返回",
            centered: true,
            onOk: async () => {
                try {
                    const updated = await recoverDramaJob(projectId, current.id, recovery);
                    queryClient.setQueryData<DramaJobDetail>(detailKey, (previous) => previous && { ...previous, job: updated, recovery: undefined, safeRewrite: undefined });
                    window.dispatchEvent(new CustomEvent("wallet:updated"));
                    message.success(action.success);
                } catch (error) {
                    message.error(error instanceof Error ? error.message : "提交失败，请刷新作业详情");
                } finally {
                    void queryClient.invalidateQueries({ queryKey: detailKey });
                    void queryClient.invalidateQueries({ queryKey: dramaKeys.jobs(projectId) });
                    void queryClient.invalidateQueries({ queryKey: dramaKeys.summary(projectId) });
                    if (current.episodeId) void queryClient.invalidateQueries({ queryKey: dramaKeys.episode(projectId, current.episodeId) });
                    if (current.kind === "cast_image") void queryClient.invalidateQueries({ queryKey: dramaKeys.cast(projectId) });
                }
            },
        });
    };
    return (
        <AppModal open={Boolean(job)} onCancel={onClose} footer={null} width={760} flush title={null} centered>
            {current && status ? (
                <div className="drama-jobd">
                    <header className="drama-jobd-head">
                        <span className={`drama-jobd-status is-${status}`}>
                            <JobStatusIcon status={status} />
                            {JOB_STATUS_LABEL[status]}
                        </span>
                        <div className="min-w-0 flex-1">
                            <h3 title={current.label}>{current.label}</h3>
                            <p>
                                {JOB_KIND_LABEL[current.kind]}
                                {detail?.target ? ` · ${detail.target}` : ""}
                            </p>
                        </div>
                        {current.episodeId ? (
                            <Button
                                size="small"
                                icon={<Crosshair className="size-3.5" />}
                                onClick={() => {
                                    onLocate(current);
                                    onClose();
                                }}
                            >
                                定位到镜头
                            </Button>
                        ) : null}
                    </header>
                    <dl className="drama-jobd-facts">
                        <div>
                            <dt>加入队列</dt>
                            <dd>{formatJobTime(current.createdAt)}</dd>
                        </div>
                        <div>
                            <dt>开始</dt>
                            <dd>{formatJobTime(current.startedAt)}</dd>
                        </div>
                        <div>
                            <dt>结束</dt>
                            <dd>
                                {formatJobTime(current.finishedAt)}
                                {elapsed(current.startedAt, current.finishedAt) ? <small>用时 {elapsed(current.startedAt, current.finishedAt)}</small> : null}
                            </dd>
                        </div>
                        <div>
                            <dt>花费</dt>
                            <dd>
                                {current.costMicrocredits ? `${formatCredits(current.costMicrocredits)} 积分` : "0"}
                                <small>重试 {current.attempt} 次</small>
                            </dd>
                        </div>
                    </dl>
                    <div className="drama-jobd-body thin-scrollbar">
                        {query.isLoading ? <div className="drama-jobd-empty">正在读取请求记录…</div> : null}
                        {query.isError ? (
                            <div role="alert">
                                {query.error.message}
                                <Button type="link" onClick={() => void query.refetch()}>
                                    重新读取
                                </Button>
                            </div>
                        ) : null}
                        {detail?.safeRewrite && !query.isError && <SafeRewritePreview preview={detail.safeRewrite} />}
                        {recovery && action ? (
                            <div className="flex flex-wrap items-center gap-3 rounded-lg bg-muted p-3">
                                <div className="min-w-0 flex-1 text-sm">
                                    <strong>{action.reason}</strong>
                                    <p className="mt-1 text-xs break-words text-muted-foreground">
                                        使用「{recovery.modelLabel}」处理。{chargeHint}
                                    </p>
                                </div>
                                <Button disabled={query.isFetching} onClick={confirmRecovery}>
                                    {action.label}
                                </Button>
                            </div>
                        ) : null}
                        {detail && !detail.attempts.length ? <div className="drama-jobd-empty">{status === "queued" ? "还没有提交过请求，正在排队。" : "没有请求记录。"}</div> : null}
                        {detail?.attempts.map((attempt, index) => (
                            <AttemptCard key={`${attempt.taskId || "rejected"}-${attempt.at}`} attempt={attempt} index={detail.attempts.length - index} latest={index === 0} />
                        ))}
                    </div>
                </div>
            ) : null}
        </AppModal>
    );
}

function AttemptCard({ attempt, index, latest }: { attempt: DramaJobAttempt; index: number; latest: boolean }) {
    const { message } = App.useApp();
    const task = attempt.task;
    const copy = (text: string) =>
        void navigator.clipboard.writeText(text).then(
            () => message.success("已复制"),
            () => message.error("复制失败"),
        );
    return (
        <article className={`drama-jobd-attempt ${latest ? "is-latest" : ""}`}>
            <header>
                <span className="drama-jobd-attempt-index">第 {index} 次</span>
                <JobStatusIcon status={attempt.status} />
                <strong>{JOB_STATUS_LABEL[attempt.status] || attempt.status}</strong>
                {task && attempt.status !== "succeeded" ? <span className="drama-jobd-muted">{formatDramaTaskActivity(task)}</span> : null}
                <span className="ml-auto drama-jobd-muted">
                    {formatJobTime(task?.createdAt || attempt.at)}
                    {elapsed(task?.startedAt, task?.completedAt) ? ` · ${elapsed(task?.startedAt, task?.completedAt)}` : ""}
                </span>
            </header>
            <dl className="drama-jobd-grid">
                <div>
                    <dt>模型</dt>
                    <dd title={task?.model}>{task?.modelLabel || "—"}</dd>
                </div>
                <div>
                    <dt>积分</dt>
                    <dd>{attempt.costMicrocredits ? formatCredits(attempt.costMicrocredits) : "0"}</dd>
                </div>
                {task
                    ? Object.entries(task.params).map(([key, value]) => (
                          <div key={key}>
                              <dt>{PARAM_LABEL[key] || key}</dt>
                              <dd title={value}>{value}</dd>
                          </div>
                      ))
                    : null}
            </dl>
            {attempt.error ? (
                <div className="drama-jobd-error">
                    <AlertCircle className="size-4 shrink-0" />
                    <p>{attempt.error}</p>
                    <Tooltip title="复制错误信息">
                        <Button size="small" type="text" icon={<Copy className="size-3.5" />} aria-label="复制错误信息" onClick={() => copy(attempt.error!)} />
                    </Tooltip>
                </div>
            ) : null}
            {task?.prompt ? (
                <details className="drama-disclosure">
                    <summary>
                        提示词<span className="drama-jobd-muted">{task.prompt.length} 字</span>
                        <Button
                            size="small"
                            type="text"
                            className="!ml-auto"
                            icon={<Copy className="size-3.5" />}
                            aria-label="复制提示词"
                            onClick={(event) => {
                                event.preventDefault();
                                copy(task.prompt);
                            }}
                        />
                    </summary>
                    <pre className="drama-jobd-pre thin-scrollbar">{task.prompt}</pre>
                </details>
            ) : null}
            {task ? <AttemptResult task={task} /> : null}
        </article>
    );
}

function AttemptResult({ task }: { task: DramaJobTask }) {
    const ids = task.resourceIds || [];
    if (task.resultText) {
        return (
            <details className="drama-disclosure">
                <summary>
                    返回结果<span className="drama-jobd-muted">{task.resultText.length} 字</span>
                </summary>
                <pre className="drama-jobd-pre thin-scrollbar">{task.resultText}</pre>
            </details>
        );
    }
    if (!ids.length) return task.mediaStage ? <p className="drama-jobd-muted">结果保存阶段：{task.mediaStage}</p> : null;
    return (
        <div className="drama-jobd-results">
            {ids.map((id) =>
                task.resultMode === "video" ? (
                    <ResultVideo key={id} id={id} />
                ) : (
                    <div key={id} className="drama-jobd-thumb">
                        <MediaThumb resourceId={id} alt="生成结果" />
                    </div>
                ),
            )}
        </div>
    );
}

function ResultVideo({ id }: { id: string }) {
    const url = useResourceMediaUrl(id, "playback");
    return <div className="drama-jobd-thumb is-video">{url ? <video src={url} controls playsInline preload="metadata" /> : null}</div>;
}
