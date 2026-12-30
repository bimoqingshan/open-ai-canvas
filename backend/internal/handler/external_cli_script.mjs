#!/usr/bin/env node
// LingHuaTV External CLI (zero-dependency, Node.js >= 18)
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { setTimeout as sleep } from "node:timers/promises";

const CLI_VERSION = "1.4.0";
const DEFAULT_ORIGIN = "__LINGHUA_DEFAULT_ORIGIN__";
const CONFIG_DIR = path.join(os.homedir(), ".config", "linghua");
const CONFIG_FILE = path.join(CONFIG_DIR, "config.json");

function defaultOrigin() {
    if (DEFAULT_ORIGIN && !DEFAULT_ORIGIN.startsWith("__LINGHUA_")) {
        return DEFAULT_ORIGIN.replace(/\/+$/, "");
    }
    return "";
}

function readConfig() {
    try {
        const raw = fs.readFileSync(CONFIG_FILE, "utf8");
        const parsed = JSON.parse(raw);
        return typeof parsed === "object" && parsed ? parsed : {};
    } catch {
        return {};
    }
}

function writeConfig(next) {
    fs.mkdirSync(CONFIG_DIR, { recursive: true, mode: 0o700 });
    fs.writeFileSync(CONFIG_FILE, JSON.stringify(next, null, 2) + "\n", { mode: 0o600 });
}

function clearConfig() {
    try {
        fs.unlinkSync(CONFIG_FILE);
    } catch {
        // ignore missing config
    }
}

function resolveAuth(flags = {}) {
    const cfg = readConfig();
    const url = String(flags.url || process.env.LINGHUA_URL || cfg.url || defaultOrigin()).trim().replace(/\/+$/, "");
    const token = String(flags.token || process.env.LINGHUA_TOKEN || cfg.token || "").trim();
    return { url, token };
}

function parseArgs(argv) {
    const positionals = [];
    const flags = {};
    const multiFlags = new Set(["ref", "video-ref", "audio-ref"]);
    for (let i = 0; i < argv.length; i += 1) {
        const arg = argv[i];
        if (arg === "--") {
            positionals.push(...argv.slice(i + 1));
            break;
        }
        if (arg.startsWith("--")) {
            const eq = arg.indexOf("=");
            if (eq !== -1) {
                const key = arg.slice(2, eq);
                const val = arg.slice(eq + 1);
                assignFlag(flags, key, val, multiFlags);
            } else {
                const key = arg.slice(2);
                const next = argv[i + 1];
                if (next !== undefined && !next.startsWith("-")) {
                    assignFlag(flags, key, next, multiFlags);
                    i += 1;
                } else {
                    flags[key] = true;
                }
            }
        } else if (arg === "-h") {
            flags.help = true;
        } else if (arg === "-v") {
            flags.version = true;
        } else if (arg === "-o" && argv[i + 1]) {
            flags.out = argv[i + 1];
            i += 1;
        } else if (arg === "-m" && argv[i + 1]) {
            flags.model = argv[i + 1];
            i += 1;
        } else {
            positionals.push(arg);
        }
    }
    return { positionals, flags };
}

function assignFlag(flags, key, val, multiFlags) {
    if (multiFlags.has(key)) {
        if (!Array.isArray(flags[key])) flags[key] = [];
        flags[key].push(val);
    } else {
        flags[key] = val;
    }
}

async function apiRequest(auth, apiPath, options = {}) {
    if (!auth.url) {
        throw new Error("未配置服务地址，请先运行 `linghua auth login --url <站点地址> --token <密钥>` 或设置 LINGHUA_URL");
    }
    if (!auth.token && !options.allowAnonymous) {
        throw new Error("未配置接入密钥，请先运行 `linghua auth login --url <站点地址> --token <密钥>` 或设置 LINGHUA_TOKEN");
    }
    const headers = { ...(options.headers || {}) };
    if (auth.token) {
        headers.Authorization = `Bearer ${auth.token}`;
    }
    let body = options.body;
    if (options.jsonBody !== undefined) {
        headers["Content-Type"] = "application/json";
        body = JSON.stringify(options.jsonBody);
    }
    const target = `${auth.url}${apiPath}`;
    const res = await fetch(target, {
        method: options.method || "GET",
        headers,
        body,
        signal: options.signal,
    });
    if (options.raw) {
        if (!res.ok) {
            const text = await res.text().catch(() => "");
            throw new Error(`HTTP ${res.status}: ${text || res.statusText}`);
        }
        return res;
    }
    const text = await res.text();
    let payload;
    try {
        payload = JSON.parse(text);
    } catch {
        throw new Error(`服务端返回非 JSON 响应 (HTTP ${res.status}): ${text.slice(0, 200)}`);
    }
    if (!res.ok || payload.code !== 0) {
        const reason = payload.reason ? ` [${payload.reason}]` : "";
        throw new Error(`${payload.msg || `HTTP ${res.status}`}${reason}`);
    }
    return payload.data;
}

function printOutput(data, asJson, formatter) {
    if (asJson) {
        process.stdout.write(JSON.stringify(data, null, 2) + "\n");
        return;
    }
    formatter(data);
}

function guessKind(filePath) {
    const ext = path.extname(filePath).toLowerCase();
    if ([".png", ".jpg", ".jpeg", ".webp", ".gif", ".bmp", ".avif"].includes(ext)) return "image";
    if ([".mp4", ".mov", ".webm", ".mkv", ".avi"].includes(ext)) return "video";
    if ([".mp3", ".wav", ".m4a", ".ogg", ".flac", ".aac"].includes(ext)) return "audio";
    return "image";
}

function guessMime(filePath) {
    const ext = path.extname(filePath).toLowerCase();
    const map = {
        ".png": "image/png",
        ".jpg": "image/jpeg",
        ".jpeg": "image/jpeg",
        ".webp": "image/webp",
        ".gif": "image/gif",
        ".mp4": "video/mp4",
        ".mov": "video/quicktime",
        ".webm": "video/webm",
        ".mp3": "audio/mpeg",
        ".wav": "audio/wav",
        ".m4a": "audio/mp4",
        ".ogg": "audio/ogg",
        ".flac": "audio/flac",
    };
    return map[ext] || "application/octet-stream";
}

async function uploadLocalFile(auth, filePath, explicitKind) {
    const resolved = path.resolve(filePath);
    if (!fs.existsSync(resolved)) {
        throw new Error(`本地文件不存在: ${resolved}`);
    }
    const buf = fs.readFileSync(resolved);
    const kind = explicitKind || guessKind(resolved);
    const form = new FormData();
    form.append("kind", kind);
    form.append("file", new Blob([buf], { type: guessMime(resolved) }), path.basename(resolved));
    const data = await apiRequest(auth, "/api/linghua/cli/assets/upload", {
        method: "POST",
        body: form,
    });
    return data.resource;
}

async function resolveMediaRefs(auth, refs, kind, asJson) {
    if (!Array.isArray(refs) || refs.length === 0) return [];
    const resourceIds = [];
    for (const ref of refs) {
        const trimmed = String(ref || "").trim();
        if (!trimmed) continue;
        if (fs.existsSync(trimmed) && fs.statSync(trimmed).isFile()) {
            if (!asJson) {
                process.stderr.write(`[linghua] 上传参考文件: ${trimmed}\n`);
            }
            const res = await uploadLocalFile(auth, trimmed, kind);
            resourceIds.push(res.id);
        } else {
            resourceIds.push(trimmed);
        }
    }
    return resourceIds;
}

async function downloadResource(auth, resourceId, outPath) {
    const res = await apiRequest(auth, `/api/linghua/cli/resources/${encodeURIComponent(resourceId)}/file`, { raw: true });
    const resolved = path.resolve(outPath);
    fs.mkdirSync(path.dirname(resolved), { recursive: true });
    const buf = Buffer.from(await res.arrayBuffer());
    fs.writeFileSync(resolved, buf);
    return { path: resolved, bytes: buf.length, contentType: res.headers.get("content-type") || "" };
}

function waitDuration(value, name, minimumMs) {
    const parts = /^(\d+(?:\.\d+)?)(ms|s|m|h)$/.exec(value);
    const ms = parts && Number(parts[1]) * { ms: 1, s: 1000, m: 60000, h: 3600000 }[parts[2]];
    if (!parts || ms < minimumMs || ms > 2147483647) {
        throw new Error(`--${name} 需要带单位的时长（ms/s/m/h，如 2.5s），范围 ${minimumMs}–2147483647 毫秒`);
    }
    return Math.round(ms);
}

function waitOptions(flags, enabled) {
    if (!enabled && (flags.timeout !== undefined || flags.interval !== undefined)) {
        throw new Error("--timeout 和 --interval 仅用于等待任务，请为 task get 添加 --wait 或移除生成命令的 --no-wait");
    }
    return {
        timeoutMs: flags.timeout === undefined ? undefined : waitDuration(flags.timeout, "timeout", 1),
        intervalMs: flags.interval === undefined ? 2500 : waitDuration(flags.interval, "interval", 1000),
    };
}

