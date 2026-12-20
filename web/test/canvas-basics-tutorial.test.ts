import { existsSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, test } from "bun:test";

import { isGuestWorkspacePath } from "../src/lib/guest-workspace";
import { DEFAULT_HOME_CAROUSEL, normalizeHomeCarousel } from "../src/lib/home-carousel";
import { workspacePageTitleKey } from "../src/lib/workspace-page-title";
import { CANVAS_BASICS_CHAPTERS, CANVAS_BASICS_COVER_URL, CANVAS_BASICS_EPISODES, CANVAS_BASICS_ROUTE, formatTutorialDuration } from "../src/lib/tutorials/canvas-basics";
import { computeGuidePopoverLayout, getNextUnwatchedEpisodeId, isCanvasBasicsCompleted, isGuideOnboardingEligiblePath } from "../src/lib/tutorials/guide-onboarding";

const PUBLIC_DIR = resolve(import.meta.dir, "../public");

describe("canvas basics tutorial setup", () => {
    test("homepage carousel includes canvas-basics tutorial card in support showcase", () => {
        const slide = DEFAULT_HOME_CAROUSEL.slides.find((item) => item.id === "canvas-basics");
        expect(slide).toBeDefined();
        expect(slide?.enabled).toBe(true);
        expect(slide?.posterUrl).toBe(CANVAS_BASICS_COVER_URL);
        expect(slide?.actionUrl).toBe(CANVAS_BASICS_ROUTE);
        expect(DEFAULT_HOME_CAROUSEL.regionRefs.support).toContain("canvas-basics");

        const normalized = normalizeHomeCarousel({
            ...DEFAULT_HOME_CAROUSEL,
            slides: DEFAULT_HOME_CAROUSEL.slides.map((item) => ({
                ...item,
                posterUrl: item.posterUrl.replace(/\.webp$/, ".jpg"),
            })),
        });
        for (const item of normalized.slides) {
            expect(item.posterUrl.endsWith(".webp")).toBe(true);
            expect(existsSync(resolve(PUBLIC_DIR, item.posterUrl.slice(1)))).toBe(true);
        }
    });

    test("guide route is accessible to guest visitors and sets proper title key", () => {
        expect(CANVAS_BASICS_ROUTE).toBe("/linghua/guide");
        expect(isGuestWorkspacePath("/linghua/guide")).toBe(true);
        expect(isGuestWorkspacePath("/linghua/learning")).toBe(true);
        expect(workspacePageTitleKey("/linghua/guide")).toBe("nav.sidebar.guide");
        expect(isGuideOnboardingEligiblePath("/")).toBe(true);
        expect(isGuideOnboardingEligiblePath("/linghua/guide")).toBe(false);
        expect(isGuideOnboardingEligiblePath("/admin/users")).toBe(false);
        expect(isGuideOnboardingEligiblePath("/canvas/abc")).toBe(false);
    });

    test("all 13 episodes, 5 chapters, videos, posters, and cover files exist on disk", () => {
        expect(CANVAS_BASICS_EPISODES).toHaveLength(13);
        expect(CANVAS_BASICS_CHAPTERS).toHaveLength(5);
        expect(existsSync(resolve(PUBLIC_DIR, CANVAS_BASICS_COVER_URL.slice(1)))).toBe(true);

        const episodeIds = new Set(CANVAS_BASICS_EPISODES.map((ep) => ep.id));
        const chapterEpisodeIds = CANVAS_BASICS_CHAPTERS.flatMap((chapter) => chapter.episodeIds);
        expect(chapterEpisodeIds).toHaveLength(CANVAS_BASICS_EPISODES.length);
        for (const id of chapterEpisodeIds) {
            expect(episodeIds.has(id)).toBe(true);
        }

        for (const chapter of CANVAS_BASICS_CHAPTERS) {
            expect(existsSync(resolve(PUBLIC_DIR, chapter.coverUrl.slice(1)))).toBe(true);
        }

        for (const episode of CANVAS_BASICS_EPISODES) {
            expect(existsSync(resolve(PUBLIC_DIR, episode.videoUrl.slice(1)))).toBe(true);
            expect(existsSync(resolve(PUBLIC_DIR, episode.posterUrl.slice(1)))).toBe(true);
        }

        expect(formatTutorialDuration(67)).toBe("01:07");
        expect(formatTutorialDuration(45)).toBe("00:45");
    });

    test("completion detection and next unwatched episode calculation work across all 13 episodes", () => {
        const allIds = CANVAS_BASICS_EPISODES.map((ep) => ep.id);
        expect(isCanvasBasicsCompleted([])).toBe(false);
        expect(isCanvasBasicsCompleted(allIds.slice(0, 12))).toBe(false);
        expect(isCanvasBasicsCompleted(allIds)).toBe(true);

        expect(getNextUnwatchedEpisodeId([])).toBe(allIds[0]);
        expect(getNextUnwatchedEpisodeId(allIds.slice(0, 3))).toBe(allIds[3]);
        expect(getNextUnwatchedEpisodeId(allIds)).toBe(allIds[0]);
    });

    test("popover layout adapts accurately with and without top announcement banner", () => {
        const viewport = { width: 1440, height: 900 };
        const withoutBanner = computeGuidePopoverLayout({ top: 430, left: 12, width: 196, height: 44, right: 208, bottom: 474 }, viewport, 16);
        const withBanner = computeGuidePopoverLayout({ top: 470, left: 12, width: 196, height: 44, right: 208, bottom: 514 }, viewport, 52);

        expect(withoutBanner.hasAnchor).toBe(true);
        expect(withBanner.hasAnchor).toBe(true);
        expect(withoutBanner.spotlightStyle?.top).toBe(425);
        expect(withBanner.spotlightStyle?.top).toBe(465);
        expect((withBanner.popoverTop ?? 0) - (withoutBanner.popoverTop ?? 0)).toBe(40);
        expect(withBanner.arrowOffset).toBe(withoutBanner.arrowOffset);

        // When anchor sits high in the sidebar while a 40px announcement banner is active,
        // the popover card respects the banner safe inset and keeps the arrow aligned.
        const highAnchorWithBanner = computeGuidePopoverLayout({ top: 64, left: 12, width: 196, height: 44, right: 208, bottom: 108 }, viewport, 52);
        expect(highAnchorWithBanner.popoverTop).toBe(52);
        expect(highAnchorWithBanner.arrowOffset).toBe(34);

        // Falls back to centered modal on narrow viewports.
        const narrow = computeGuidePopoverLayout({ top: 470, left: 12, width: 196, height: 44, right: 208, bottom: 514 }, { width: 520, height: 900 }, 52);
        expect(narrow.hasAnchor).toBe(false);
    });
});
