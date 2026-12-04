import { expect, test } from "bun:test";
import { resolve } from "node:path";

test("首页提交进入真实创作对话并只创建一次任务", () => {
    const result = Bun.spawnSync([process.execPath, "test", "./test/fixtures/creation-home-submit.harness.tsx"], { cwd: resolve(import.meta.dir, ".."), timeout: 20000 });
    expect(result.exitCode, result.stdout.toString() + result.stderr.toString()).toBe(0);
}, 25000);