async function waitForTask(auth, taskId, asJson, { timeoutMs, intervalMs }, status = null) {
    const signal = timeoutMs === undefined ? undefined : AbortSignal.timeout(timeoutMs);
    let lastStage = "";
    try {
        for (;;) {
            const { task } = await apiRequest(auth, `/api/linghua/cli/tasks/${encodeURIComponent(taskId)}`, { signal });
            status = task.status;
            const stageLine = `${status} ${task.progress ?? 0}% ${task.stage || ""}`.trim();
            if (!asJson && stageLine !== lastStage) {
                process.stderr.write(`[linghua] 任务 ${task.id}: ${stageLine}\n`);
                lastStage = stageLine;
            }
            if (status === "succeeded" || status === "completed") return task;
            if (status === "failed" || status === "cancelled" || status === "canceled") {
                throw new Error(`任务 ${task.id} 未成功 (${status}): ${task.error || task.stage || "未知错误"}`);
            }
            await sleep(intervalMs, undefined, { signal });
        }
    } catch (err) {
        if (!signal?.aborted) throw err;
        const resumeCommand = `linghua task get ${taskId} --wait`;
        throw Object.assign(new Error(`等待任务 ${taskId} 超时，未取消任务。请勿重复提交，可继续查询：${resumeCommand}`), {
            reason: "wait_timeout", taskId, status, resumeCommand,
        });
    }
}

async function maybeDownloadOutputs(auth, task, outFlag, asJson) {
    if (!outFlag || !Array.isArray(task.outputs)) return [];
    const downloadable = task.outputs.filter((item) => item && item.resourceId);
    if (downloadable.length === 0) return [];
    const saved = [];
    for (let i = 0; i < downloadable.length; i += 1) {
        const item = downloadable[i];
        let targetPath = String(outFlag);
        if (downloadable.length > 1) {
            const ext = path.extname(targetPath);
            const base = ext ? targetPath.slice(0, -ext.length) : targetPath;
            targetPath = `${base}-${i + 1}${ext}`;
        }
        const info = await downloadResource(auth, item.resourceId, targetPath);
        saved.push({ resourceId: item.resourceId, ...info });
        if (!asJson) {
            process.stderr.write(`[linghua] 已保存产物: ${info.path} (${info.bytes} bytes)\n`);
        }
    }
    return saved;
}

async function handleAuth(sub, flags) {
    const asJson = Boolean(flags.json);
    if (sub === "login") {
        const url = String(flags.url || process.env.LINGHUA_URL || defaultOrigin()).trim().replace(/\/+$/, "");
        const token = String(flags.token || process.env.LINGHUA_TOKEN || "").trim();
        if (!url || !token) {
            throw new Error("用法: linghua auth login --url <站点地址> --token <lhtv_...>");
        }
        const whoami = await apiRequest({ url, token }, "/api/linghua/cli/whoami");
        writeConfig({ url, token, updatedAt: new Date().toISOString() });
        printOutput({ saved: true, configFile: CONFIG_FILE, ...whoami }, asJson, (info) => {
            process.stdout.write(`已登录 ${info.brandName || "LingHuaTV"} (${url})\n`);
            process.stdout.write(`用户: ${info.user.displayName || info.user.username} (@${info.user.username})\n`);
            if (info.wallet?.enabled) {
                process.stdout.write(`可用积分: ${info.wallet.availableCredits}\n`);
            }
            if (info.token?.scopes?.length) {
                process.stdout.write(`密钥权限: ${info.token.scopes.join(", ")}\n`);
            }
            process.stdout.write(`配置已保存到: ${CONFIG_FILE}\n`);
        });
        return;
    }
    if (sub === "logout") {
        clearConfig();
        printOutput({ loggedOut: true, configFile: CONFIG_FILE }, asJson, () => {
            process.stdout.write(`已清除本地登录凭证 (${CONFIG_FILE})\n`);
        });
        return;
    }
    const auth = resolveAuth(flags);
    const data = await apiRequest(auth, "/api/linghua/cli/whoami");
    printOutput(data, asJson, (info) => {
        process.stdout.write(`站点: ${info.brandName || "LingHuaTV"} (${info.serverOrigin || auth.url})\n`);
        process.stdout.write(`用户: ${info.user.displayName || info.user.username} (@${info.user.username}, role=${info.user.role})\n`);
        if (info.wallet?.enabled) {
            process.stdout.write(`可用积分: ${info.wallet.availableCredits}\n`);
        }
        if (info.token) {
            process.stdout.write(`当前密钥: ${info.token.name} (${info.token.tokenPrefix}) [${(info.token.scopes || []).join(", ")}]\n`);
        }
        const counts = info.modelCounts || {};
        process.stdout.write(`可用模型: image=${counts.image || 0}, video=${counts.video || 0}, text=${counts.text || 0}, audio=${counts.audio || 0}\n`);
    });
}

function formatMicrocredits(microcredits) {
    const num = Number(microcredits || 0);
    if (!Number.isFinite(num) || num === 0) return "0";
    const sign = num < 0 ? "-" : "";
    const abs = Math.abs(Math.trunc(num));
    const whole = Math.floor(abs / 1_000_000);
    const frac = abs % 1_000_000;
    if (frac === 0) return `${sign}${whole}`;
    return `${sign}${whole}.${String(frac).padStart(6, "0").replace(/0+$/, "")}`;
}

function formatPriceTierSpec(tier) {
    const parts = [];
    const selector = tier.selector && typeof tier.selector === "object" ? tier.selector : {};
    const keys = Object.keys(selector).filter((k) => selector[k] && selector[k] !== "*").sort();
    for (const k of keys) {
        parts.push(`${k}=${selector[k]}`);
    }
    if (parts.length === 0) {
        if (tier.resolution && tier.resolution !== "*") parts.push(tier.resolution);
        if (tier.videoSeconds > 0) parts.push(`${tier.videoSeconds}s`);
    }
    return parts.join(", ");
}

function formatPriceTierCost(tier, capability, referenceVideoBilling) {
    if (tier.billingMode === "fixed_request") {
        return `${tier.priceCredits ?? formatMicrocredits(tier.unitPriceMicrocredits)} 积分/次`;
    }
    if (tier.billingMode === "per_second") {
        let text = `${tier.priceCredits ?? formatMicrocredits(tier.unitPriceMicrocredits)} 积分/秒`;
        if (referenceVideoBilling && tier.referenceVideoUnitPriceMicrocredits > 0) {
            text += `（带参考视频 ${tier.referenceVideoPriceCredits ?? formatMicrocredits(tier.referenceVideoUnitPriceMicrocredits)} 积分/秒）`;
        }
        return text;
    }
    if (tier.billingMode === "token") {
        if (capability === "video") {
            let text = `输出 ${tier.outputPriceCredits ?? formatMicrocredits(tier.outputTokenPriceMicrocredits)} 积分/百万视频 Token`;
            if (referenceVideoBilling && tier.referenceVideoOutputTokenPriceMicrocredits > 0) {
                text += `（带参考视频 ${tier.referenceVideoOutputPriceCredits ?? formatMicrocredits(tier.referenceVideoOutputTokenPriceMicrocredits)} 积分/百万视频 Token）`;
            }
            return text;
        }
        const input = tier.inputPriceCredits ?? formatMicrocredits(tier.inputTokenPriceMicrocredits);
        const output = tier.outputPriceCredits ?? formatMicrocredits(tier.outputTokenPriceMicrocredits);
        let text = `输入 ${input} / 输出 ${output} 积分/百万 Token`;
        if (tier.cachedTokenPriceMicrocredits > 0) {
            text += `（缓存读 ${tier.cachedPriceCredits ?? formatMicrocredits(tier.cachedTokenPriceMicrocredits)}）`;
        }
        if (Array.isArray(tier.tokenPriceRules) && tier.tokenPriceRules.length > 0) {
            text += `，含 ${tier.tokenPriceRules.length} 条分时/上下文规则`;
        }
        return text;
    }
    if (tier.billingMode === "image_usage" && tier.imagePricing) {
        const ip = tier.imagePricing;
        const outParts = (ip.outputTiers || []).map((ot) => {
            const limit = ot.maxPixels > 0 ? `≤${ot.maxPixels}px` : "不限像素";
            return `${limit}: ${formatMicrocredits(ot.unitPriceMicrocredits)} 积分/张`;
        });
        const segs = [];
        if (ip.inputPriceMicrocredits > 0) {
            const free = ip.freeInputImages > 0 ? `（前 ${ip.freeInputImages} 张免费）` : "";
            segs.push(`输入 ${formatMicrocredits(ip.inputPriceMicrocredits)} 积分/张${free}`);
        }
        if (outParts.length > 0) {
            segs.push(`输出 ${outParts.join(" / ")}`);
        }
        return segs.join("；") || "按图片用量计费";
    }
    return tier.billingMode || "按规格计费";
}

