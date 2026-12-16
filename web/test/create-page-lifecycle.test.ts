import { expect, test } from "bun:test";
import { resolve } from "node:path";

test("创作页个人空间尊重灵感模式、流式输出防抖落盘且卸载中止进行中的流", () => {
    const result = Bun.spawnSync([process.execPath, "test", "./test/fixtures/create-page-lifecycle.harness.tsx"], { cwd: resolve(import.meta.dir, ".."), timeout: 30000 });
    const output = new TextDecoder().decode(result.stdout) + new TextDecoder().decode(result.stderr);
    expect(result.exitCode, output).toBe(0);
    expect(output).toContain("2 pass");
}, 35000);
