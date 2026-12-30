import { expect, test } from "bun:test";
import { resolve } from "node:path";

test("首页交接、创作页按钮和回车提交保留请求参数，按意图上报埋点", () => {
    const result = Bun.spawnSync([process.execPath, "test", "--timeout", "15000", "./test/fixtures/creation-home-submit.harness.tsx"], { cwd: resolve(import.meta.dir, ".."), timeout: 20000 });
    expect(result.exitCode, result.stdout.toString() + result.stderr.toString()).toBe(0);
}, 25000);
