import { expect, test } from "bun:test";
import { resolve } from "node:path";

test("撤销与重做保留远端/Agent 插入实体且不丢失待提交本地变更", () => {
    const result = Bun.spawnSync([process.execPath, "test", "./test/fixtures/canvas-history-remote-sync.harness.tsx"], { cwd: resolve(import.meta.dir, ".."), timeout: 30000 });
    const output = new TextDecoder().decode(result.stdout) + new TextDecoder().decode(result.stderr);
    expect(result.exitCode, output).toBe(0);
    expect(output).toContain("2 pass");
}, 35000);