async function handleModels(sub, positionals, flags) {
    const auth = resolveAuth(flags);
    const asJson = Boolean(flags.json);
    const detail = sub === "get";
    const id = positionals[0];
    if (detail && (!id || positionals.length !== 1 || flags.q || flags.type)) {
        throw new Error("用法: linghua models get <modelId> [--channel <channelId>]");
    }
    if (!detail && ((sub && sub !== "list") || positionals.length)) {
        throw new Error("用法: linghua models [--type <type>] [--q <词>] [--channel <channelId>]");
    }
    const params = new URLSearchParams();
    if (flags.type) params.set("type", flags.type);
    if (flags.q) params.set("q", flags.q);
    if (flags.channel) params.set("channelId", flags.channel);
    const query = params.toString();
    const suffix = detail ? "/" + encodeURIComponent(id) : "";
    const data = await apiRequest(auth, `/api/linghua/cli/models${suffix}${query ? "?" + query : ""}`);
    printOutput(data, asJson, (resp) => {
        const models = detail ? [resp.model] : resp.models;
        if (models.length === 0) {
            process.stdout.write("暂无可用模型。\n");
            return;
        }
        for (const item of models) {
            const status = item.available ? "可用" : "不可用";
            const price = item.priceLabel ? ` | ${item.priceLabel}` : "";
            process.stdout.write(`[${item.capability}] ${item.displayName} (id=${item.id}, model=${item.modelKey}, channelId=${item.channelId}) [${status}]${price}\n`);
            if (detail) {
                if (item.channelName) process.stdout.write(`    渠道: ${item.channelName}\n`);
                if (item.description) process.stdout.write(`    ${item.description}\n`);
                if (item.defaultOptions) process.stdout.write(`    默认参数: ${JSON.stringify(item.defaultOptions)}\n`);
                if (item.capabilityConfig) process.stdout.write(`    能力配置: ${JSON.stringify(item.capabilityConfig)}\n`);
            }
            const tiers = Array.isArray(item.priceTiers) ? item.priceTiers : [];
            const showTiers =
                tiers.length > 1 ||
                (tiers.length === 1 &&
                    (Boolean(formatPriceTierSpec(tiers[0])) ||
                        tiers[0].billingMode === "image_usage" ||
                        (Array.isArray(tiers[0].tokenPriceRules) && tiers[0].tokenPriceRules.length > 0)));
            if (showTiers) {
                for (const tier of tiers) {
                    const spec = formatPriceTierSpec(tier);
                    const cost = formatPriceTierCost(tier, item.capability, Boolean(item.referenceVideoBilling));
                    process.stdout.write(`    - ${spec ? `[${spec}] ` : ""}${cost}\n`);
                }
            }
        }
    });
}

async function handleGenerate(capability, positionals, flags) {
    const auth = resolveAuth(flags);
    const asJson = Boolean(flags.json);
    const prompt = String(flags.prompt || positionals.join(" ")).trim();
    if (!prompt) {
        throw new Error(`请提供提示词，例如: linghua ${capability} "一段描述"`);
    }
    const shouldWait = !flags["no-wait"];
    const wait = waitOptions(flags, shouldWait);
    const imageResourceIds = await resolveMediaRefs(auth, flags.ref, "image", asJson);
    const videoResourceIds = await resolveMediaRefs(auth, flags["video-ref"], "video", asJson);
    const audioResourceIds = await resolveMediaRefs(auth, flags["audio-ref"], "audio", asJson);
    const body = {
        type: capability,
        prompt,
        channelId: flags.channel ? String(flags.channel) : undefined,
        model: flags.model ? String(flags.model) : undefined,
        projectId: flags.project ? String(flags.project) : undefined,
        aspectRatio: flags.ratio ? String(flags.ratio) : undefined,
        size: flags.size ? String(flags.size) : undefined,
        resolution: flags.resolution ? String(flags.resolution) : undefined,
        quality: flags.quality ? String(flags.quality) : undefined,
        count: flags.count ? Number(flags.count) : undefined,
        duration: flags.duration ? Number(flags.duration) : undefined,
        generateAudio: flags.audio !== undefined ? Boolean(flags.audio) : undefined,
        voice: flags.voice ? String(flags.voice) : undefined,
        audioFormat: flags.format ? String(flags.format) : undefined,
        audioSpeed: flags.speed ? String(flags.speed) : undefined,
        systemPrompt: flags.system ? String(flags.system) : undefined,
        imageResourceIds: imageResourceIds.length ? imageResourceIds : undefined,
        videoResourceIds: videoResourceIds.length ? videoResourceIds : undefined,
        audioResourceIds: audioResourceIds.length ? audioResourceIds : undefined,
        idempotencyKey: flags["idempotency-key"] ? String(flags["idempotency-key"]) : undefined,
    };
    const created = await apiRequest(auth, "/api/linghua/cli/generate", {
        method: "POST",
        jsonBody: body,
    });
    let task = created.task;
    let downloaded = [];
    if (shouldWait) {
        if (!asJson) {
            process.stderr.write(`[linghua] 已创建 ${capability} 任务: ${task.id} (model=${task.model})\n`);
        }
        task = await waitForTask(auth, task.id, asJson, wait, task.status);
        downloaded = await maybeDownloadOutputs(auth, task, flags.out, asJson);
    }
    printOutput({ task, downloaded }, asJson, (result) => {
        const t = result.task;
        process.stdout.write(`任务 ID: ${t.id}\n状态: ${t.status} (${t.progress}%)\n模型: ${t.model}\n`);
        if (t.textOutput) {
            process.stdout.write(`\n${t.textOutput}\n`);
        }
        for (const out of t.outputs || []) {
            if (out.resourceId) {
                process.stdout.write(`产物 [${out.kind}]: resourceId=${out.resourceId} (${auth.url}${out.downloadPath})\n`);
            } else if (out.url) {
                process.stdout.write(`产物 [${out.kind}]: ${out.url}\n`);
            }
        }
        for (const file of result.downloaded || []) {
            process.stdout.write(`已下载: ${file.path}\n`);
        }
    });
}

async function handleTask(sub, positionals, flags) {
    const auth = resolveAuth(flags);
    const asJson = Boolean(flags.json);
    if (sub === "list" || !sub) {
        const params = new URLSearchParams();
        if (flags.limit) params.set("limit", String(flags.limit));
        if (flags.active) params.set("activeOnly", "true");
        if (flags.project) params.set("projectId", String(flags.project));
        const qs = params.toString() ? `?${params.toString()}` : "";
        const data = await apiRequest(auth, `/api/linghua/cli/tasks${qs}`);
        printOutput(data, asJson, (resp) => {
            if (!resp.items?.length) {
                process.stdout.write("暂无任务记录。\n");
                return;
            }
            for (const item of resp.items) {
                process.stdout.write(`${item.id} | ${item.type} | ${item.status} (${item.progress}%) | ${item.model} | ${String(item.prompt || "").slice(0, 60)}\n`);
            }
        });
        return;
    }
    if (sub === "get") {
        const taskId = positionals[0];
        if (!taskId) throw new Error("用法: linghua task get <taskId> [--wait [--timeout 10m] [--interval 3s]] [--out <path>]");
        const wait = waitOptions(flags, flags.wait);
        const task = flags.wait
            ? await waitForTask(auth, taskId, asJson, wait)
            : (await apiRequest(auth, `/api/linghua/cli/tasks/${encodeURIComponent(taskId)}`)).task;
        const downloaded = await maybeDownloadOutputs(auth, task, flags.out, asJson);
        printOutput({ task, downloaded }, asJson, (result) => {
            const t = result.task;
            process.stdout.write(`任务 ID: ${t.id}\n类型: ${t.type}\n状态: ${t.status} (${t.progress}%)\n阶段: ${t.stage || "-"}\n模型: ${t.model}\n`);
            if (t.error) process.stdout.write(`错误: ${t.error}\n`);
            if (t.textOutput) process.stdout.write(`\n${t.textOutput}\n`);
            for (const out of t.outputs || []) {
                if (out.resourceId) {
                    process.stdout.write(`产物 [${out.kind}]: resourceId=${out.resourceId}\n`);
                }
            }
        });
        return;
    }
    if (sub === "cancel") {
        const taskId = positionals[0];
        if (!taskId) throw new Error("用法: linghua task cancel <taskId>");
        const data = await apiRequest(auth, `/api/linghua/cli/tasks/${encodeURIComponent(taskId)}/cancel`, { method: "POST" });
        printOutput(data, asJson, () => {
            process.stdout.write(`已请求取消任务 ${taskId}\n`);
        });
        return;
    }
    throw new Error(`未知 task 子命令: ${sub}`);
}

