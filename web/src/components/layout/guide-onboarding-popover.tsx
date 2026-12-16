import { ArrowRight, Compass, Play, X } from "lucide-react";
import { useCallback, useEffect, useLayoutEffect, useState } from "react";
import { createPortal } from "react-dom";
import { useLocation, useNavigate } from "react-router";

import { CANVAS_BASICS_CHAPTERS, CANVAS_BASICS_COVER_URL, CANVAS_BASICS_EPISODES, CANVAS_BASICS_ROUTE, CANVAS_BASICS_TOTAL_SECONDS, formatTutorialMinutes } from "@/lib/tutorials/canvas-basics";
import { markGuideOnboardingDismissedForSession, markGuideOnboardingMuted, shouldShowGuideOnboarding, useCanvasBasicsProgress } from "@/lib/tutorials/guide-onboarding";
import { useAppearanceStore } from "@/stores/use-appearance-store";
import { useUserStore } from "@/stores/use-user-store";
import "./guide-onboarding-popover.css";

type AnchorRect = {
    top: number;
    left: number;
    width: number;
    height: number;
    right: number;
    bottom: number;
};

const POPOVER_WIDTH = 360;
const POPOVER_HEIGHT_ESTIMATE = 350;
const SPOTLIGHT_PADDING = 5;

function readGuideAnchorRect(): AnchorRect | null {
    const target = document.querySelector<HTMLElement>('[data-onboarding-target="sidebar-guide"]');
    if (!target) return null;
    const rect = target.getBoundingClientRect();
    if (rect.width < 12 || rect.height < 12) return null;
    if (rect.right <= 0 || rect.bottom <= 0 || rect.left >= window.innerWidth || rect.top >= window.innerHeight) return null;
    return {
        top: rect.top,
        left: rect.left,
        width: rect.width,
        height: rect.height,
        right: rect.right,
        bottom: rect.bottom,
    };
}

