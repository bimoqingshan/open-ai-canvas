import assert from "node:assert/strict";
import test from "node:test";

import { safeAcademyHref } from "./index";

test("safeAcademyHref accepts relative paths and http/https URLs", () => {
    assert.deepEqual(safeAcademyHref("/canvas"), { href: "/canvas", external: false });
    assert.deepEqual(safeAcademyHref("/short-drama-styles/a.webp"), { href: "/short-drama-styles/a.webp", external: false });
    assert.deepEqual(safeAcademyHref("https://example.com/docs"), { href: "https://example.com/docs", external: true });
});

test("safeAcademyHref rejects empty values, backslashes, control chars, protocol-relative and javascript URLs", () => {
    for (const bad of ["", "   ", "//evil.example/a", "/\\evil.example", "/foo\\bar", "/foo\r\nbar", "/foo\tbar", "/foo\x00bar", "javascript:alert(1)", "https://example.com/a\\b"]) {
        assert.equal(safeAcademyHref(bad), null, `expected ${JSON.stringify(bad)} to be rejected`);
    }
});
