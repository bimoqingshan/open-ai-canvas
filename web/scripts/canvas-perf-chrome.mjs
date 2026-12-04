import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

const origin = new URL(process.env.CANVAS_PERF_ORIGIN || "http://127.0.0.1:38089");
assert.equal(origin.origin, origin.href.slice(0, -1), "Use an origin with no path or credentials");
assert(["localhost", "127.0.0.1", "[::1]"].includes(origin.hostname), "Use an isolated local backend and frontend");
const counts = (process.env.CANVAS_PERF_COUNTS || "0,24,100").split(",").map(Number);
assert(counts.every((count) => Number.isInteger(count) && count >= 0 && count <= 300));
const dpr = Number(process.env.CANVAS_PERF_DPR || 2);
const maxFrame = Number(process.env.CANVAS_PERF_MAX_P95_MS || 0);
const withConnections = process.env.CANVAS_PERF_NO_EDGES !== "1";
assert(Number.isFinite(dpr) && dpr >= 1 && Number.isFinite(maxFrame) && maxFrame >= 0);

const chromePath = [process.env.CHROME_BIN, "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", "/usr/bin/google-chrome", "/usr/bin/chromium"].find((path) => path && existsSync(path));
assert(chromePath, "Set CHROME_BIN to a Chrome or Chromium executable");
const root = fileURLToPath(new URL("../../", import.meta.url));
const tempDir = join(root, ".local/tmp");
mkdirSync(tempDir, { recursive: true });
const runDir = mkdtempSync(join(tempDir, "canvas-chrome-"));
const wait = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
const scenarios = [];
let cookie = "";
let chrome;
let ws;

async function api(method, path, body) {
    const form = body instanceof FormData;
    const response = await fetch(new URL(`/api${path}`, origin), {
        method,
        headers: { ...(cookie ? { Cookie: cookie } : {}), ...(body && !form ? { "Content-Type": "application/json" } : {}) },
        body: form ? body : body ? JSON.stringify(body) : undefined,
        signal: AbortSignal.timeout(20_000),
    });
    const envelope = await response.json();
    assert(response.ok && envelope.code === 0, `${method} ${path}: ${response.status} ${envelope.msg || ""}`);
    return { data: envelope.data, cookie: response.headers.get("set-cookie")?.split(";")[0] };
}

