import { expect, test } from "bun:test";
import { resolve } from "node:path";

// 真实路由依赖浏览器环境，播放器还要隔离无法在 happy-dom 解码的媒体引擎。
test.each(["workspace-navigation", "video-ended-seek"])(
    "%s 页面交互回归",
    (fixture) => {
        const run = Bun.spawnSync([process.execPath, "test", `./test/fixtures/${fixture}.harness.tsx`], { cwd: resolve(import.meta.dir, ".."), timeout: 25000 });
        expect(run.exitCode, new TextDecoder().decode(run.stdout) + new TextDecoder().decode(run.stderr)).toBe(0);
    },
    30000,
);
