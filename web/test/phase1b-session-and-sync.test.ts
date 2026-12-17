import { expect, test } from "bun:test";
import { resolve } from "node:path";

test("Phase 1B: session deadlock prevention, scope isolation, canvas journal race and sync status error UI", () => {
    const result = Bun.spawnSync([process.execPath, "test", "./test/fixtures/phase1b-session-and-sync.harness.tsx"], {
        cwd: resolve(import.meta.dir, ".."),
        timeout: 30000,
    });
    const output = new TextDecoder().decode(result.stdout) + new TextDecoder().decode(result.stderr);
    expect(result.exitCode, output).toBe(0);
    expect(output).toContain("4 pass");
}, 35000);