async function handleResource(sub, positionals, flags) {
    const detail = sub === "get";
    if (detail && (positionals.length !== 1 || !positionals[0] || flags.kind || flags.page || flags.limit)) {
        throw new Error("用法: linghua resource get <resourceId>");
    }
    if (!detail && ((sub && sub !== "list") || positionals.length)) {
        throw new Error("用法: linghua resource list [--kind image|video|audio|file] [--page 1] [--limit 20]");
    }
    const params = new URLSearchParams();
    if (flags.kind) params.set("kind", flags.kind);
    if (flags.page) params.set("page", flags.page);
    if (flags.limit) params.set("pageSize", flags.limit);
    const query = params.toString();
    const suffix = detail ? "/" + encodeURIComponent(positionals[0]) : query ? "?" + query : "";
    const data = await apiRequest(resolveAuth(flags), "/api/linghua/cli/resources" + suffix);
    printOutput(data, Boolean(flags.json), (resp) => {
        const rows = detail ? [resp.resource] : resp.items;
        if (!rows.length) process.stdout.write("暂无资源。\n");
        for (const r of rows) {
            const fields = [r.id, r.kind, r.status, r.mimeType, r.size + " bytes"];
            if (r.width && r.height) fields.push(r.width + "×" + r.height);
            if (r.durationMs) fields.push(r.durationMs + " ms");
            fields.push(r.createdAt);
            process.stdout.write(fields.join(" | ") + "\n");
        }
    });
}

async function handleAsset(sub, positionals, flags) {
    const auth = resolveAuth(flags);
    const asJson = Boolean(flags.json);
    if (sub === "list" || !sub) {
        const params = new URLSearchParams();
        params.set("page", String(flags.page || 1));
        params.set("pageSize", String(flags.limit || 20));
        if (flags.kind) params.set("kind", String(flags.kind));
        if (flags.q) params.set("q", String(flags.q));
        const data = await apiRequest(auth, `/api/linghua/cli/assets?${params.toString()}`);
        printOutput(data, asJson, (resp) => {
            const items = resp.items || resp.assets || [];
            if (!items.length) {
                process.stdout.write("暂无素材。\n");
                return;
            }
            for (const item of items) {
                const id = item.resourceId || item.id || "-";
                const name = item.name || item.title || item.fileName || "未命名";
                process.stdout.write(`${id} | ${item.kind || item.type || "-"} | ${name}\n`);
            }
        });
        return;
    }
    if (sub === "upload") {
        const filePath = positionals[0];
        if (!filePath) throw new Error("用法: linghua asset upload <filePath> [--kind image|video|audio]");
        const resource = await uploadLocalFile(auth, filePath, flags.kind ? String(flags.kind) : undefined);
        printOutput({ resource }, asJson, ({ resource: r }) => {
            process.stdout.write(`上传成功: resourceId=${r.id} (${r.objectKey || filePath}, ${r.size || 0} bytes)\n`);
        });
        return;
    }
    if (sub === "download") {
        const resourceId = positionals[0];
        const outPath = flags.out || positionals[1];
        if (!resourceId || !outPath) {
            throw new Error("用法: linghua asset download <resourceId> --out <filePath>");
        }
        const info = await downloadResource(auth, resourceId, String(outPath));
        printOutput({ resourceId, ...info }, asJson, (r) => {
            process.stdout.write(`下载完成: ${r.path} (${r.bytes} bytes)\n`);
        });
        return;
    }
    throw new Error(`未知 asset 子命令: ${sub}`);
}

async function resolveSingleResource(auth, refOrId, kind, asJson) {
    const trimmed = String(refOrId || "").trim();
    if (!trimmed) return "";
    if (fs.existsSync(trimmed) && fs.statSync(trimmed).isFile()) {
        if (!asJson) {
            process.stderr.write(`[linghua] 上传本地文件: ${trimmed}\n`);
        }
        const res = await uploadLocalFile(auth, trimmed, kind);
        return res.id;
    }
    return trimmed;
}

function readOptionalTextInput(flags) {
    if (flags.file) {
        const resolved = path.resolve(String(flags.file));
        if (!fs.existsSync(resolved)) {
            throw new Error(`文本文件不存在: ${resolved}`);
        }
        return fs.readFileSync(resolved, "utf8");
    }
    return flags.text !== undefined ? String(flags.text) : undefined;
}