async function seed() {
    const password = process.env.CANVAS_PERF_PASSWORD;
    assert(password, "Set CANVAS_PERF_PASSWORD for the local canvas-perf account");
    const register = process.env.CANVAS_PERF_REGISTER === "1";
    ({ cookie } = await api("POST", register ? "/auth/register" : "/auth/login", { username: "canvas-perf", password, ...(register ? { acceptedTerms: true } : {}) }));
    assert(cookie, "The local test login did not return a session");
    const assets = ["hero-day.webp", "hero-night.webp", "assets-empty-1.webp", "assets-empty-2.webp", "assets-empty-3.webp"];
    const images = [];
    if (counts.some(Boolean)) {
        for (const theme of ["yunhe-xianguan", "longying-ink"]) {
            for (const asset of theme === "longying-ink" ? ["hero.webp", ...assets.slice(2)] : assets) {
                const form = new FormData();
                form.set("file", Bun.file(join(root, "web/public/themes", theme, asset)), `${theme}-${asset}`);
                form.set("kind", "image");
                const {
                    data: { resource },
                } = await api("POST", "/resources", form);
                const storageKey = `resource:${resource.id}`;
                const assetId = `perf-${randomUUID()}`;
                await api("PUT", `/assets/${assetId}`, {
                    asset: { id: assetId, kind: "image", title: asset, coverUrl: "", tags: [], data: { storageKey, dataUrl: "", width: resource.width || 0, height: resource.height || 0, bytes: resource.size, mimeType: resource.mimeType } },
                });
                images.push({ assetId, storageKey });
            }
        }
        const requests = images.map(({ storageKey }) => ({ resourceId: storageKey.slice(9), purpose: "display", variant: "thumbnail" }));
        for (let attempt = 0; attempt < 20; attempt++) {
            const { data } = await api("POST", "/resources/access", requests);
            assert(
                data.items.every((item) => item.access),
                "A fixture image did not resolve through resource access",
            );
            if (!data.items.some(({ access }) => access.fallbackReason === "thumbnail_processing")) break;
            assert(attempt < 19, "Fixture thumbnails did not finish generating");
            await wait(500);
        }
    }

    for (const [count, cache] of counts.flatMap((count) => [
        [count, "cold"],
        [count, "warm"],
    ])) {
        const id = `perf-${randomUUID()}`;
        const operations = [{ type: "create_canvas", id, patch: { title: `Canvas performance ${count}`, showImageInfo: false } }];
        const columns = count <= 24 ? 6 : 10;
        for (let index = 0; index < count; index++) {
            const image = images[index % images.length];
            const video = index % 4 === 3;
            operations.push({
                type: "create_node",
                node: {
                    id: `sample-${index}`,
                    type: video ? "video" : "image",
                    title: `Sample ${index + 1}`,
                    position: { x: -2160 + (index % columns) * 760, y: -1270 + Math.floor(index / columns) * 506 },
                    width: 680,
                    height: 382,
                    metadata: video ? { content: "/home-banner/studio-feature-wide.mp4", videoPreview: { storageKey: image.storageKey }, manualSize: true } : { storageKey: image.storageKey, assetId: image.assetId, manualSize: true },
                },
            });
            if (withConnections && index > columns && (index % 3 !== 0 || count > 24)) {
                operations.push({ type: "create_connection", connection: { id: `edge-${index}`, fromNodeId: `sample-${index - columns}`, toNodeId: `sample-${index}` } });
            }
        }
        scenarios.push({ id, count, cache });
        for (let offset = 0; offset < operations.length; offset += 100) {
            await api("PATCH", `/canvas-projects/${id}/operations`, { mutationId: randomUUID(), operations: operations.slice(offset, offset + 100) });
        }
    }
}

async function activateChrome() {
    const args = ["--headless=new", "--remote-debugging-port=0", `--user-data-dir=${runDir}`, "--no-first-run", "--no-default-browser-check", "about:blank"];
    if (process.platform === "linux") args.unshift("--disable-dev-shm-usage");
    chrome = spawn(chromePath, args, { stdio: "ignore" });
    const portFile = join(runDir, "DevToolsActivePort");
    for (let i = 0; !existsSync(portFile) && i < 100; i++) await wait(100);
    const port = Number(readFileSync(portFile, "utf8").split("\n")[0]);
    const targets = await (await fetch(`http://127.0.0.1:${port}/json/list`)).json();
    ws = new WebSocket(targets.find((target) => target.type === "page").webSocketDebuggerUrl);
    await new Promise((resolve, reject) => {
        ws.addEventListener("open", resolve, { once: true });
        ws.addEventListener("error", reject, { once: true });
    });
    const pending = new Map();
    let id = 0;
    let onTraceEvent;
    ws.addEventListener("message", (event) => {
        const packet = JSON.parse(event.data);
        if (packet.id) pending.get(packet.id)?.(packet);
        else onTraceEvent?.(packet);
    });
    const send = (method, params = {}) =>
        new Promise((resolve, reject) => {
            const next = ++id;
            const timer = setTimeout(() => {
                pending.delete(next);
                reject(new Error(`CDP timeout: ${method}`));
            }, 20_000);
            pending.set(next, (packet) => {
                clearTimeout(timer);
                pending.delete(next);
                if (packet.error) reject(new Error(`${method}: ${packet.error.message}`));
                else resolve(packet.result);
            });
            ws.send(JSON.stringify({ id: next, method, params }));
        });
    await send("Network.enable");
    await send("Page.enable");
    ws.addEventListener("message", (event) => {
        const packet = JSON.parse(event.data);
        if (packet.method === "Page.javascriptDialogOpening" && packet.params.type === "beforeunload") {
            // Only this script's disposable canvas is open in this profile.
            void send("Page.handleJavaScriptDialog", { accept: true }).catch((error) => console.error(error.message));
        }
    });
    const split = cookie.indexOf("=");
    await send("Network.setCookie", { name: cookie.slice(0, split), value: cookie.slice(split + 1), url: origin.origin, httpOnly: true });
    await send("Emulation.setDeviceMetricsOverride", { width: 1440, height: 1000, deviceScaleFactor: dpr, mobile: false });
    const trace = async (context, gesture) => {
        const events = new Map();
        const complete = Promise.withResolvers();
        onTraceEvent = ({ method, params }) => {
            if (method === "Tracing.tracingComplete") complete.resolve();
            if (method !== "Tracing.dataCollected") return;
            for (const event of params.value) {
                if (event.ph !== "X" || !["Layout", "Paint", "RasterTask", "Decode Image", "ImageDecodeTask"].includes(event.name)) continue;
                const current = events.get(event.name) || { count: 0, ms: 0 };
                current.count++;
                current.ms += event.dur / 1000;
                events.set(event.name, current);
            }
        };
        await send("Tracing.start", { categories: "devtools.timeline,disabled-by-default-devtools.timeline,disabled-by-default-devtools.timeline.frame", transferMode: "ReportEvents" });
        try {
            return await gesture();
        } finally {
            await send("Tracing.end");
            const timer = setTimeout(() => complete.reject(new Error("Chrome trace did not finish")), 10_000);
            try {
                await complete.promise;
            } finally {
                clearTimeout(timer);
                onTraceEvent = null;
            }
            console.log(JSON.stringify({ ...context, trace: Object.fromEntries([...events].map(([name, event]) => [name, { count: event.count, ms: Number(event.ms.toFixed(1)) }])) }));
        }
    };
    return { send, trace };
}

