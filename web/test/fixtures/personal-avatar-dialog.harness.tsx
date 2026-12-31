import { afterAll, expect, test } from "bun:test";
import { Window } from "happy-dom";

const dom = new Window({ url: "https://canvas.example/teams/my-team/settings" });
const originals = new Map<string, PropertyDescriptor | undefined>();
for (const [key, value] of Object.entries({
    window: dom,
    document: dom.document,
    navigator: dom.navigator,
    localStorage: dom.localStorage,
    HTMLElement: dom.HTMLElement,
    HTMLInputElement: dom.HTMLInputElement,
    SVGElement: dom.SVGElement,
    Element: dom.Element,
    ShadowRoot: dom.ShadowRoot,
    Event: dom.Event,
    Node: dom.Node,
    ResizeObserver: dom.ResizeObserver,
    MutationObserver: dom.MutationObserver,
    requestAnimationFrame: dom.requestAnimationFrame.bind(dom),
    cancelAnimationFrame: dom.cancelAnimationFrame.bind(dom),
    getComputedStyle: dom.getComputedStyle.bind(dom),
    IS_REACT_ACT_ENVIRONMENT: true,
})) {
    originals.set(key, Object.getOwnPropertyDescriptor(globalThis, key));
    Object.defineProperty(globalThis, key, { configurable: true, writable: true, value });
}

const { act, StrictMode } = await import("react");
const { createRoot } = await import("react-dom/client");
const { App } = await import("antd");
const { I18nextProvider } = await import("react-i18next");
const { i18n, ensureI18nAreas } = await import("../../src/i18n");
await ensureI18nAreas(["personalAvatar"]);
const { PersonalAvatarDialog } = await import("../../src/pages/settings/personal-avatar-dialog");
const { apiClient } = await import("../../src/services/api/request");
afterAll(() => {
    dom.happyDOM.abort();
    for (const [key, descriptor] of originals) {
        if (descriptor) Object.defineProperty(globalThis, key, descriptor);
        else Reflect.deleteProperty(globalThis, key);
    }
});

test("the upload dialog explains real materials and creation steps and rejects ordinary images", async () => {
    let requests = 0;
    const adapter = apiClient.defaults.adapter;
    apiClient.defaults.adapter = async () => {
        requests++;
        throw new Error("Unexpected network request");
    };
    const container = document.createElement("div");
    document.body.append(container);
    const root = createRoot(container);
    try {
        await act(async () => {
            root.render(
                <I18nextProvider i18n={i18n}>
                    <App>
                        <PersonalAvatarDialog
                            userId="creator"
                            onApply={async () => {
                                throw new Error("unexpected save");
                            }}
                            onClose={() => {}}
                        />
                    </App>
                </I18nextProvider>,
            );
        });
        expect(document.body.textContent).toContain("avatar.json");
        expect(document.body.textContent).toContain("128 MiB");
        expect(document.body.textContent).toContain("纯绿色背景");
        const example = document.querySelector<HTMLElement>(".ant-collapse-header")!;
        await act(async () => {
            example.click();
        });
        expect(document.body.textContent).toContain("统一 Q 版五官");
        expect(document.body.textContent).toContain("检查循环首尾");

        expect(document.body.textContent).toContain('"width": 480');
        const input = document.querySelector<HTMLInputElement>('input[type="file"]')!;
        Object.defineProperty(input, "files", { configurable: true, value: [new dom.File(["image"], "portrait.png", { type: "image/png" })] });
        await act(async () => {
            input.dispatchEvent(new dom.Event("change", { bubbles: true }) as unknown as Event);
        });
        expect(document.body.textContent).toContain("请选择不超过 128 MiB 的 ZIP 文件");
        expect(requests).toBe(0);
        const apply = [...document.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent === "使用此形象")!;
        expect(apply.disabled).toBe(true);
    } finally {
        await act(async () => {
            root.unmount();
        });
        container.remove();
        apiClient.defaults.adapter = adapter;
    }
});

test("strict mode keeps successful uploads mounted and starts the private preview", async () => {
    const adapter = apiClient.defaults.adapter;
    const originalFetch = globalThis.fetch;
    const requests: string[] = [];
    const previews: string[] = [];
    apiClient.defaults.adapter = async (config) => {
        requests.push(config.url!);
        return {
            status: 200,
            statusText: "OK",
            headers: {},
            config,
            data: {
                code: 0,
                data: {
                    bundle: {
                        resourceId: "my-avatar",
                        manifest: { version: 1, width: 480, height: 640, clips: { idle: "idle.mp4" } },
                    },
                },
            },
        };
    };
    globalThis.fetch = ((url, init) => {
        previews.push(String(url));
        return new Promise<Response>((_resolve, reject) => {
            init?.signal?.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")), { once: true });
        });
    }) as typeof fetch;
    const container = document.createElement("div");
    document.body.append(container);
    const root = createRoot(container);
    try {
        await act(async () => {
            root.render(
                <StrictMode>
                    <I18nextProvider i18n={i18n}>
                        <App>
                            <PersonalAvatarDialog
                                userId="creator"
                                onApply={async () => {
                                    throw new Error("unexpected save");
                                }}
                                onClose={() => {}}
                            />
                        </App>
                    </I18nextProvider>
                </StrictMode>,
            );
        });
        const input = document.querySelector<HTMLInputElement>('input[type="file"]')!;
        Object.defineProperty(input, "files", { configurable: true, value: [new File(["zip"], "avatar.zip", { type: "application/zip" })] });
        await act(async () => {
            input.dispatchEvent(new dom.Event("change", { bubbles: true }) as unknown as Event);
        });
        expect(requests).toEqual(["/appearance/avatar-bundles"]);
        expect(previews).toEqual(["/api/appearance/avatar/my-avatar/avatar.json"]);
    } finally {
        await act(async () => {
            root.unmount();
        });
        container.remove();
        apiClient.defaults.adapter = adapter;
        globalThis.fetch = originalFetch;
    }
});