async function handleCanvas(sub, positionals, flags) {
    const auth = resolveAuth(flags);
    const asJson = Boolean(flags.json);
    if (sub === "list" || !sub) {
        const params = new URLSearchParams();
        if (flags.q === true) throw new Error("--q 需要画布标题关键词");
        if (flags.q) params.set("q", flags.q);
        if (flags.page !== undefined) params.set("page", flags.page);
        if (flags.limit !== undefined) params.set("pageSize", flags.limit);
        const query = params.toString();
        const data = await apiRequest(auth, `/api/linghua/cli/canvases${query ? "?" + query : ""}`);
        printOutput(data, asJson, (resp) => {
            if (resp.page !== undefined) {
                process.stdout.write(`第 ${resp.page} 页 | 每页 ${resp.pageSize} 条 | 共 ${resp.total} 条${resp.hasMore ? " | 还有下一页" : ""}\n`);
            }
            if (!resp.items?.length) {
                process.stdout.write(resp.page !== undefined ? "本页无画布项目。\n" : "暂无画布项目。\n");
                return;
            }
            for (const item of resp.items) {
                process.stdout.write(`${item.id} | ${item.name} | nodes=${item.nodeCount} connections=${item.edgeCount} rev=${item.revision}\n`);
            }
        });
        return;
    }
    if (sub === "create") {
        const title = String(flags.title || positionals.join(" ") || "未命名画布").trim();
        const data = await apiRequest(auth, "/api/linghua/cli/canvases", {
            method: "POST",
            jsonBody: { title },
        });
        printOutput(data, asJson, (resp) => {
            process.stdout.write(`已创建画布: ${resp.title || title} (id=${resp.canvasId}, rev=${resp.revision})\n`);
        });
        return;
    }
    if (sub === "get") {
        const id = positionals[0];
        if (!id || flags.mode === true || flags.node === true) throw new Error("用法: linghua canvas get <canvasId> [--mode summary|full 或 --node <nodeId>] [--out <file.json>]");
        const params = new URLSearchParams();
        if (flags.mode) params.set("mode", flags.mode);
        if (flags.node) params.set("nodeId", flags.node);
        const query = params.toString() ? `?${params}` : "";
        const data = await apiRequest(auth, `/api/linghua/cli/canvases/${encodeURIComponent(id)}${query}`);
        if (flags.out) {
            const resolved = path.resolve(String(flags.out));
            fs.mkdirSync(path.dirname(resolved), { recursive: true });
            fs.writeFileSync(resolved, JSON.stringify(data.canvas, null, 2) + "\n", "utf8");
        }
        printOutput(data, asJson, ({ canvas }) => {
            process.stdout.write(`画布: ${canvas.name} (${canvas.id})\n节点数: ${canvas.nodeCount} | 连线数: ${canvas.edgeCount} | Revision: ${canvas.revision}\n`);
            if (canvas.node) process.stdout.write(JSON.stringify(canvas.node, null, 2) + "\n");
            if (canvas.mode === "summary") {
                for (const node of canvas.nodes) process.stdout.write(`${node.id} | ${node.type} | ${node.title || ""}\n`);
                if (canvas.truncatedNodes || canvas.truncatedConnections) process.stdout.write("摘要已截断，使用 --mode full --json 查看全部数据。\n");
            }
            if (flags.out) process.stdout.write(`已导出 JSON: ${path.resolve(String(flags.out))}\n`);
        });
        return;
    }
    if (sub === "batch") {
        const id = positionals[0];
        if (!id || typeof flags.file !== "string") throw new Error("用法: linghua canvas batch <canvasId> --file <batch.json> [--json]");
        const body = JSON.parse(readOptionalTextInput(flags));
        const data = await apiRequest(auth, `/api/linghua/cli/canvases/${encodeURIComponent(id)}/batch`, { method: "POST", jsonBody: body });
        printOutput(data, asJson, (resp) => {
            process.stdout.write(`已应用 ${resp.results.length} 项操作 | 节点数: ${resp.nodeCount} | 连线数: ${resp.edgeCount} | Revision: ${resp.revision}\n`);
        });
        return;
    }
    if (sub === "delete") {
        const id = positionals[0];
        if (!id) throw new Error("用法: linghua canvas delete <canvasId>");
        const data = await apiRequest(auth, `/api/linghua/cli/canvases/${encodeURIComponent(id)}`, { method: "DELETE" });
        printOutput(data, asJson, () => {
            process.stdout.write(`已删除画布: ${id}\n`);
        });
        return;
    }
    if (sub === "add-node") {
        const canvasId = positionals[0];
        if (!canvasId) {
            throw new Error("用法: linghua canvas add-node <canvasId> --type text|image|video|audio|script|frame [--title ...] [--content ...] [--prompt ...] [--ref <file|resId>] [--from <nodeId>]");
        }
        const nodeType = String(flags.type || "text").toLowerCase();
        const refInput = Array.isArray(flags.ref) ? flags.ref[0] : flags.ref;
        const resourceId = refInput ? await resolveSingleResource(auth, refInput, nodeType === "video" || nodeType === "audio" ? nodeType : "image", asJson) : undefined;
        const body = {
            id: flags.id ? String(flags.id) : undefined,
            type: nodeType,
            title: flags.title ? String(flags.title) : undefined,
            x: flags.x !== undefined ? Number(flags.x) : undefined,
            y: flags.y !== undefined ? Number(flags.y) : undefined,
            width: flags.width !== undefined ? Number(flags.width) : undefined,
            height: flags.height !== undefined ? Number(flags.height) : undefined,
            parentId: flags.parent ? String(flags.parent) : undefined,
            content: flags.content !== undefined ? String(flags.content) : undefined,
            prompt: flags.prompt !== undefined ? String(flags.prompt) : undefined,
            resourceId: resourceId || undefined,
            connectFromNodeId: flags.from ? String(flags.from) : undefined,
        };
        const data = await apiRequest(auth, `/api/linghua/cli/canvases/${encodeURIComponent(canvasId)}/nodes`, {
            method: "POST",
            jsonBody: body,
        });
        printOutput(data, asJson, (resp) => {
            process.stdout.write(`已添加节点: id=${resp.node?.id} type=${resp.node?.type} title=${resp.node?.title} (rev=${resp.revision})\n`);
            if (resp.connection) {
                process.stdout.write(`已创建连线: ${resp.connection.fromNodeId} -> ${resp.connection.toNodeId} (id=${resp.connection.id})\n`);
            }
        });
        return;
    }
    if (sub === "edit-node") {
        const [canvasId, nodeId] = positionals;
        if (!canvasId || !nodeId) {
            throw new Error("用法: linghua canvas edit-node <canvasId> <nodeId> [--title ...] [--content ...] [--prompt ...] [--ref <file|resId>] [--x N] [--y N]");
        }
        const refInput = Array.isArray(flags.ref) ? flags.ref[0] : flags.ref;
        const resourceId = refInput !== undefined ? await resolveSingleResource(auth, refInput, undefined, asJson) : undefined;
        const body = {
            title: flags.title !== undefined ? String(flags.title) : undefined,
            x: flags.x !== undefined ? Number(flags.x) : undefined,
            y: flags.y !== undefined ? Number(flags.y) : undefined,
            width: flags.width !== undefined ? Number(flags.width) : undefined,
            height: flags.height !== undefined ? Number(flags.height) : undefined,
            parentId: flags.parent !== undefined ? String(flags.parent) : undefined,
            content: flags.content !== undefined ? String(flags.content) : undefined,
            prompt: flags.prompt !== undefined ? String(flags.prompt) : undefined,
            resourceId: resourceId !== undefined ? resourceId : undefined,
        };
        const data = await apiRequest(auth, `/api/linghua/cli/canvases/${encodeURIComponent(canvasId)}/nodes/${encodeURIComponent(nodeId)}`, {
            method: "PATCH",
            jsonBody: body,
        });
        printOutput(data, asJson, (resp) => {
            process.stdout.write(`已更新节点: id=${nodeId} title=${resp.node?.title || "-"} (rev=${resp.revision})\n`);
        });
        return;
    }
    if (sub === "delete-node") {
        const [canvasId, nodeId] = positionals;
        if (!canvasId || !nodeId) throw new Error("用法: linghua canvas delete-node <canvasId> <nodeId>");
        const data = await apiRequest(auth, `/api/linghua/cli/canvases/${encodeURIComponent(canvasId)}/nodes/${encodeURIComponent(nodeId)}`, {
            method: "DELETE",
        });
        printOutput(data, asJson, (resp) => {
            process.stdout.write(`已删除节点: ${nodeId} (rev=${resp.revision})\n`);
        });
        return;
    }
    if (sub === "connect") {
        const [canvasId, fromNodeId, toNodeId] = positionals;
        if (!canvasId || !fromNodeId || !toNodeId) throw new Error("用法: linghua canvas connect <canvasId> <fromNodeId> <toNodeId>");
        const data = await apiRequest(auth, `/api/linghua/cli/canvases/${encodeURIComponent(canvasId)}/connections`, {
            method: "POST",
            jsonBody: { fromNodeId, toNodeId, relation: flags.relation ? String(flags.relation) : undefined },
        });
        printOutput(data, asJson, (resp) => {
            process.stdout.write(`已连线: ${fromNodeId} -> ${toNodeId} (id=${resp.connection?.id}, rev=${resp.revision})\n`);
        });
        return;
    }
    if (sub === "disconnect") {
        const [canvasId, connectionId] = positionals;
        if (!canvasId || !connectionId) throw new Error("用法: linghua canvas disconnect <canvasId> <connectionId>");
        const data = await apiRequest(auth, `/api/linghua/cli/canvases/${encodeURIComponent(canvasId)}/connections/${encodeURIComponent(connectionId)}`, {
            method: "DELETE",
        });
        printOutput(data, asJson, (resp) => {
            process.stdout.write(`已删除连线: ${connectionId} (rev=${resp.revision})\n`);
        });
        return;
    }
    throw new Error(`未知 canvas 子命令: ${sub}`);
}

