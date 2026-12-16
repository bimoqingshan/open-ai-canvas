import { ArrowRight, Compass, Play, X } from "lucide-react";
import { useCallback, useEffect, useLayoutEffect, useState } from "react";
import { createPortal } from "react-dom";
import { useLocation, useNavigate } from "react-router";

import { CANVAS_BASICS_CHAPTERS, CANVAS_BASICS_COVER_URL, CANVAS_BASICS_EPISODES, CANVAS_BASICS_ROUTE, CANVAS_BASICS_TOTAL_SECONDS, formatTutorialMinutes } from "@/lib/tutorials/canvas-basics";
import { computeGuidePopoverLayout, GUIDE_VIEWPORT_EDGE_MARGIN, markGuideOnboardingDismissedForSession, markGuideOnboardingMuted, shouldShowGuideOnboarding, useCanvasBasicsProgress, type GuideAnchorRect } from "@/lib/tutorials/guide-onboarding";
import { useAppearanceStore } from "@/stores/use-appearance-store";
import { useUserStore } from "@/stores/use-user-store";
import "./guide-onboarding-popover.css";

type GuideAnchorSnapshot = {
    rect: GuideAnchorRect | null;
    topSafeInset: number;
};

function roundHalfPx(value: number) {
    return Math.round(value * 2) / 2;
}

function readTopSafeInset() {
    const mainRow = document.querySelector<HTMLElement>(".app-workspace-main-row");
    if (!mainRow) return GUIDE_VIEWPORT_EDGE_MARGIN;
    const mainTop = mainRow.getBoundingClientRect().top;
    return Math.max(GUIDE_VIEWPORT_EDGE_MARGIN, roundHalfPx(mainTop) + 12);
}

function readGuideAnchorSnapshot(options?: { ensureVisible?: boolean }): GuideAnchorSnapshot {
    const topSafeInset = readTopSafeInset();
    const target = document.querySelector<HTMLElement>('[data-onboarding-target="sidebar-guide"]');
    if (!target) return { rect: null, topSafeInset };
    const scrollArea = target.closest<HTMLElement>(".app-workspace-sidebar-scroll-area");
    let rect = target.getBoundingClientRect();
    if (options?.ensureVisible && scrollArea && scrollArea.scrollHeight > scrollArea.clientHeight) {
        const bounds = scrollArea.getBoundingClientRect();
        if (rect.top < bounds.top || rect.bottom > bounds.bottom) {
            target.scrollIntoView({ block: "nearest", inline: "nearest" });
            rect = target.getBoundingClientRect();
        }
    }
    if (rect.width < 12 || rect.height < 12) return { rect: null, topSafeInset };
    if (rect.right <= 0 || rect.bottom <= 0 || rect.left >= window.innerWidth || rect.top >= window.innerHeight) {
        return { rect: null, topSafeInset };
    }
    if (scrollArea) {
        const bounds = scrollArea.getBoundingClientRect();
        if (rect.top < bounds.top - 2 || rect.bottom > bounds.bottom + 2) {
            return { rect: null, topSafeInset };
        }
    }
    return {
        topSafeInset,
        rect: {
            top: roundHalfPx(rect.top),
            left: roundHalfPx(rect.left),
            width: roundHalfPx(rect.width),
            height: roundHalfPx(rect.height),
            right: roundHalfPx(rect.right),
            bottom: roundHalfPx(rect.bottom),
        },
    };
}

function isSameAnchorSnapshot(prev: GuideAnchorSnapshot, next: GuideAnchorSnapshot) {
    if (prev.topSafeInset !== next.topSafeInset) return false;
    if (prev.rect === next.rect) return true;
    if (!prev.rect || !next.rect) return false;
    return prev.rect.top === next.rect.top && prev.rect.left === next.rect.left && prev.rect.width === next.rect.width && prev.rect.height === next.rect.height;
}

