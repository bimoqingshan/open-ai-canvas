import { expect, test } from "bun:test";
import { resolve } from "node:path";

test("会话恢复保留崩溃日志且缓存画布秒开后不被远端同步覆盖视口、拖拽与撤销栈", () => {
    const result = Bun.spawnSync([process.execPath, "test", "./test/fixtures/user-session-journal-recovery.harness.tsx"], { cwd: resolve(import.meta.dir, ".."), timeout: 30000 });
    const output = new TextDecoder().decode(result.stdout) + new TextDecoder().decode(result.stderr);
    expect(result.exitCode, output).toBe(0);
    expect(output).toContain("2 pass");
}, 35000);
