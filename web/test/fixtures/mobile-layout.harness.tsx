import { afterAll, expect, test } from "bun:test";
import { Window } from "happy-dom";
import { restoreAgentLauncherPosition } from "../../src/lib/canvas/agent-launcher-position";

test("default phone canvas launcher clears bottom tools and preserves dragged positions", () => {
    for (const viewport of [
        { width: 320, height: 568 },
        { width: 390, height: 844 },
        { width: 568, height: 320 },
    ]) {
        const position = restoreAgentLauncherPosition(null, viewport, { width: 133, height: 120 }, true);
        expect(position.bottom).toBeGreaterThanOrEqual(100);
        expect(viewport.height - position.bottom - 120).toBeGreaterThanOrEqual(60);
    }
    expect(restoreAgentLauncherPosition(JSON.stringify({ right: 40, bottom: 40 }), { width: 390, height: 844 }, { width: 133, height: 120 }, true)).toEqual({ right: 40, bottom: 40 });
    expect(restoreAgentLauncherPosition(null, { width: 1440, height: 900 }, { width: 133, height: 120 }, true)).toEqual({ right: 20, bottom: 20 });
});

const dom = new Window({ url: "http://localhost/" });
const originals = new Map<string, PropertyDescriptor | undefined>();
for (const [key, value] of Object.entries({ window: dom, document: dom.document, navigator: dom.navigator, localStorage: dom.localStorage, HTMLElement: dom.HTMLElement, IS_REACT_ACT_ENVIRONMENT: true })) {
    originals.set(key, Object.getOwnPropertyDescriptor(globalThis, key));
    Object.defineProperty(globalThis, key, { configurable: true, writable: true, value });
}
const { act } = await import("react");
const { createRoot } = await import("react-dom/client");
const { useMediaQuery } = await import("../../src/hooks/use-media-query");
const { useAgentPanelLayout } = await import("../../src/components/canvas/use-agent-panel-layout");
const { MemoryRouter } = await import("react-router");
const { AgentLauncher } = await import("../../src/components/canvas/canvas-agent-launcher");
const { canvasThemes } = await import("../../src/lib/canvas-theme");
const { useAppearanceStore } = await import("../../src/stores/use-appearance-store");

afterAll(() => {
    dom.happyDOM.abort();
    for (const [key, value] of originals) {
        if (value) Object.defineProperty(globalThis, key, value);
        else Reflect.deleteProperty(globalThis, key);
    }
});

test("窄屏图片、视频、电商和解析页默认收起，临时切换不改桌面助手偏好", async () => {
    const key = "canvas:agent-launcher-collapsed:v1";
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const mount = async (pathname: string, width: number) => {
        Object.defineProperty(dom, "innerWidth", { configurable: true, value: width });
        await act(async () =>
            root.render(
                <MemoryRouter key={pathname + width} initialEntries={[pathname]}>
                    <AgentLauncher theme={canvasThemes.light} statusColor="green" approvalPending={false} reducedMotion status="idle" onOpen={() => {}} />
                </MemoryRouter>,
            ),
        );
    };
    const collapsed = () => host.querySelector(".canvas-agent-launcher")!.classList.contains("is-collapsed");
    const toggle = () => act(async () => host.querySelector<HTMLButtonElement>(".canvas-agent-launcher-toggle")!.click());
    const previous = useAppearanceStore.getState().resolved;
    useAppearanceStore.setState({ resolved: true });
    try {
        for (const page of ["/ecommerce", "/toolbox/image", "/toolbox/video", "/toolbox/media-parse", "/teams/demo/toolbox/image"]) {
            await mount(page, 390);
            expect(collapsed()).toBe(true);
        }
        await toggle();
        expect(collapsed()).toBe(false);
        await toggle();
        expect(collapsed()).toBe(true);
        expect(localStorage.getItem(key)).toBeNull();
        await mount("/canvas/demo", 390);
        expect(collapsed()).toBe(false);
        await mount("/toolbox/image", 768);
        expect(collapsed()).toBe(false);
        localStorage.setItem(key, "1");
        await mount("/toolbox/image", 767);
        await toggle();
        expect(collapsed()).toBe(false);
        expect(localStorage.getItem(key)).toBe("1");
        await mount("/toolbox/image", 1200);
        expect(collapsed()).toBe(true);
    } finally {
        await act(() => root.unmount());
        localStorage.removeItem(key);
        useAppearanceStore.setState({ resolved: previous });
        host.remove();
    }
});