export function GuideOnboardingPopover({ hidden = false }: { hidden?: boolean }) {
    const { pathname } = useLocation();
    const navigate = useNavigate();
    const hydrated = useUserStore((state) => state.hydrated);
    const user = useUserStore((state) => state.user);
    const brandName = useAppearanceStore((state) => state.appearance.brandName) || "LingHuaTV";
    const [sessionClosedForUser, setSessionClosedForUser] = useState<string | null>(null);
    const [anchorSnapshot, setAnchorSnapshot] = useState<GuideAnchorSnapshot>({
        rect: null,
        topSafeInset: GUIDE_VIEWPORT_EDGE_MARGIN,
    });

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
            setAnchorSnapshot({ rect: null, topSafeInset: GUIDE_VIEWPORT_EDGE_MARGIN });
            return;
        }
        let disposed = false;
        let rafId = 0;
        let pendingEnsureVisible = false;
        let userScrolledSidebar = false;
        const observedResizeNodes = new Set<Element>();

        const applyMeasure = (ensureVisible: boolean) => {
            if (disposed) return;
            const next = readGuideAnchorSnapshot({ ensureVisible: ensureVisible && !userScrolledSidebar });
            setAnchorSnapshot((prev) => (isSameAnchorSnapshot(prev, next) ? prev : next));
        };

        const scheduleMeasure = (ensureVisible = false) => {
            if (disposed) return;
            if (ensureVisible) pendingEnsureVisible = true;
            if (rafId) return;
            rafId = requestAnimationFrame(() => {
                rafId = 0;
                const shouldEnsure = pendingEnsureVisible;
                pendingEnsureVisible = false;
                applyMeasure(shouldEnsure);
            });
        };

        const resizeObserver = typeof ResizeObserver !== "undefined" ? new ResizeObserver(() => scheduleMeasure(true)) : null;

        const syncResizeTargets = () => {
            if (!resizeObserver) return;
            const nextNodes = new Set<Element>();
            const selectors = [".app-workspace-shell", ".app-workspace-main-row", "#workspace-sidebar", ".app-workspace-sidebar-scroll-area", ".app-workspace-sidebar-sections", '[data-onboarding-target="sidebar-guide"]'];
            for (const selector of selectors) {
                const node = document.querySelector(selector);
                if (node) nextNodes.add(node);
            }
            for (const node of observedResizeNodes) {
                if (!nextNodes.has(node)) {
                    resizeObserver.unobserve(node);
                    observedResizeNodes.delete(node);
                }
            }
            for (const node of nextNodes) {
                if (!observedResizeNodes.has(node)) {
                    resizeObserver.observe(node);
                    observedResizeNodes.add(node);
                }
            }
        };

        applyMeasure(true);
        syncResizeTargets();
        scheduleMeasure(true);
        const settleTimer = window.setTimeout(() => {
            syncResizeTargets();
            scheduleMeasure(true);
        }, 240);

        const shellRoot = document.querySelector(".app-workspace-shell");
        const sidebar = document.getElementById("workspace-sidebar");
        const mutationObserver =
            typeof MutationObserver !== "undefined"
                ? new MutationObserver(() => {
                      syncResizeTargets();
                      scheduleMeasure(true);
                  })
                : null;
        if (mutationObserver) {
            if (shellRoot) {
                mutationObserver.observe(shellRoot, { childList: true });
            }
            if (sidebar) {
                mutationObserver.observe(sidebar, {
                    childList: true,
                    subtree: true,
                    attributes: true,
                    attributeFilter: ["class", "style", "data-onboarding-target"],
                });
            }
        }

        const handleResize = () => scheduleMeasure(true);
        const handleScroll = () => scheduleMeasure(false);
        const markUserScrolled = () => {
            userScrolledSidebar = true;
        };
        const scrollArea = sidebar?.querySelector<HTMLElement>(".app-workspace-sidebar-scroll-area");
        const handleTransitionEnd = () => scheduleMeasure(false);

        window.addEventListener("resize", handleResize);
        window.addEventListener("scroll", handleScroll, true);
        scrollArea?.addEventListener("wheel", markUserScrolled, { passive: true });
        scrollArea?.addEventListener("touchstart", markUserScrolled, { passive: true });
        scrollArea?.addEventListener("pointerdown", markUserScrolled, { passive: true });
        sidebar?.addEventListener("transitionend", handleTransitionEnd);
        document.fonts?.ready?.then(() => scheduleMeasure(false));

        return () => {
            disposed = true;
            if (rafId) cancelAnimationFrame(rafId);
            window.clearTimeout(settleTimer);
            resizeObserver?.disconnect();
            mutationObserver?.disconnect();
            window.removeEventListener("resize", handleResize);
            window.removeEventListener("scroll", handleScroll, true);
            scrollArea?.removeEventListener("wheel", markUserScrolled);
            scrollArea?.removeEventListener("touchstart", markUserScrolled);
            scrollArea?.removeEventListener("pointerdown", markUserScrolled);
            sidebar?.removeEventListener("transitionend", handleTransitionEnd);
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
    const { hasAnchor, spotlightStyle, popoverTop, popoverLeft, arrowOffset } = computeGuidePopoverLayout(anchorSnapshot.rect, { width: window.innerWidth, height: window.innerHeight }, anchorSnapshot.topSafeInset);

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