test("team settings hydrate personal presets and save a previewed image to the same account", async () => {
    const { QueryClient, QueryClientProvider } = await import("@tanstack/react-query");
    const { MemoryRouter } = await import("react-router");
    const { AgentLauncher } = await import("@/components/canvas/canvas-agent-launcher");
    const { canvasThemes } = await import("@/lib/canvas-theme");
    const { usePersonalAppearanceQuery, useSavePersonalAssistant } = await import("@/hooks/use-personal-appearance");
    const { useAppearancePreferencesStore } = await import("@/stores/use-appearance-preferences-store");
    const { useAppearanceStore } = await import("@/stores/use-appearance-store");
    const { useUserStore } = await import("@/stores/use-user-store");
    const { setActiveUserScope, getActiveUserScope } = await import("@/lib/user-scope");
    const userId = "creator";
    setActiveUserScope(userId);
    expect(getActiveUserScope()).toBe("creator:team:my-team");
    useUserStore.setState({ user: { id: userId } as NonNullable<ReturnType<typeof useUserStore.getState>["user"]> });
    useAppearanceStore.setState({ resolved: true });
    useAppearancePreferencesStore.getState().update(userId, { avatar: "orb", skinId: "classic" });
    const adapter = apiClient.defaults.adapter;
    const calls: string[] = [];
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    let canSave = false;
    apiClient.defaults.adapter = async (config) => {
        calls.push(config.method + " " + config.url);
        expect(config.headers.get("X-Canvas-Expected-User")).toBe(userId);
        let data: unknown;
        if (config.url === "/user-data/appearance" && config.method === "get") {
            data = { assistantAvatar: { choice: "preset:robot", customAvatar: { type: "image", resourceId: "previous" } } };
        } else if (config.url === "/resources" && config.method === "post") {
            data = { resource: { id: "image-avatar" } };
        } else if (config.url === "/user-data/appearance" && config.method === "patch") {
            data = JSON.parse(config.data);
            expect(data).toEqual({ assistantAvatar: { choice: "custom", customAvatar: { type: "image", resourceId: "image-avatar" } } });
            if (!canSave) return { config, status: 200, statusText: "OK", headers: {}, data: { code: 400, msg: "未保存" } };
        } else throw new Error("unexpected " + config.url);
        return { config, status: 200, statusText: "OK", headers: {}, data: { code: 0, data } };
    };
    let closed = false;
    function AvatarSettings() {
        const query = usePersonalAppearanceQuery(userId);
        const save = useSavePersonalAssistant(userId);
        return (
            <>
                <AgentLauncher theme={canvasThemes.light} status="idle" statusColor="green" approvalPending={false} reducedMotion onOpen={() => {}} />
                {query.isSuccess ? (
                    <PersonalAvatarDialog
                        userId={userId}
                        onApply={(customAvatar) => save.mutateAsync({ choice: "custom", customAvatar })}
                        onClose={() => {
                            closed = true;
                        }}
                    />
                ) : null}
            </>
        );
    }
    const container = document.createElement("div");
    document.body.append(container);
    const root = createRoot(container);
    const launcherURL = () => container.querySelector(".canvas-agent-launcher img")?.getAttribute("src");
    try {
        await act(async () =>
            root.render(
                <MemoryRouter>
                    <QueryClientProvider client={client}>
                        <I18nextProvider i18n={i18n}>
                            <App>
                                <AvatarSettings />
                            </App>
                        </I18nextProvider>
                    </QueryClientProvider>
                </MemoryRouter>,
            ),
        );
        await act(async () => {
            await Bun.sleep(10);
        });
        expect(launcherURL()).toBe("/doll/presets/robot.webp");
        expect(useAppearancePreferencesStore.getState().byUser[userId].skinId).toBe("classic");
        const input = document.querySelector<HTMLInputElement>('input[type="file"]')!;
        expect(input.accept).toContain("image/webp");
        const choose = async (type: string) => {
            Object.defineProperty(input, "files", { configurable: true, value: [new File(["img"], "avatar.webp", { type })] });
            await act(async () => input.dispatchEvent(new dom.Event("change", { bubbles: true }) as unknown as Event));
        };
        await choose("image/gif");
        expect(calls).toEqual(["get /user-data/appearance"]);
        await choose("image/webp");
        const apply = [...document.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent === "使用此形象")!;
        expect(apply.disabled).toBe(true);
        const preview = document.querySelector<HTMLImageElement>('img[src="/api/resources/image-avatar/file"]')!;
        expect(preview).toBeTruthy();
        await act(async () => preview.dispatchEvent(new dom.Event("load") as unknown as Event));
        await act(async () => apply.click());
        expect(closed).toBe(false);
        expect(launcherURL()).toBe("/doll/presets/robot.webp");
        canSave = true;
        await act(async () => apply.click());
        expect(closed).toBe(true);
        expect(calls).toEqual(["get /user-data/appearance", "post /resources", "patch /user-data/appearance", "patch /user-data/appearance"]);
        expect(launcherURL()).toBe("/api/resources/image-avatar/file");
    } finally {
        await act(async () => root.unmount());
        client.clear();
        apiClient.defaults.adapter = adapter;
        container.remove();
        setActiveUserScope(null);
        useUserStore.setState({ user: null });
    }
});
