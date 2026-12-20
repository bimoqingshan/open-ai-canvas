import { randomUUID } from "node:crypto";
import { constants } from "node:fs";
import { chmod, lstat, mkdir, mkdtemp, open, readdir, realpath, rename, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { isAbsolute, join } from "node:path";

const markerName = ".yingce-run.json";

async function makeTreeWritable(target) {
  let info;
  try {
    info = await lstat(target);
  } catch {
    return;
  }
  if (info.isSymbolicLink()) return;
  if (info.isDirectory()) {
    await chmod(target, 0o700).catch(() => {});
    const entries = await readdir(target, { withFileTypes: true }).catch(() => []);
    for (const entry of entries) {
      await makeTreeWritable(join(target, entry.name));
    }
    return;
  }
  if (info.isFile()) {
    await chmod(target, 0o600).catch(() => {});
  }
}

async function forceRemoveDir(target) {
  try {
    await rm(target, { recursive: true, force: true });
  } catch (error) {
    if (error?.code === "EACCES" || error?.code === "EPERM") {
      await makeTreeWritable(target);
      await rm(target, { recursive: true, force: true });
      return;
    }
    throw error;
  }
}

function processAlive(pid) {
  if (!Number.isSafeInteger(pid) || pid <= 0) return true;
  try {
    process.kill(pid, 0);
    return true;
  } catch (error) {
    return error.code !== "ESRCH";
  }
}

export class RunDirectories {
  constructor({ root = process.env.YINGCE_AGENT_TEMP_DIR || join(tmpdir(), "yingce-agent-runs"), orphanTTL = 24 * 60 * 60 * 1000, maxRunMs = 4200 * 1000, onError = console.error, removeDir = forceRemoveDir } = {}) {
    this.root = root;
    this.orphanTTL = orphanTTL;
    this.maxRunMs = maxRunMs;
    this.onError = onError;
    this.removeDir = removeDir;
    this.instanceId = randomUUID();
    this.active = new Set();
    this.sweeping = null;
  }

  async initialize() {
    if (!isAbsolute(this.root)) throw new Error("YINGCE_AGENT_TEMP_DIR must be absolute");
    await mkdir(this.root, { recursive: true, mode: 0o700 });
    const info = await lstat(this.root);
    if (!info.isDirectory() || info.isSymbolicLink() || (info.mode & 0o077) || (process.getuid && info.uid !== process.getuid())) {
      throw new Error("Agent temporary root must be a private directory owned by the service");
    }
    this.root = await realpath(this.root);
    await this.sweep();
    this.timer = setInterval(() => {
      this.sweep().catch(error => this.onError("Agent orphan cleanup failed", error));
    }, 10 * 60 * 1000);
    this.timer.unref();
    return this;
  }

  async create() {
    let path;
    try {
      path = await mkdtemp(join(this.root, "run-"));
    } catch (error) {
      if (error?.code !== "ENOSPC") throw error;
      // 512MiB tmpfs 偶发满载时立即触发一次孤儿目录回收并重试一次，避免等到下个 10 分钟周期。
      await this.sweep();
      path = await mkdtemp(join(this.root, "run-"));
    }
    const runName = path.split(/[\\/]/).pop();
    const metaDir = join(this.root, ".meta");
    const markerPath = join(metaDir, `${runName}.json`);
    this.active.add(path);
    const marker = { version: 1, instanceId: this.instanceId, parentPID: process.pid, childPID: 0, createdAt: Date.now() };
    try {
      await mkdir(metaDir, { recursive: true, mode: 0o700 });
      await writeFile(markerPath, JSON.stringify(marker), { mode: 0o600, flag: "wx" });
    } catch (error) {
      if (error?.code === "ENOSPC") {
        await this.sweep().catch(() => {});
        try {
          await mkdir(metaDir, { recursive: true, mode: 0o700 });
          await writeFile(markerPath, JSON.stringify(marker), { mode: 0o600, flag: "wx" });
          return this.wrapRunDirectory(path, markerPath, marker);
        } catch (retryError) {
          error = retryError;
        }
      }
      this.active.delete(path);
      await rm(markerPath, { force: true }).catch(() => {});
      await rm(`${markerPath}.tmp`, { force: true }).catch(() => {});
      await rm(path, { recursive: true, force: true });
      throw error;
    }
    return this.wrapRunDirectory(path, markerPath, marker);
  }

  wrapRunDirectory(path, markerPath, marker) {
    return {
      path,
      childStarted: async pid => {
        marker.childPID = pid;
        const tmpPath = `${markerPath}.tmp`;
        try {
          await writeFile(tmpPath, JSON.stringify(marker), { mode: 0o600, flag: "w" });
          await rename(tmpPath, markerPath);
        } catch (error) {
          await rm(tmpPath, { force: true }).catch(() => {});
          throw error;
        }
      },
      cleanup: async () => {
        try {
          await rm(`${markerPath}.tmp`, { force: true }).catch(() => {});
          await this.removeDir(path);
          await rm(markerPath, { force: true }).catch(() => {});
        } catch (error) {
          this.onError("Agent run directory cleanup failed", error);
        } finally {
          this.active.delete(path);
        }
      },
    };
  }

  sweep(now = Date.now()) {
    if (this.sweeping) return this.sweeping;
    this.sweeping = this.sweepOnce(now).finally(() => { this.sweeping = null; });
    return this.sweeping;
  }

  async sweepOnce(now) {
    const metaDir = join(this.root, ".meta");
    for (const entry of await readdir(this.root, { withFileTypes: true })) {
      if (!/^run-[A-Za-z0-9]+$/.test(entry.name) || !entry.isDirectory() || entry.isSymbolicLink()) continue;
      const path = join(this.root, entry.name);
      if (this.active.has(path)) continue;
      const metaMarkerPath = join(metaDir, `${entry.name}.json`);
      let handle;
      try {
        const info = await lstat(path);
        if (!info.isDirectory() || info.isSymbolicLink() || (process.getuid && info.uid !== process.getuid())) continue;
        try {
          handle = await open(metaMarkerPath, constants.O_RDONLY | constants.O_NOFOLLOW);
        } catch (openErr) {
          if (openErr.code !== "ENOENT") throw openErr;
          // Legacy fallback for run dirs created before .meta/ marker isolation.
          handle = await open(join(path, markerName), constants.O_RDONLY | constants.O_NOFOLLOW);
        }
        const markerInfo = await handle.stat();
        if (!markerInfo.isFile() || markerInfo.size > 1024 || (markerInfo.mode & 0o077)) {
          if (now - info.mtimeMs >= this.orphanTTL && !this.active.has(path)) {
            await this.removeDir(path);
            await rm(metaMarkerPath, { force: true }).catch(() => {});
          }
          continue;
        }
        const marker = JSON.parse(await handle.readFile("utf8"));
        if (marker.version !== 1 || !Number.isSafeInteger(marker.createdAt)) {
          if (now - info.mtimeMs >= this.orphanTTL && !this.active.has(path)) {
            await this.removeDir(path);
            await rm(metaMarkerPath, { force: true }).catch(() => {});
          }
          continue;
        }
        // Clamp future-dated or tampered timestamps so they cannot defeat stalePidOverride.
        const effectiveCreatedAt = marker.createdAt > now + 60_000 ? info.mtimeMs : marker.createdAt;
        // 重启后或本实例已结束但清理失败的残留目录若已无存活进程，立刻回收，避免 512MiB tmpfs 滞留 24 小时。
        const fromPreviousInstance = typeof marker.instanceId === "string" && marker.instanceId !== this.instanceId;
        const sameInstanceInactive = marker.instanceId === this.instanceId;
        const deadExternalParent = Number.isSafeInteger(marker.parentPID) && marker.parentPID > 0 && marker.parentPID !== process.pid && !processAlive(marker.parentPID);
        if (!fromPreviousInstance && !sameInstanceInactive && !deadExternalParent && now - effectiveCreatedAt < this.orphanTTL) continue;
        const stalePidOverride = now - effectiveCreatedAt >= Math.max(this.orphanTTL, 2 * this.maxRunMs);
        if (!stalePidOverride) {
          if (marker.parentPID !== process.pid && processAlive(marker.parentPID)) continue;
          if (marker.childPID && processAlive(marker.childPID)) continue;
        }
        if (!this.active.has(path)) {
          await this.removeDir(path);
          await rm(metaMarkerPath, { force: true }).catch(() => {});
        }
      } catch (error) {
        if (error.code === "ENOENT" || error instanceof SyntaxError) {
          // 进程在 mkdtemp 与写入标记之间崩溃时可能残留无标记/残缺标记目录，超期后按目录 mtime 兜底回收。
          try {
            const dirInfo = await lstat(path);
            if (dirInfo.isDirectory() && !dirInfo.isSymbolicLink() && (!process.getuid || dirInfo.uid === process.getuid()) && now - dirInfo.mtimeMs >= this.orphanTTL && !this.active.has(path)) {
              await this.removeDir(path);
              await rm(metaMarkerPath, { force: true }).catch(() => {});
            }
          } catch {}
        } else if (error.code !== "ELOOP") {
          this.onError("Agent orphan directory was retained after cleanup failure", error);
        }
      } finally {
        await handle?.close();
      }
    }
    await this.sweepMetaDirectory(metaDir, now);
  }

  async sweepMetaDirectory(metaDir, now) {
    let entries;
    try {
      entries = await readdir(metaDir, { withFileTypes: true });
    } catch (error) {
      if (error?.code !== "ENOENT") {
        this.onError("Agent orphan metadata scan failed", error);
      }
      return;
    }
    const tmpGraceMs = 60_000;
    for (const entry of entries) {
      const match = /^(run-[A-Za-z0-9]+)\.json(\.tmp)?$/.exec(entry.name);
      if (!match || entry.isDirectory() || entry.isSymbolicLink()) continue;
      const runName = match[1];
      const isTmp = Boolean(match[2]);
      const runPath = join(this.root, runName);
      if (this.active.has(runPath)) continue;
      const metaPath = join(metaDir, entry.name);
      try {
        const metaInfo = await lstat(metaPath);
        if (!metaInfo.isFile() || metaInfo.isSymbolicLink() || (process.getuid && metaInfo.uid !== process.getuid())) continue;
        let runExists = true;
        try {
          await lstat(runPath);
        } catch (error) {
          if (error?.code !== "ENOENT") continue;
          runExists = false;
        }
        if (runExists) {
          if (!isTmp || now - metaInfo.mtimeMs < tmpGraceMs) continue;
        }
        if (!this.active.has(runPath)) {
          await rm(metaPath, { force: true });
        }
      } catch (error) {
        if (error?.code !== "ENOENT") {
          this.onError("Agent orphan metadata file was retained after cleanup failure", error);
        }
      }
    }
  }

  close() {
    clearInterval(this.timer);
  }
}