export function GuideOnboardingPopover({ hidden = false }: { hidden?: boolean }) {
    const { pathname } = useLocation();
    const navigate = useNavigate();
    const hydrated = useUserStore((state) => state.hydrated);
    const user = useUserStore((state) => state.user);
    const brandName = useAppearanceStore((state) => state.appearance.brandName) || "LingHuaTV";
    const [sessionClosedForUser, setSessionClosedForUser] = useState<string | null>(null);
    const [anchorRect, setAnchorRect] = useState<AnchorRect | null>(null);

    const userId = user?.id;
    const { watchedIds, watchedCount, totalCount, nextUnwatchedId } = useCanvasBasicsProgress(userId);

    // 主动进入操作指引页时，仅在本次会话收起引导；看完全部 13 节后会自动永久不再弹出。
    useEffect(() => {
        if (!userId) return;
        if (pathname === CANVAS_BASICS_ROUTE || pathname.startsWith(`${CANVAS_BASICS_ROUTE}/`)) {
            markGuideOnboardingDismissedForSession(userId);
            setSessionClosedForUser(userId);
        }
    }, [pathname, userId]);

    const open = Boolean(!hidden && hydrated && userId && sessionClosedForUser !== userId && shouldShowGuideOnboarding(userId, pathname, watchedIds));

    const dismissForSession = useCallback(() => {
        if (userId) {
            markGuideOnboardingDismissedForSession(userId);
            setSessionClosedForUser(userId);
        }
    }, [userId]);

    const muteForever = useCallback(() => {
        if (userId) {
            markGuideOnboardingMuted(userId);
            setSessionClosedForUser(userId);
        }
    }, [userId]);

    const goToGuide = useCallback(() => {
        dismissForSession();
        const target = watchedCount > 0 ? `${CANVAS_BASICS_ROUTE}?ep=${encodeURIComponent(nextUnwatchedId)}` : CANVAS_BASICS_ROUTE;
        navigate(target);
    }, [dismissForSession, navigate, nextUnwatchedId, watchedCount]);

    useLayoutEffect(() => {
        if (!open) {
            setAnchorRect(null);
            return;
        }
        const update = () => setAnchorRect(readGuideAnchorRect());
        update();
        const raf = requestAnimationFrame(update);
        const timer = window.setTimeout(update, 180);
        window.addEventListener("resize", update);
        window.addEventListener("scroll", update, true);
        return () => {
            cancelAnimationFrame(raf);
            window.clearTimeout(timer);
            window.removeEventListener("resize", update);
            window.removeEventListener("scroll", update, true);
        };
    }, [open, pathname]);

    useEffect(() => {
        if (!open) return;
        const onKeyDown = (event: KeyboardEvent) => {
            if (event.key === "Escape") {
                event.preventDefault();
                dismissForSession();
            }
        };
        window.addEventListener("keydown", onKeyDown);
        return () => window.removeEventListener("keydown", onKeyDown);
    }, [open, dismissForSession]);

    if (!open || typeof document === "undefined") return null;

    const inProgress = watchedCount > 0;
    const progressPercent = totalCount > 0 ? Math.round((watchedCount / totalCount) * 100) : 0;
    const hasAnchor = Boolean(anchorRect && anchorRect.right + POPOVER_WIDTH + 28 <= window.innerWidth);
    const spotlightStyle =
        hasAnchor && anchorRect
            ? {
                  top: anchorRect.top - SPOTLIGHT_PADDING,
                  left: anchorRect.left - SPOTLIGHT_PADDING,
                  width: anchorRect.width + SPOTLIGHT_PADDING * 2,
                  height: anchorRect.height + SPOTLIGHT_PADDING * 2,
              }
            : undefined;

    const popoverTop = hasAnchor && anchorRect ? Math.min(Math.max(16, anchorRect.top + anchorRect.height / 2 - 78), Math.max(16, window.innerHeight - POPOVER_HEIGHT_ESTIMATE - 16)) : undefined;
    const popoverLeft = hasAnchor && anchorRect ? anchorRect.right + 18 : undefined;
    const arrowOffset = hasAnchor && anchorRect && popoverTop !== undefined ? Math.min(Math.max(24, anchorRect.top + anchorRect.height / 2 - popoverTop), 180) : 48;

    return createPortal(
        <div className={`guide-onboarding-layer ${hasAnchor ? "is-anchored" : "is-centered"}`} role="presentation">
            {hasAnchor && spotlightStyle ? (
                <>
                    <div className="guide-onboarding-click-blocker" onClick={dismissForSession} aria-hidden="true" />
                    <button type="button" className="guide-onboarding-spotlight" style={spotlightStyle} onClick={goToGuide} aria-label={inProgress ? "继续学习操作指引" : "前往操作指引"} />
                </>
            ) : (
                <div className="guide-onboarding-backdrop" onClick={dismissForSession} aria-hidden="true" />
            )}

            <section className="guide-onboarding-card" role="dialog" aria-modal="true" aria-labelledby="guide-onboarding-title" style={hasAnchor ? { top: popoverTop, left: popoverLeft } : undefined}>
                {hasAnchor ? <span className="guide-onboarding-arrow" style={{ top: arrowOffset }} aria-hidden="true" /> : null}

                <div className="guide-onboarding-head">
                    <span className="guide-onboarding-badge">
                        <Compass aria-hidden="true" />
                        {inProgress ? `已学 ${watchedCount} / ${totalCount} 节` : "新手引导"}
                    </span>
                    <button type="button" className="guide-onboarding-close" onClick={dismissForSession} aria-label="本次关闭引导">
                        <X aria-hidden="true" />
                    </button>
                </div>

                <h2 id="guide-onboarding-title">{inProgress ? "继续完成画布操作指引" : `欢迎来到 ${brandName}，先看操作指引`}</h2>
                <p className="guide-onboarding-desc">
                    {inProgress ? `还剩 ${totalCount - watchedCount} 节基础教程未看完，点击左侧「操作指引」接着学，看完后引导会自动关闭。` : `点击左侧「操作指引」，通过 ${CANVAS_BASICS_EPISODES.length} 节 1 分钟短视频快速上手无限画布、分镜表与图生视频。`}
                </p>

                <button type="button" className="guide-onboarding-preview" onClick={goToGuide}>
                    <img src={CANVAS_BASICS_COVER_URL} alt="" width={1280} height={720} />
                    <span className="guide-onboarding-preview-meta">
                        {CANVAS_BASICS_CHAPTERS.length} 个章节 · {CANVAS_BASICS_EPISODES.length} 集 · {formatTutorialMinutes(CANVAS_BASICS_TOTAL_SECONDS)}
                    </span>
                    <span className="guide-onboarding-preview-play" aria-hidden="true">
                        <Play />
                    </span>
                </button>

                {inProgress ? (
                    <div className="guide-onboarding-progress" aria-label={`学习进度 ${progressPercent}%`}>
                        <div className="guide-onboarding-progress-track" aria-hidden="true">
                            <span style={{ width: `${progressPercent}%` }} />
                        </div>
                        <span>{progressPercent}%</span>
                    </div>
                ) : null}

                <div className="guide-onboarding-actions">
                    <button type="button" className="guide-onboarding-mute" onClick={muteForever}>
                        不再提示
                    </button>
                    <div className="guide-onboarding-actions-right">
                        <button type="button" className="guide-onboarding-later" onClick={dismissForSession}>
                            稍后再看
                        </button>
                        <button type="button" className="guide-onboarding-cta" onClick={goToGuide}>
                            {inProgress ? "继续学习" : "去操作指引"}
                            <ArrowRight aria-hidden="true" />
                        </button>
                    </div>
                </div>
            </section>
        </div>,
        document.body,
    );
}
