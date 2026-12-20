import { describe, expect, test } from "bun:test";
import { renderToStaticMarkup } from "react-dom/server";
import { MemoryRouter } from "react-router";

import { safeHomeCarouselHref } from "../src/components/home/home-carousel-rich-text";
import { StudioHeroBanner } from "../src/components/home/studio-hero-banner";
import { EMPTY_HOME_CAROUSEL_DOCUMENT, type HomeCarouselConfig } from "../src/lib/home-carousel";

describe("safeHomeCarouselHref", () => {
    test("accepts relative paths and https URLs", () => {
        expect(safeHomeCarouselHref("/create")).toBe("/create");
        expect(safeHomeCarouselHref("/linghua/guide?tab=1")).toBe("/linghua/guide?tab=1");
        expect(safeHomeCarouselHref("https://example.com/a.mp4")).toBe("https://example.com/a.mp4");
    });

    test("rejects http URLs, backslashes, protocol-relative URLs, control chars, credentials and javascript URLs", () => {
        for (const bad of ["", "http://example.com/a.mp4", "//evil.example/a.png", "/foo\\bar", "/foo\r\nbar", "/foo\tbar", "https://user:pass@example.com/a.png", "javascript:alert(1)"]) {
            expect(safeHomeCarouselHref(bad)).toBe("");
        }
    });
});

describe("StudioHeroBanner video-only fallback", () => {
    test("renders a muted video fallback instead of an empty img for video-only slides in banner and support slots", () => {
        const config: HomeCarouselConfig = {
            autoplayEnabled: false,
            intervalMs: 6500,
            regionRefs: {
                primary: ["main-slide"],
                banner: ["video-only-banner"],
                support: ["video-only-support"],
            },
            slides: [
                {
                    id: "main-slide",
                    enabled: true,
                    title: "Main",
                    description: "Main desc",
                    videoUrl: "/home-banner/main.mp4",
                    posterUrl: "/home-banner/main.webp",
                    altText: "Main",
                    detailEnabled: false,
                    detailTitle: "",
                    detailContent: EMPTY_HOME_CAROUSEL_DOCUMENT,
                    detailButtonLabel: "详情",
                    actionLabel: "开始",
                    actionUrl: "/create",
                },
                {
                    id: "video-only-banner",
                    enabled: true,
                    title: "Banner Video",
                    description: "Banner desc",
                    videoUrl: "/home-banner/banner.mp4",
                    posterUrl: "",
                    altText: "Banner",
                    detailEnabled: false,
                    detailTitle: "",
                    detailContent: EMPTY_HOME_CAROUSEL_DOCUMENT,
                    detailButtonLabel: "详情",
                    actionLabel: "开始",
                    actionUrl: "/create",
                },
                {
                    id: "video-only-support",
                    enabled: true,
                    title: "Support Video",
                    description: "Support desc",
                    videoUrl: "/home-banner/support.mp4",
                    posterUrl: "",
                    altText: "Support",
                    detailEnabled: false,
                    detailTitle: "",
                    detailContent: EMPTY_HOME_CAROUSEL_DOCUMENT,
                    detailButtonLabel: "详情",
                    actionLabel: "开始",
                    actionUrl: "/create",
                },
            ],
        };

        const markup = renderToStaticMarkup(
            <MemoryRouter>
                <StudioHeroBanner brandName="LingHuaTV" config={config} />
            </MemoryRouter>,
        );

        expect(markup).toContain('src="/home-banner/banner.mp4"');
        expect(markup).toContain('src="/home-banner/support.mp4"');
        expect(markup).not.toMatch(/<img(?![^>]*\bsrc="[^"]+")[^>]*>/);
    });
});
