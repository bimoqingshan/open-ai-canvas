import { App, Button } from "antd";
import { useEffect, useRef, useState } from "react";
import { useLocation, useNavigate } from "react-router";

import { translate } from "@/i18n";
import { generationNoticeKind, generationNoticePromptExcerpt, generationNoticeThumbnail } from "@/lib/generation-notice";
import { workspacePath, workspaceTeamId } from "@/lib/workspace-routes";
import { ApiError } from "@/services/api/request";
import { queryGenerationTask, type GenerationTask } from "@/services/api/task-center";
import { forgetGenerationTask, staleActiveGenerationTaskIds, subscribeGenerationTaskSuccess } from "@/services/generation-completion-tracker";
import { installNotificationAudioUnlock, playGenerationSuccessSound } from "@/services/notification-sound";
import { remindHiddenTab } from "@/services/tab-attention";
import { useNotificationPreferencesStore } from "@/stores/use-notification-preferences-store";
import { useUserStore } from "@/stores/use-user-store";

import "./generation-success-notifier.css";

/** 同一批（工作台多张、画布多图）在这个窗口内合并成一条通知、一声提示音。 */
const FLUSH_DELAY_MS = 600;
/** 页面自己的轮询停止后（例如离开画布），继续低频查询仍在运行的任务。 */
const WATCH_INTERVAL_MS = 10_000;
const WATCH_STALE_MS = 12_000;
const WATCH_MAX_AGE_MS = 3 * 60 * 60 * 1000;
const WATCH_LIMIT = 8;

/**
 * 生成完成提醒：页面可见时右上角弹出带动效的通知并播放提示音；标签页在后台时先出声并在标签上计数，
 * 回到页面再补一条汇总通知。开关在「设置 → 偏好设置 → 通知」，默认开启。
 */