async function handleDrama(sub, positionals, flags) {
    const auth = resolveAuth(flags);
    const asJson = Boolean(flags.json);
    if (sub === "list" || !sub) {
        const params = new URLSearchParams();
        params.set("page", String(flags.page || 1));
        params.set("pageSize", String(flags.limit || 20));
        if (flags.q) params.set("q", String(flags.q));
        if (flags.status) params.set("status", String(flags.status));
        const data = await apiRequest(auth, `/api/linghua/cli/dramas?${params.toString()}`);
        printOutput(data, asJson, (resp) => {
            const items = resp.items || [];
            if (!items.length) {
                process.stdout.write("暂无短剧项目。\n");
                return;
            }
            for (const item of items) {
                process.stdout.write(`${item.id} | ${item.name} | status=${item.status || "-"} | episodes=${item.episodeCount ?? "-"} | stage=${item.stage || "-"}\n`);
            }
        });
        return;
    }
    if (sub === "create") {
        const name = String(flags.name || positionals.join(" ")).trim();
        if (!name) throw new Error('用法: linghua drama create "<短剧名>" [--text "<正文>" | --file <story.txt>] [--format novel|script|storyboard] [--start]');
        const sourceText = readOptionalTextInput(flags);
        const data = await apiRequest(auth, "/api/linghua/cli/dramas", {
            method: "POST",
            jsonBody: {
                name,
                sourceText,
                sourceFormat: flags.format ? String(flags.format) : undefined,
                start: flags.start !== undefined ? Boolean(flags.start) : false,
            },
        });
        printOutput(data, asJson, (resp) => {
            const p = resp.project || resp;
            process.stdout.write(`已创建短剧: ${p.name || name} (id=${p.id || resp.projectId || "-"})\n`);
        });
        return;
    }
    if (sub === "get") {
        const id = positionals[0];
        if (!id) throw new Error("用法: linghua drama get <dramaId>");
        const data = await apiRequest(auth, `/api/linghua/cli/dramas/${encodeURIComponent(id)}`);
        printOutput(data, asJson, (resp) => {
            const p = resp.project || resp;
            process.stdout.write(`短剧: ${p.name || id} (${p.id || id})\n状态: ${resp.production?.status || p.status || "-"} | 阶段: ${resp.production?.stage || "-"}\n`);
            const episodes = resp.episodes || [];
            if (episodes.length) {
                process.stdout.write(`分集 (${episodes.length}):\n`);
                for (const ep of episodes) {
                    process.stdout.write(`  - ${ep.id} | ${ep.title || `第${ep.episodeNumber || ""}集`} | ${ep.status || "-"}\n`);
                }
            }
        });
        return;
    }
    if (sub === "start" || sub === "pause") {
        const id = positionals[0];
        if (!id) throw new Error(`用法: linghua drama ${sub} <dramaId>`);
        const data = await apiRequest(auth, `/api/linghua/cli/dramas/${encodeURIComponent(id)}/${sub}`, { method: "POST" });
        printOutput(data, asJson, () => {
            process.stdout.write(`已执行短剧 ${sub}: ${id}\n`);
        });
        return;
    }
    if (sub === "retry") {
        const id = positionals[0];
        if (!id) throw new Error("用法: linghua drama retry <dramaId> [--scope all]");
        const data = await apiRequest(auth, `/api/linghua/cli/dramas/${encodeURIComponent(id)}/retry-failed`, {
            method: "POST",
            jsonBody: { scope: flags.scope ? String(flags.scope) : "all" },
        });
        printOutput(data, asJson, () => {
            process.stdout.write(`已重试短剧失败任务: ${id}\n`);
        });
        return;
    }
    if (sub === "delete") {
        const id = positionals[0];
        if (!id) throw new Error("用法: linghua drama delete <dramaId>");
        const data = await apiRequest(auth, `/api/linghua/cli/dramas/${encodeURIComponent(id)}`, { method: "DELETE" });
        printOutput(data, asJson, () => {
            process.stdout.write(`已删除短剧: ${id}\n`);
        });
        return;
    }
    if (sub === "jobs") {
        const id = positionals[0];
        if (!id) throw new Error("用法: linghua drama jobs <dramaId> [--limit 40]");
        const qs = flags.limit ? `?limit=${encodeURIComponent(String(flags.limit))}` : "";
        const data = await apiRequest(auth, `/api/linghua/cli/dramas/${encodeURIComponent(id)}/jobs${qs}`);
        printOutput(data, asJson, (resp) => {
            const jobs = resp.jobs || [];
            if (!jobs.length) {
                process.stdout.write("暂无短剧流水线任务。\n");
                return;
            }
            for (const job of jobs) {
                process.stdout.write(`${job.id} | ${job.kind || job.type || "-"} | ${job.status || "-"} | ${job.error || ""}\n`);
            }
        });
        return;
    }
    if (sub === "episode") {
        const [action, dramaId, episodeId] = positionals;
        if (action === "add") {
            if (!dramaId) throw new Error('用法: linghua drama episode add <dramaId> --title "<集名>" [--text "..." | --file <ep.txt>]');
            const text = readOptionalTextInput(flags) || "";
            const data = await apiRequest(auth, `/api/linghua/cli/dramas/${encodeURIComponent(dramaId)}/episodes`, {
                method: "POST",
                jsonBody: {
                    title: String(flags.title || "新分集"),
                    text,
                    sourceFormat: flags.format ? String(flags.format) : undefined,
                },
            });
            printOutput(data, asJson, () => {
                process.stdout.write(`已新增剧集到短剧 ${dramaId}\n`);
            });
            return;
        }
        if (action === "get") {
            if (!dramaId || !episodeId) throw new Error("用法: linghua drama episode get <dramaId> <episodeId或集号>");
            const data = await apiRequest(auth, `/api/linghua/cli/dramas/${encodeURIComponent(dramaId)}/episodes/${encodeURIComponent(episodeId)}`);
            printOutput(data, asJson, (resp) => {
                process.stdout.write(`剧集: ${resp.episode?.title || episodeId} (${resp.episode.id}) | 状态: ${resp.episode?.status || "-"}\n`);
                const shots = resp.shots || [];
                if (shots.length) {
                    process.stdout.write(`镜头数: ${shots.length}\n`);
                    for (const s of shots) {
                        process.stdout.write(`  - ${s.id} | ${s.speaker || "-"}: ${String(s.dialogue || s.action || "").slice(0, 60)}\n`);
                    }
                }
            });
            return;
        }
        if (action === "approve") {
            if (!dramaId || !episodeId) throw new Error("用法: linghua drama episode approve <dramaId> <episodeId>");
            const data = await apiRequest(auth, `/api/linghua/cli/dramas/${encodeURIComponent(dramaId)}/episodes/${encodeURIComponent(episodeId)}/approve`, {
                method: "POST",
                jsonBody: {},
            });
            printOutput(data, asJson, () => {
                process.stdout.write(`已审核通过剧集: ${episodeId}\n`);
            });
            return;
        }
        throw new Error(`未知 drama episode 子命令: ${action || "(空)"}（支持 add / get / approve）`);
    }
    if (sub === "shot") {
        const [action, dramaId, targetId] = positionals;
        if (action === "add") {
            if (!dramaId || !targetId) throw new Error("用法: linghua drama shot add <dramaId> <episodeId>");
            const data = await apiRequest(auth, `/api/linghua/cli/dramas/${encodeURIComponent(dramaId)}/episodes/${encodeURIComponent(targetId)}/shots`, { method: "POST" });
            printOutput(data, asJson, (resp) => {
                process.stdout.write(`已新增镜头: ${resp.shot?.id || "-"}\n`);
            });
            return;
        }
        if (action === "edit") {
            if (!dramaId || !targetId) throw new Error("用法: linghua drama shot edit <dramaId> <shotId> [--speaker ...] [--dialogue ...] [--action ...] [--camera ...] [--image-prompt ...] [--video-prompt ...]");
            const body = {
                speaker: flags.speaker !== undefined ? String(flags.speaker) : undefined,
                dialogue: flags.dialogue !== undefined ? String(flags.dialogue) : undefined,
                action: flags.action !== undefined ? String(flags.action) : undefined,
                shotSize: flags["shot-size"] !== undefined ? String(flags["shot-size"]) : undefined,
                camera: flags.camera !== undefined ? String(flags.camera) : undefined,
                imagePrompt: flags["image-prompt"] !== undefined ? String(flags["image-prompt"]) : undefined,
                videoPrompt: flags["video-prompt"] !== undefined ? String(flags["video-prompt"]) : undefined,
                transition: flags.transition !== undefined ? String(flags.transition) : undefined,
                durationSeconds: flags.duration !== undefined ? Number(flags.duration) : undefined,
            };
            const data = await apiRequest(auth, `/api/linghua/cli/dramas/${encodeURIComponent(dramaId)}/shots/${encodeURIComponent(targetId)}`, {
                method: "PATCH",
                jsonBody: body,
            });
            printOutput(data, asJson, () => {
                process.stdout.write(`已更新镜头: ${targetId}\n`);
            });
            return;
        }
        if (action === "delete") {
            if (!dramaId || !targetId) throw new Error("用法: linghua drama shot delete <dramaId> <shotId>");
            const data = await apiRequest(auth, `/api/linghua/cli/dramas/${encodeURIComponent(dramaId)}/shots/${encodeURIComponent(targetId)}`, { method: "DELETE" });
            printOutput(data, asJson, () => {
                process.stdout.write(`已删除镜头: ${targetId}\n`);
            });
            return;
        }
        throw new Error(`未知 drama shot 子命令: ${action || "(空)"}（支持 add / edit / delete）`);
    }
    if (sub === "cast") {
        const [action, dramaId, castId, extraArg] = positionals;
        if (action === "list") {
            if (!dramaId) throw new Error("用法: linghua drama cast list <dramaId> [--kind character|scene|prop]");
            const query = flags.kind ? `?kind=${encodeURIComponent(flags.kind)}` : "";
            const data = await apiRequest(auth, `/api/linghua/cli/dramas/${encodeURIComponent(dramaId)}/cast${query}`);
            printOutput(data, asJson, (resp) => {
                const items = resp.cast || [];
                if (!items.length) {
                    process.stdout.write("暂无角色/场景/道具设定。\n");
                    return;
                }
                for (const item of items) {
                    process.stdout.write(`${item.id} | [${item.kind}] ${item.name} | ${String(item.appearance || item.description || "").slice(0, 60)}\n`);
                }
            });
            return;
        }
        if (action === "add") {
            if (!dramaId || !flags.name) throw new Error('用法: linghua drama cast add <dramaId> --kind character|scene|prop --name "<名称>" [--appearance "..."] [--description "..."] [--image-prompt "..."]');
            const data = await apiRequest(auth, `/api/linghua/cli/dramas/${encodeURIComponent(dramaId)}/cast`, {
                method: "POST",
                jsonBody: {
                    kind: String(flags.kind || "character"),
                    name: String(flags.name),
                    appearance: flags.appearance ? String(flags.appearance) : "",
                    description: flags.description ? String(flags.description) : "",
                    imagePrompt: flags["image-prompt"] ? String(flags["image-prompt"]) : "",
                },
            });
            printOutput(data, asJson, (resp) => {
                process.stdout.write(`已创建设定: ${resp.cast?.name || flags.name} (id=${resp.cast?.id || "-"})\n`);
            });
            return;
        }
        if (action === "edit") {
            if (!dramaId || !castId) throw new Error("用法: linghua drama cast edit <dramaId> <castId> [--name ...] [--appearance ...] [--description ...] [--image-prompt ...]");
            const data = await apiRequest(auth, `/api/linghua/cli/dramas/${encodeURIComponent(dramaId)}/cast/${encodeURIComponent(castId)}`, {
                method: "PATCH",
                jsonBody: {
                    name: flags.name !== undefined ? String(flags.name) : undefined,
                    appearance: flags.appearance !== undefined ? String(flags.appearance) : undefined,
                    description: flags.description !== undefined ? String(flags.description) : undefined,
                    imagePrompt: flags["image-prompt"] !== undefined ? String(flags["image-prompt"]) : undefined,
                },
            });
            printOutput(data, asJson, () => {
                process.stdout.write(`已更新设定: ${castId}\n`);
            });
            return;
        }
        if (action === "set-image") {
            const ref = extraArg || (Array.isArray(flags.ref) ? flags.ref[0] : flags.ref);
            if (!dramaId || !castId || !ref) throw new Error("用法: linghua drama cast set-image <dramaId> <castId> <本地图片路径或resourceId>");
            const resourceId = await resolveSingleResource(auth, ref, "image", asJson);
            const data = await apiRequest(auth, `/api/linghua/cli/dramas/${encodeURIComponent(dramaId)}/cast/${encodeURIComponent(castId)}/image`, {
                method: "PUT",
                jsonBody: { resourceId },
            });
            printOutput(data, asJson, () => {
                process.stdout.write(`已为设定 ${castId} 绑定参考图 resourceId=${resourceId}\n`);
            });
            return;
        }
        throw new Error(`未知 drama cast 子命令: ${action || "(空)"}（支持 list / add / edit / set-image）`);
    }
    throw new Error(`未知 drama 子命令: ${sub}`);
}

