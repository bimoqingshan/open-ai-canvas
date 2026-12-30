import { expect, test } from "bun:test";
import { resolve } from "node:path";

test("旧图片在素材库恢复后迁移，Eagle 页面和下载保留当前会话状态", () => {
    const run = Bun.spawnSync([process.execPath, "test", "--timeout", "15000", "./test/fixtures/legacy-asset-migration-and-eagle.harness.tsx"], { cwd: resolve(import.meta.dir, ".."), timeout: 60_000 });
    expect(run.exitCode, new TextDecoder().decode(run.stdout) + new TextDecoder().decode(run.stderr)).toBe(0);
}, 60_000);
