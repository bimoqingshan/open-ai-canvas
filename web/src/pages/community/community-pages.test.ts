import assert from "node:assert/strict";
import test from "node:test";

import { isLocalChallengeImage } from "./community-pages";

test("isLocalChallengeImage accepts local single-slash image paths", () => {
    assert.equal(isLocalChallengeImage("/api/public/linghua/community/challenges/1/poster"), true);
    assert.equal(isLocalChallengeImage("/uploads/qr.png"), true);
});

test("isLocalChallengeImage rejects empty, protocol-relative, backslash, control-char and remote URLs", () => {
    for (const bad of [undefined, "", "//evil.example/a.png", "/\\evil.example/a.png", "/uploads/a\\b.png", "/uploads/a\nb.png", "/uploads/a\tb.png", "https://example.com/a.png", "javascript:alert(1)"]) {
        assert.equal(isLocalChallengeImage(bad), false, `expected ${JSON.stringify(bad)} to be rejected`);
    }
});
