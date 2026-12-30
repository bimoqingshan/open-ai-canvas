import { expect, test } from "bun:test";
import { resolve } from "node:path";

test("工作台工具页签导航、组合筛选与重置", () => {
    const result = Bun.spawnSync([process.execPath, "test", "--timeout", "15000", "./test/fixtures/admin-workbench-tools.harness.tsx"], { cwd: resolve(import.meta.dir, ".."), timeout: 30000 });
    expect(result.exitCode, new TextDecoder().decode(result.stderr)).toBe(0);
}, 35000);