function safeJoinUnder(baseDir, relPath) {
    const cleaned = String(relPath || "").replace(/\\/g, "/").replace(/^\/+/, "");
    const resolvedBase = path.resolve(baseDir);
    const target = path.resolve(resolvedBase, cleaned);
    if (target !== resolvedBase && !target.startsWith(resolvedBase + path.sep)) {
        throw new Error(`拒绝写入越界路径: ${relPath}`);
    }
    return target;
}

const SKILL_TARGETS = ["agents", "claude", "codex", "cursor"];
const SKILL_FILES = {
    "SKILL.md": "skill.md",
    "scripts/linghua.mjs": "cli.mjs",
    "references/api.md": "api.md",
};

function skillDestinations(target, checking) {
    const selected = String(target || "").toLowerCase();
    if (selected && selected !== "all" && !SKILL_TARGETS.includes(selected)) {
        throw new Error("不支持的 target，可选 all、agents、claude、codex 或 cursor");
    }
    let names = SKILL_TARGETS;
    if (selected && selected !== "all") names = [selected];
    if (!selected && !checking) names = ["agents", "claude"];
    return names.map((name) => ({
        target: name,
        path: path.join(os.homedir(), "." + name, "skills", "linghua-tv", "SKILL.md"),
    }));
}

function skillVersion(text) {
    const header = /^---\n([\s\S]*?)\n---(?:\n|$)/.exec(text);
    return header?.[1].match(/^  version: "(\d+\.\d+\.\d+)"$/m)?.[1] || null;
}

async function downloadBuiltinSkill(url) {
    const files = {};
    await Promise.all(Object.entries(SKILL_FILES).map(async ([name, asset]) => {
        const res = await apiRequest({ url }, `/api/linghua/cli/download/${asset}`, { raw: true, allowAnonymous: true });
        files[name] = (await res.text()).replace(/\r\n/g, "\n");
    }));
    const version = skillVersion(files["SKILL.md"]);
    if (!version) throw new Error("站点提供的内置 Skill 缺少版本信息");
    if (!files["scripts/linghua.mjs"].startsWith("#!/usr/bin/env node") || !files["references/api.md"].startsWith("# ")) {
        throw new Error("站点提供的内置 Skill 脚本或 API 文档格式异常");
    }
    return { files, version };
}

function inspectSkill(dest, site) {
    const missingFiles = [];
    const modifiedFiles = [];
    let installedVersion = null;
    for (const name of Object.keys(SKILL_FILES)) {
        const file = path.join(path.dirname(dest.path), name);
        let text;
        try {
            text = fs.readFileSync(file, "utf8").replace(/\r\n/g, "\n");
        } catch (err) {
            if (err.code !== "ENOENT") throw err;
            missingFiles.push(name);
            continue;
        }
        if (name === "SKILL.md") installedVersion = skillVersion(text);
        if (site && text !== site.files[name]) modifiedFiles.push(name);
    }
    let status;
    if (missingFiles.includes("SKILL.md")) status = "missing";
    else if (missingFiles.length) status = "incomplete";
    else if (!installedVersion) status = "unversioned";
    else if (!site) status = "unchecked";
    else if (installedVersion === site.version) status = modifiedFiles.length ? "modified" : "current";
    else status = installedVersion.localeCompare(site.version, "en", { numeric: true }) < 0 ? "outdated" : "newer";
    return { ...dest, installedVersion, status, missingFiles, modifiedFiles: site ? modifiedFiles : null };
}

function installBuiltinSkill(destinations, site, force) {
    const targets = destinations.map((dest) => inspectSkill(dest, site));
    const conflicts = targets.filter((row) => row.modifiedFiles.length);
    if (conflicts.length && !force) {
        const steps = conflicts.map(({ target, modifiedFiles }) =>
            `${target} (${modifiedFiles.join(", ")})：linghua skill status --target ${target}，确认覆盖后执行 linghua skill install-self --target ${target} --force`);
        throw new Error(`已有 Skill 文件与站点不同，未写入任何文件。请先核对并备份本地修改。\n${steps.join("\n")}`);
    }
    const writes = [];
    for (const row of targets) {
        for (const name of [...row.missingFiles, ...row.modifiedFiles]) {
            const file = path.join(path.dirname(row.path), name);
            const parent = fs.lstatSync(path.dirname(file), { throwIfNoEntry: false });
            const existing = fs.lstatSync(file, { throwIfNoEntry: false });
            if ((parent && !parent.isDirectory()) || (existing && (!existing.isFile() || existing.nlink > 1))) {
                throw new Error(`无法安装，目标是链接或类型异常：${file}`);
            }
            writes.push({ file, name, replace: row.modifiedFiles.includes(name) });
        }
    }
    for (const { file, name, replace } of writes) {
        fs.mkdirSync(path.dirname(file), { recursive: true });
        fs.writeFileSync(file, site.files[name], { flag: replace ? "w" : "wx" });
    }
    return targets.map((row) => row.path);
}

async function handleSkill(sub, positionals, flags) {
    const auth = resolveAuth(flags);
    const asJson = Boolean(flags.json);
    if (sub === "status") {
        const destinations = skillDestinations(flags.target, true);
        let site;
        if (!flags.offline) {
            try {
                site = await downloadBuiltinSkill(auth.url);
            } catch (err) {
                throw new Error(`无法检查站点版本：${err.message}。可用 --offline 仅查看本地安装。`);
            }
        }
        const targets = destinations.map((dest) => inspectSkill(dest, site));
        printOutput({ cliVersion: CLI_VERSION, siteVersion: site?.version || null, targets }, asJson, (report) => {
            const labels = {
                current: "与站点一致", outdated: "可更新", newer: "高于站点版本", modified: "与站点同版本但内容不同",
                missing: "未安装", incomplete: "安装不完整", unversioned: "缺少版本信息", unchecked: "离线，未比对版本",
            };
            process.stdout.write(`CLI ${report.cliVersion} · 站点 Skill ${report.siteVersion || "未查询"}\n`);
            for (const row of report.targets) {
                process.stdout.write(`${row.target}: ${labels[row.status]} ${row.installedVersion || ""} (${row.path})\n`);
                if (row.missingFiles.length) process.stdout.write(`  缺少：${row.missingFiles.join(", ")}\n`);
                if (row.modifiedFiles?.length) process.stdout.write(`  与站点不同：${row.modifiedFiles.join(", ")}\n`);
                if (row.modifiedFiles?.length || row.missingFiles.length) {
                    const action = row.modifiedFiles?.length ? "核对并备份后可覆盖" : "安装或补全";
                    process.stdout.write(`  ${action}：linghua skill install-self --target ${row.target}${row.modifiedFiles?.length ? " --force" : ""}\n`);
                }
            }
        });
        return;
    }
    if (sub === "install-self") {
        if (flags.force !== undefined && flags.force !== true) throw new Error("--force 不接受参数，仅在确认覆盖时使用");
        const destinations = skillDestinations(flags.target, false);
        const site = await downloadBuiltinSkill(auth.url);
        const installed = installBuiltinSkill(destinations, site, flags.force);
        printOutput({ installed, version: site.version }, asJson, ({ installed: files }) => {
            for (const f of files) {
                process.stdout.write(`已安装 Agent Skill: ${f}\n`);
            }
        });
        return;
    }
    if (sub === "list" || !sub) {
        const params = new URLSearchParams();
        params.set("scope", String(flags.scope || "public"));
        params.set("page", String(flags.page || 1));
        params.set("pageSize", String(flags.limit || 20));
        if (flags.q) params.set("search", String(flags.q));
        const data = await apiRequest(auth, `/api/linghua/cli/skills?${params.toString()}`);
        printOutput(data, asJson, (resp) => {
            const items = resp.items || [];
            if (!items.length) {
                process.stdout.write("未找到技能。\n");
                return;
            }
            for (const item of items) {
                const sid = item.skillId || item.id || "-";
                const sname = item.skillName || item.name || "未命名技能";
                process.stdout.write(`${sid} | ${sname} | ${item.description || ""}\n`);
            }
        });
        return;
    }
    if (sub === "get") {
        const id = positionals[0];
        if (!id) throw new Error("用法: linghua skill get <skillId>");
        const data = await apiRequest(auth, `/api/linghua/cli/skills/${encodeURIComponent(id)}`);
        printOutput(data, asJson, (resp) => {
            const sid = resp.skill?.skillId || resp.skill?.id || id;
            const sname = resp.skill?.skillName || resp.skill?.name || sid;
            process.stdout.write(`# ${sname} (${sid})\n`);
            if (resp.skill?.description) process.stdout.write(`${resp.skill.description}\n`);
            process.stdout.write("\n" + (resp.skillMd || "(无 SKILL.md 内容)") + "\n");
        });
        return;
    }
    if (sub === "pull") {
        const id = positionals[0];
        if (!id) throw new Error("用法: linghua skill pull <skillId> [--dir <targetDir>]");
        const data = await apiRequest(auth, `/api/linghua/cli/skills/${encodeURIComponent(id)}/bundle`);
        const bundle = data.bundle;
        const slug = String(bundle?.skillName || bundle?.skill?.skillName || bundle?.skill?.name || id).toLowerCase().replace(/[^a-z0-9\u4e00-\u9fa5_-]+/gi, "-").replace(/^-+|-+$/g, "") || id;
        const outDir = path.resolve(String(flags.dir || path.join(os.homedir(), ".agents", "skills", slug)));
        fs.mkdirSync(outDir, { recursive: true });
        const written = [];
        const files = bundle?.files || [];
        if (files.length > 0) {
            for (const file of files) {
                const dest = safeJoinUnder(outDir, file.path);
                fs.mkdirSync(path.dirname(dest), { recursive: true });
                if (file.encoding === "base64") {
                    fs.writeFileSync(dest, Buffer.from(file.content || "", "base64"));
                } else {
                    fs.writeFileSync(dest, String(file.content || ""), "utf8");
                }
                written.push(dest);
            }
        } else {
            const detail = await apiRequest(auth, `/api/linghua/cli/skills/${encodeURIComponent(id)}`);
            const dest = path.join(outDir, "SKILL.md");
            fs.writeFileSync(dest, detail.skillMd || "", "utf8");
            written.push(dest);
        }
        printOutput({ dir: outDir, files: written }, asJson, (r) => {
            process.stdout.write(`已拉取技能到 ${r.dir} (${r.files.length} 个文件)\n`);
        });
        return;
    }
    throw new Error(`未知 skill 子命令: ${sub}`);
}