export function GenerationSuccessNotifier() {
    const { notification } = App.useApp();
    const navigate = useNavigate();
    const { pathname } = useLocation();
    const pathnameRef = useRef(pathname);
    pathnameRef.current = pathname;
    const userId = useUserStore((state) => state.user?.id || "");
    const taskCenterEnabled = useUserStore((state) => state.features.taskCenterEnabled);
    const taskCenterEnabledRef = useRef(taskCenterEnabled);
    taskCenterEnabledRef.current = taskCenterEnabled;

    useEffect(() => installNotificationAudioUnlock(() => useNotificationPreferencesStore.getState().generationSound), []);

    useEffect(() => {
        if (!userId) return;
        let buffer: GenerationTask[] = [];
        let awayTasks: GenerationTask[] = [];
        let flushTimer: ReturnType<typeof setTimeout> | undefined;

        const show = async (tasks: GenerationTask[], away: boolean) => {
            const first = tasks[0];
            if (!first) return;
            const canvasIds = new Set(tasks.map((task) => task.projectId || ""));
            let canvasId = "";
            let canvasTitle = "";
            if (canvasIds.size === 1 && first.projectId) {
                const { useCanvasStore } = await import("@/stores/canvas/use-canvas-store");
                const matched = useCanvasStore.getState().projects.find((project) => project.id === first.projectId);
                if (matched) {
                    canvasId = first.projectId;
                    canvasTitle = matched.title?.trim() || translate("nav.pageTitles.canvas");
                }
            }
            const current = pathnameRef.current;
            const taskCenterPath = !workspaceTeamId && taskCenterEnabledRef.current ? "/tasks" : "";
            const target = canvasId ? workspacePath(`/canvas/${encodeURIComponent(canvasId)}`) : taskCenterPath;
            const showAction = target && current !== target && (!canvasId || !current.startsWith(`${target}/`));
            const kind = generationNoticeKind(first);
            const title = tasks.length > 1 ? translate(away ? "shell.generationNotice.awayDone" : "shell.generationNotice.batchDone", { count: tasks.length }) : translate(`shell.generationNotice.done.${kind || "image"}`);
            const excerpt = tasks.length === 1 ? generationNoticePromptExcerpt(first.prompt) : "";
            const thumbnail = generationNoticeThumbnail(first);
            const key = `generation-success:${first.id}`;
            notification.open({
                key,
                className: "generation-success-notice",
                role: "status",
                duration: 6,
                icon: <GenerationSuccessMark />,
                title,
                description:
                    canvasTitle || excerpt || thumbnail ? (
                        <span className="generation-success-notice-body">
                            {thumbnail ? <NoticeThumbnail src={thumbnail} /> : null}
                            <span className="generation-success-notice-copy">
                                {canvasTitle ? <strong>{canvasTitle}</strong> : null}
                                {excerpt ? <span>{excerpt}</span> : null}
                            </span>
                        </span>
                    ) : undefined,
                actions: showAction ? (
                    <Button
                        size="small"
                        onClick={() => {
                            notification.destroy(key);
                            navigate(target);
                        }}
                    >
                        {translate(canvasId ? "shell.generationNotice.viewCanvas" : "shell.generationNotice.viewTasks")}
                    </Button>
                ) : undefined,
            });
        };

        const flush = () => {
            flushTimer = undefined;
            const tasks = buffer;
            buffer = [];
            const preferences = useNotificationPreferencesStore.getState();
            if (!tasks.length || !preferences.generationNotice) return;
            if (preferences.generationSound) playGenerationSuccessSound();
            if (remindHiddenTab(tasks.length)) {
                awayTasks.push(...tasks);
                return;
            }
            show(tasks, false);
        };

        const unsubscribe = subscribeGenerationTaskSuccess((task) => {
            if (!generationNoticeKind(task)) return;
            buffer.push(task);
            flushTimer ??= setTimeout(flush, FLUSH_DELAY_MS);
        });

        const inFlight = new Set<string>();
        const abortController = new AbortController();
        let backoffUntil = 0;
        let consecutiveServerErrors = 0;
        const pollStaleTasks = () => {
            if (abortController.signal.aborted) return;
            if (document.visibilityState === "hidden") return;
            if (!useNotificationPreferencesStore.getState().generationNotice) return;
            if (Date.now() < backoffUntil) return;
            for (const id of staleActiveGenerationTaskIds(WATCH_STALE_MS, WATCH_MAX_AGE_MS, WATCH_LIMIT)) {
                if (inFlight.has(id)) continue;
                inFlight.add(id);
                // 查询结果经 task-center 汇入完成跟踪；任务已删除时停止跟踪，5xx 时指数退避避免雪崩。
                void queryGenerationTask(id, { signal: abortController.signal })
                    .then(() => {
                        consecutiveServerErrors = 0;
                        backoffUntil = 0;
                    })
                    .catch((error) => {
                        if (error instanceof DOMException && error.name === "AbortError") return;
                        if (error instanceof ApiError && (error.status === 404 || error.reason === "not_found")) {
                            forgetGenerationTask(id);
                            return;
                        }
                        if (error instanceof ApiError && (!error.status || error.status >= 500)) {
                            consecutiveServerErrors = Math.min(consecutiveServerErrors + 1, 5);
                            backoffUntil = Date.now() + WATCH_INTERVAL_MS * 2 ** consecutiveServerErrors;
                        }
                    })
                    .finally(() => {
                        inFlight.delete(id);
                    });
            }
        };

        // 后台期间的完成先只出声和计数；回到页面时补一条通知并立即补查一次。
        const showAwayTasks = () => {
            if (document.visibilityState !== "visible") return;
            pollStaleTasks();
            if (!awayTasks.length) return;
            const tasks = awayTasks;
            awayTasks = [];
            if (useNotificationPreferencesStore.getState().generationNotice) show(tasks, true);
        };
        document.addEventListener("visibilitychange", showAwayTasks);

        const watch = window.setInterval(pollStaleTasks, WATCH_INTERVAL_MS);

        return () => {
            abortController.abort();
            unsubscribe();
            if (flushTimer) clearTimeout(flushTimer);
            window.clearInterval(watch);
            document.removeEventListener("visibilitychange", showAwayTasks);
        };
    }, [navigate, notification, userId]);

    return null;
}

function GenerationSuccessMark() {
    return (
        <span className="generation-success-mark" aria-hidden="true">
            <svg viewBox="0 0 24 24">
                <circle cx="12" cy="12" r="10" />
                <path d="M7.5 12.4l3 3 6-6.4" pathLength={1} />
            </svg>
        </span>
    );
}

function NoticeThumbnail({ src }: { src: string }) {
    const [failed, setFailed] = useState(false);
    if (failed) return null;
    return <img className="generation-success-notice-thumb" src={src} alt="" width={44} height={44} onError={() => setFailed(true)} />;
}