test("breakpoint changes update mounted UI and release old subscriptions", async () => {
    const listeners = new Map<string, Set<() => void>>();
    let width = 1024;
    Object.defineProperty(dom, "matchMedia", {
        configurable: true,
        value: (query: string) => ({
            matches: width <= Number(query.match(/\d+/)?.[0]),
            addEventListener: (_: string, listener: () => void) => {
                if (!listeners.has(query)) listeners.set(query, new Set());
                listeners.get(query)!.add(listener);
            },
            removeEventListener: (_: string, listener: () => void) => listeners.get(query)?.delete(listener),
        }),
    });
    function Probe({ query }: { query: string }) {
        return <output>{useMediaQuery(query) ? "mobile" : "desktop"}</output>;
    }
    const host = document.createElement("div");
    const root = createRoot(host);
    try {
        await act(() => root.render(<Probe query="(max-width: 1023px)" />));
        expect(host.textContent).toBe("desktop");
        await act(() => {
            width = 375;
            listeners.get("(max-width: 1023px)")?.forEach((notify) => notify());
        });
        expect(host.textContent).toBe("mobile");
        await act(() => root.render(<Probe query="(max-width: 320px)" />));
        expect(host.textContent).toBe("desktop");
        expect(listeners.get("(max-width: 1023px)")?.size).toBe(0);
    } finally {
        await act(() => root.unmount());
    }
    expect(listeners.get("(max-width: 320px)")?.size).toBe(0);
});

test("floating Agent starts dragging at 4px and stays below the canvas top bar", async () => {
    Object.defineProperty(dom, "innerWidth", { configurable: true, value: 1280 });
    Object.defineProperty(dom, "innerHeight", { configurable: true, value: 800 });
    function Probe() {
        const { style, pointerHandlers } = useAgentPanelLayout();
        return <div data-agent-drag-handle style={style} {...pointerHandlers} />;
    }
    const host = document.createElement("div");
    const root = createRoot(host);
    try {
        await act(() => root.render(<Probe />));
        const panel = host.firstElementChild as HTMLElement;
        const point = async (type: string, x: number, y: number) => {
            await act(() => {
                panel.dispatchEvent(new dom.PointerEvent(type, { bubbles: true, pointerId: 1, isPrimary: true, button: 0, clientX: x, clientY: y }));
            });
        };
        const left = parseInt(panel.style.left);
        await point("pointerdown", 900, 80);
        await point("pointermove", 897, 79);
        expect(panel.style.left).toBe(`${left}px`);
        await point("pointermove", 896, 80);
        expect(panel.style.left).toBe(`${left - 4}px`);
        await point("pointermove", 899, 80);
        expect(panel.style.left).toBe(`${left - 1}px`);
        await point("pointermove", 900, 10);
        expect(panel.style.top).toBe("64px");
        await point("pointerup", 900, 10);
    } finally {
        await act(() => root.unmount());
    }
});

test("compact Agent follows keyboard-sized viewport and restores its full visible height", async () => {
    Object.defineProperty(dom, "innerWidth", { configurable: true, value: 375 });
    Object.defineProperty(dom, "innerHeight", { configurable: true, value: 812 });
    const visual = new EventTarget();
    const size = { height: 812, offsetTop: 0 };
    Object.defineProperties(visual, { height: { get: () => size.height }, offsetTop: { get: () => size.offsetTop } });
    Object.defineProperty(dom, "visualViewport", { configurable: true, value: visual });
    function Probe() {
        return <div style={useAgentPanelLayout().style} />;
    }
    const host = document.createElement("div");
    const root = createRoot(host);
    try {
        await act(() => root.render(<Probe />));
        const panel = host.firstElementChild as HTMLElement;
        expect(panel.style.height).toBe("804px");
        await act(() => {
            size.height = 320;
            size.offsetTop = 24;
            visual.dispatchEvent(new Event("resize"));
        });
        expect(panel.style.height).toBe("312px");
        expect(panel.style.top).toBe("32px");
        await act(() => {
            size.height = 812;
            size.offsetTop = 0;
            visual.dispatchEvent(new Event("scroll"));
        });
        expect(panel.style.height).toBe("804px");
        expect(panel.style.top).toBe("8px");
    } finally {
        await act(() => root.unmount());
    }
});