function printHelp() {
    process.stdout.write(`LingHuaTV External CLI v${CLI_VERSION}

用法:
  linghua <command> [subcommand] [options]

认证与状态:
  linghua auth login --url <origin> --token <lhtv_...>   保存并验证接入密钥
  linghua auth status | whoami                           查看当前账号、积分与模型概览
  linghua auth logout                                    清除本地凭证

模型与生成:
  linghua models [--type image|video|text|audio] [--q <词>] [--channel <channelId>]
  linghua models get <modelId> [--channel <channelId>]   查看指定模型的参数、能力与计价
  linghua image "<prompt>" [--model <key>] [--ratio 16:9] [--resolution 2K] [--ref <file|resId>] [--out <file>]
  linghua video "<prompt>" [--model <key>] [--ratio 16:9] [--duration 5] [--quality 1080p] [--audio] [--ref <file|resId>] [--out <file>]
  linghua text "<prompt>" [--model <key>] [--system "..."]
  linghua audio "<prompt>" [--model <key>] [--voice <name>] [--out <file>]

任务管理:
  linghua task list [--active] [--limit 20]              查看最近任务
  linghua task get <taskId> [--wait [--timeout 10m] [--interval 3s]] [--out <file>]
  linghua task cancel <taskId>                           取消排队或运行中的任务

生成命令与 task get --wait 的等待参数（单位 ms/s/m/h）:
  --timeout <时长>       仅限制轮询等待时间，默认不限。超时后用原任务 ID 继续查询，请勿重复提交
  --interval <时长>      轮询间隔，默认 2.5s，最短 1s

素材与画布:
  linghua asset list [--kind image|video|audio] [--q <词>]
  linghua asset upload <filePath> [--kind image|video|audio]
  linghua asset download <resourceId> --out <filePath>
  linghua resource list [--kind image|video|audio|file] [--page 1] [--limit 20]   查询云端文件，含未加入素材库的文件
  linghua resource get <resourceId>   查看文件状态、大小、尺寸和时长
  linghua canvas list [--q <标题关键词>] [--page <页码>] [--limit <每页条数，最多50>]
  linghua canvas create "<名称>" | delete <canvasId>
  linghua canvas get <canvasId> [--mode summary|full 或 --node <nodeId>] [--out <file.json>]
  linghua canvas batch <canvasId> --file <batch.json>  文件包含 expectedRevision 和 1–25 项 operations
  linghua canvas add-node <canvasId> --type text|image|video|audio|script|frame [--title "..."] [--content "..."] [--prompt "..."] [--ref <file|resId>] [--from <nodeId>]
  linghua canvas edit-node <canvasId> <nodeId> [--title "..."] [--content "..."] [--prompt "..."] [--ref <file|resId>] [--x N] [--y N]
  linghua canvas delete-node <canvasId> <nodeId>
  linghua canvas connect <canvasId> <fromNodeId> <toNodeId>
  linghua canvas disconnect <canvasId> <connectionId>

短剧项目:
  linghua drama list [--q <词>] [--status <状态>]
  linghua drama create "<名称>" [--text "<正文>" | --file <story.txt>] [--format novel|script|storyboard] [--start]
  linghua drama get <dramaId> | start <dramaId> | pause <dramaId> | retry <dramaId> | jobs <dramaId> | delete <dramaId>
  linghua drama episode add <dramaId> --title "<集名>" [--text "..." | --file <ep.txt>]
  linghua drama episode get <dramaId> <episodeId或从1开始的集号> | approve <dramaId> <episodeId>
  linghua drama shot add <dramaId> <episodeId> | edit <dramaId> <shotId> [--speaker ...] [--dialogue ...] [--image-prompt ...] [--video-prompt ...] | delete <dramaId> <shotId>
  linghua drama cast list <dramaId> [--kind character|scene|prop]
  linghua drama cast add <dramaId> --kind character|scene|prop --name "<名称>" | edit <dramaId> <castId> | set-image <dramaId> <castId> <file|resId>

技能同步:
  linghua skill list [--scope public|mine|added] [--q <词>]
  linghua skill get <skillId>                            读取平台技能 SKILL.md
  linghua skill pull <skillId> [--dir <dir>]             拉取平台技能包到本地目录
  linghua skill install-self [--target all|claude|agents|codex|cursor] [--force]
    补全 SKILL.md、scripts/linghua.mjs、references/api.md。先核对并备份，确认覆盖这三个文件时才加 --force
  linghua skill status [--target all|claude|agents|codex|cursor] [--offline]   只读检查内置 Skill 安装与版本

全局参数:
  --json                 输出标准 JSON（供 Claude Code / Codex / Cursor 等 Agent 解析）
  --url <origin>         临时覆盖服务地址（也可设环境变量 LINGHUA_URL）
  --token <lhtv_...>     临时覆盖密钥（也可设环境变量 LINGHUA_TOKEN）
  --no-wait              提交生成任务后立即返回任务 ID，不等待完成
`);
}

async function main() {
    const { positionals, flags } = parseArgs(process.argv.slice(2));
    if (flags.version) {
        process.stdout.write(`${CLI_VERSION}\n`);
        return;
    }
    const [cmd, sub, ...rest] = positionals;
    if (!cmd || flags.help) {
        printHelp();
        return;
    }
    switch (cmd) {
        case "auth":
            await handleAuth(sub || "status", flags);
            break;
        case "whoami":
            await handleAuth("status", flags);
            break;
        case "models":
            await handleModels(sub, rest, flags);
            break;
        case "image":
        case "video":
        case "text":
        case "audio":
            await handleGenerate(cmd, [sub, ...rest].filter(Boolean), flags);
            break;
        case "task":
        case "tasks":
            await handleTask(sub, rest, flags);
            break;
        case "asset":
        case "assets":
            await handleAsset(sub, rest, flags);
            break;
        case "resource":
        case "resources":
            await handleResource(sub, rest, flags);
            break;
        case "canvas":
        case "canvases":
            await handleCanvas(sub, rest, flags);
            break;
        case "drama":
        case "dramas":
            await handleDrama(sub, rest, flags);
            break;
        case "skill":
        case "skills":
            await handleSkill(sub, rest, flags);
            break;
        default:
            throw new Error(`未知命令: ${cmd}（运行 linghua --help 查看帮助）`);
    }
}

main().catch((err) => {
    const message = err instanceof Error ? err.message : String(err);
    if (process.argv.includes("--json")) {
        const { reason, taskId, status, resumeCommand } = err;
        const details = reason === "wait_timeout" ? { reason, taskId, status, resumeCommand } : {};
        process.stdout.write(JSON.stringify({ error: message, ...details }, null, 2) + "\n");
    } else {
        process.stderr.write(`[linghua] 错误: ${message}\n`);
    }
    process.exit(1);
});
