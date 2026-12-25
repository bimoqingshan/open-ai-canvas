import assert from "node:assert/strict";
import test from "node:test";

import { isLocalChallengeImage } from "./community-pages";

const COMMUNITY_SOCIAL_URL_PATTERN = /https?:\/\/[^\s<>"'（）()【】[\]，。！？、；：]+/;

test("isLocalChallengeImage accepts local single-slash image paths", () => {
    assert.equal(isLocalChallengeImage("/api/public/linghua/community/challenges/1/poster"), true);
    assert.equal(isLocalChallengeImage("/uploads/qr.png"), true);
});

test("isLocalChallengeImage rejects empty, protocol-relative, backslash, control-char and remote URLs", () => {
    for (const bad of [undefined, "", "//evil.example/a.png", "/\\evil.example/a.png", "/uploads/a\\b.png", "/uploads/a\nb.png", "/uploads/a\tb.png", "https://example.com/a.png", "javascript:alert(1)"]) {
        assert.equal(isLocalChallengeImage(bad), false, `expected ${JSON.stringify(bad)} to be rejected`);
    }
});

test("community social share url normalization matches backend rules", async () => {
    const { normalizeCommunitySocialUrl } = await import("@/components/canvas/canvas-community-publish-modal");
    assert.equal(normalizeCommunitySocialUrl("  "), "");
    assert.equal(normalizeCommunitySocialUrl("https://www.bilibili.com/video/BV1xx"), "https://www.bilibili.com/video/BV1xx");
    assert.equal(normalizeCommunitySocialUrl("7.48 复制打开抖音 https://v.douyin.com/iRNBho6u/ 作品详情"), "https://v.douyin.com/iRNBho6u/");
    assert.equal(normalizeCommunitySocialUrl("小红书（https://xhslink.com/a/abc123）。"), "https://xhslink.com/a/abc123");
    assert.equal(normalizeCommunitySocialUrl("www.bilibili.com/video/BV123"), "https://www.bilibili.com/video/BV123");
    assert.equal(normalizeCommunitySocialUrl("javascript:alert(1)"), null);
    assert.equal(normalizeCommunitySocialUrl("ftp://example.com/video"), null);
    assert.equal(normalizeCommunitySocialUrl("https://user:pass@example.com/video"), null);
    assert.equal(normalizeCommunitySocialUrl("抖音号12345"), null);
    assert.equal(normalizeCommunitySocialUrl("https://localhost/video"), null);
    assert.equal(normalizeCommunitySocialUrl(`https://example.com/${"a".repeat(2048)}`), null);
    assert.ok(COMMUNITY_SOCIAL_URL_PATTERN.test("https://v.douyin.com/iRNBho6u/"));
});