async function evaluate(send, expression) {
    const result = await send("Runtime.evaluate", { expression, returnByValue: true, awaitPromise: true });
    assert(!result.exceptionDetails, result.exceptionDetails?.exception?.description || result.exceptionDetails?.text);
    return result.result.value;
}

async function measure({ send, trace }, { id, count, cache }) {
    const url = new URL(`/canvas/${id}`, origin).href;
    const navigation = await send("Page.navigate", { url });
    assert(!navigation.errorText, navigation.errorText);
    await wait(1000);
    await evaluate(
        send,
        `new Promise((resolve, reject) => {
        const deadline = performance.now() + 15000;
        const poll = () => {
            const zoomControls = document.querySelector('.canvas-zoom-controls');
            const toggle = zoomControls?.querySelector('[aria-label="精确缩放"]') || [...(zoomControls?.querySelectorAll('button') || [])].find((button) => button.textContent.trim() === '100%');
            if (toggle && document.querySelector('[data-canvas-viewport]')) {
                toggle.click();
                const select = () => {
                    const quarter = [...zoomControls.querySelectorAll('button')].find((button) => button.textContent.trim() === '25%');
                    if (quarter) { quarter.click(); resolve(true); }
                    else if (performance.now() > deadline) reject(new Error('25% zoom control did not open'));
                    else requestAnimationFrame(select);
                };
                requestAnimationFrame(select);
            } else if (performance.now() > deadline) reject(new Error('Canvas zoom control unavailable: ' + location.pathname));
            else requestAnimationFrame(poll);
        };
        requestAnimationFrame(poll);
    })`,
    );
    await wait(1400);
    if (cache === "cold") await send("Network.clearBrowserCache");
    await send("Page.reload");
    await wait(500);
    await evaluate(
        send,
        `new Promise((resolve, reject) => {
        const deadline = performance.now() + 15000;
        const poll = () => {
            const viewport = document.querySelector('[data-canvas-viewport]');
            if (viewport?.style.getPropertyValue('--canvas-committed-scale') === '0.25' && (${count} === 0 || document.querySelector('[data-node-id="sample-0"]'))) resolve(true);
            else if (performance.now() > deadline) reject(new Error('Expected the real /canvas/:id editor at 25%: ' + location.pathname));
            else requestAnimationFrame(poll);
        };
        requestAnimationFrame(poll);
    })`,
    );
    const [x, y] = await evaluate(
        send,
        `(() => {
        const el = document.querySelector('[data-canvas-viewport]');
        const r = el.getBoundingClientRect();
        const point = [[.64,.71],[.60,.71],[.56,.71],[.54,.6],[.7,.64],[.55,.8]].map(([fx, fy]) => [Math.round(r.x + r.width * fx), Math.round(r.y + r.height * fy)]).find(([x, y]) => {
            const target = document.elementFromPoint(x, y);
            return el.contains(target) && !target.closest('[data-canvas-no-zoom],button,input,[data-node-id],[data-connection-id]');
        });
        if (!point) throw new Error('Replay could not locate an unobstructed point in the viewport');
        return point;
    })()`,
    );
    const mouse = (type, x, y, button = "none", buttons = 0, extra = {}) => send("Input.dispatchMouseEvent", { type, x, y, button, buttons, clickCount: 1, ...extra });
    const nodePoint = async (index) => evaluate(send, `(() => { const r = document.querySelector('[data-node-id="sample-${index}"]').getBoundingClientRect(); return [r.x + r.width / 2, r.y + r.height / 2]; })()`);
    const drag = async (sx, sy, dx, dy, button, roundTrip = false) => {
        await mouse("mousePressed", sx, sy, button, button === "middle" ? 4 : 1);
        for (let i = 1; i <= 36; i++) {
            const progress = roundTrip ? Math.min(i, 36 - i) / 18 : i / 36;
            await mouse("mouseMoved", sx + dx * progress, sy + dy * progress, button, button === "middle" ? 4 : 1);
            await wait(12);
        }
        await mouse("mouseReleased", roundTrip ? sx : sx + dx, roundTrip ? sy : sy + dy, button);
    };
    const run = async (name, gesture) => {
        const before = await evaluate(
            send,
            `(() => {
            const el = document.querySelector('[data-canvas-viewport]');
            const s = { frames: [], tasks: [], viewportUpdates: 0, nodeDragging: false, firstMediaMs: null };
            const started = performance.now();
            const updates = () => s.viewportUpdates++;
            const dragging = (event) => { if (event.detail) s.nodeDragging = true; };
            const observer = new PerformanceObserver((list) => s.tasks.push(...list.getEntries().map((entry) => entry.duration)));
            observer.observe({ type: 'longtask' });
            el.addEventListener('canvas:graphics-viewport-preview', updates);
            el.addEventListener('canvas:node-drag-preview', dragging);
            let last, ticker;
            const frame = (time) => {
                if (last !== undefined) s.frames.push(time - last);
                last = time;
                if (s.firstMediaMs === null && [...el.querySelectorAll('[data-node-id] img')].some((img) => img.complete && img.naturalWidth > 0)) s.firstMediaMs = performance.now() - started;
                ticker = requestAnimationFrame(frame);
            };
            ticker = requestAnimationFrame(frame);
            window.finishCanvasPerf = () => {
                cancelAnimationFrame(ticker);
                s.tasks.push(...observer.takeRecords().map((entry) => entry.duration));
                observer.disconnect();
                el.removeEventListener('canvas:graphics-viewport-preview', updates);
                el.removeEventListener('canvas:node-drag-preview', dragging);
                s.imageEdges = [...el.querySelectorAll('[data-node-id] img')].filter((img) => img.complete && img.naturalWidth > 0).map((img) => Math.max(img.naturalWidth, img.naturalHeight));
                delete window.finishCanvasPerf;
                return s;
            };
            return el.style.getPropertyValue('--canvas-committed-scale');
        })()`,
        );
        await gesture();
        await wait(name === "zoom" ? 230 : 34);
        const result = await evaluate(send, "window.finishCanvasPerf()");
        assert(result.frames.length >= 8, `Too few animation frames in ${name}`);
        if (name === "drag") assert(result.nodeDragging, "Replay did not drag a node");
        else assert(result.viewportUpdates >= 3, `Replay did not update the viewport during ${name}`);
        if (name === "zoom") assert.notEqual(await evaluate(send, `document.querySelector('[data-canvas-viewport]').style.getPropertyValue('--canvas-committed-scale')`), before);
        let streak = 0;
        let maxConsecutiveSlowFrames = 0;
        for (const time of result.frames) {
            streak = time > 25 ? streak + 1 : 0;
            maxConsecutiveSlowFrames = Math.max(streak, maxConsecutiveSlowFrames);
        }
        const sorted = result.frames.sort((a, b) => a - b);
        const p95 = Number(sorted[Math.ceil(sorted.length * 0.95) - 1].toFixed(1));
        console.log(
            JSON.stringify({
                count,
                cache,
                dpr,
                withConnections,
                gesture: name,
                frames: sorted.length,
                p95Ms: p95,
                maxMs: Number(sorted.at(-1).toFixed(1)),
                maxConsecutiveSlowFrames,
                longTasks: result.tasks.length,
                firstMediaMs: result.firstMediaMs === null ? null : Number(result.firstMediaMs.toFixed(1)),
                imageEdges: [...new Set(result.imageEdges)].sort((a, b) => a - b),
                loadedImages: result.imageEdges.length,
            }),
        );
        if (maxFrame) assert(p95 <= maxFrame, `P95 ${p95} ms exceeds ${maxFrame} ms (${count}/${cache}/${name})`);
    };
    const runReplay = (name, gesture) => (process.env.CANVAS_PERF_TRACE === "1" ? trace({ count, cache, withConnections, gesture: name }, () => run(name, gesture)) : run(name, gesture));
    await runReplay("pan", () => drag(x, y, -580, -300, "middle", true));
    if (count > 1) {
        await evaluate(
            send,
            `new Promise((resolve, reject) => {
            const deadline = performance.now() + 10000;
            const check = () => {
                const viewport = document.querySelector('[data-canvas-viewport]').getBoundingClientRect();
                const nodes = [...document.querySelectorAll('[data-node-id^="sample-"]')].filter((node) => {
                    const r = node.getBoundingClientRect();
                    return r.right > viewport.left && r.left < viewport.right && r.bottom > viewport.top && r.top < viewport.bottom;
                });
                if (nodes.length > 0 && nodes.every((node) => [...node.querySelectorAll('img')].some((img) => img.complete && img.naturalWidth > 0))) resolve(true);
                else if (performance.now() > deadline) reject(new Error('Visible fixture media never became ready'));
                else setTimeout(check, 50);
            };
            check();
        })`,
        );
        await wait(750);
        await runReplay("pan-settled", () => drag(x, y, -580, -300, "middle", true));
        for (const i of [0, 1]) {
            const [nx, ny] = await nodePoint(i);
            await mouse("mousePressed", nx, ny, "left", 1, { modifiers: i ? 8 : 0 });
            await mouse("mouseReleased", nx, ny, "left", 0, { modifiers: i ? 8 : 0 });
        }
        assert(await evaluate(send, `Boolean(document.querySelector('[data-canvas-selection-bounds]') && document.querySelector('[data-canvas-selection-toolbar]'))`), "Replay did not show the multi-selection toolbar");
        await runReplay("pan-selection", () => drag(x, y, -220, -140, "middle", true));
        const [nx, ny] = await nodePoint(0);
        await run("drag", () => drag(nx, ny, 26, 12, "left"));
    }
    await run("zoom", async () => {
        for (let i = 0; i < 24; i++) {
            await mouse("mouseWheel", x, y, "none", 0, { deltaX: 0, deltaY: -3, modifiers: 2 });
            await wait(12);
        }
    });
}

try {
    await seed();
    const browser = await activateChrome();
    for (const scenario of scenarios) await measure(browser, scenario);
} finally {
    ws?.close();
    if (chrome && chrome.exitCode === null) {
        chrome.kill();
        await Promise.race([new Promise((resolve) => chrome.once("exit", resolve)), wait(1000)]);
    }
    rmSync(runDir, { recursive: true, force: true });
    const cleanup = await Promise.allSettled(scenarios.map(({ id }) => api("DELETE", `/canvas-projects/${id}`)));
    for (const result of cleanup) {
        if (result.status === "rejected") {
            console.error(`Fixture cleanup failed: ${result.reason.message}`);
            process.exitCode = 1;
        }
    }
}
