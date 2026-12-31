import { afterAll, expect, test } from "bun:test";
import { Window } from "happy-dom";
import type { ComponentProps } from "react";
import type { CreationMessage } from "../../src/pages/create/creation-types";

const dom = new Window({ url: "http://localhost/create" });
for (const [key, value] of Object.entries({
    window: dom,
    document: dom.document,
    navigator: dom.navigator,
    localStorage: dom.localStorage,
    sessionStorage: dom.sessionStorage,
    HTMLElement: dom.HTMLElement,
    HTMLAnchorElement: dom.HTMLAnchorElement,
    HTMLInputElement: dom.HTMLInputElement,
    HTMLTextAreaElement: dom.HTMLTextAreaElement,
    SVGElement: dom.SVGElement,
    Element: dom.Element,
    Node: dom.Node,
    Event: dom.Event,
    MutationObserver: dom.MutationObserver,
    ResizeObserver: dom.ResizeObserver,
    getComputedStyle: dom.getComputedStyle.bind(dom),
    requestAnimationFrame: dom.requestAnimationFrame.bind(dom),
    cancelAnimationFrame: dom.cancelAnimationFrame.bind(dom),
    IS_REACT_ACT_ENVIRONMENT: true,
}))
    Object.defineProperty(globalThis, key, { configurable: true, writable: true, value });
const { act } = await import("react");
const { createRoot } = await import("react-dom/client");
const { CreationComposer } = await import("../../src/pages/create/creation-workspace");
const { CreationMessageView, CreationMessageReferences } = await import("../../src/pages/create/creation-workspace-messages");
const { defaultConfig } = await import("../../src/stores/use-config-store");
const { defaultModelCapabilityConfig } = await import("../../src/lib/model-capabilities");
const { CREATION_IMAGE_DRAG_TYPE, creationAttachmentFromResult } = await import("../../src/pages/create/creation-reference-drop");
const { buildCreationMentionReferences, creationReferenceIssue } = await import("../../src/pages/create/creation-references");
const { canvasResourceMentionToken } = await import("../../src/lib/canvas/canvas-resource-references");
afterAll(() => dom.happyDOM.abort());

test("用作参考图选择的是同一批结果中点击的图片", async () => {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const item: CreationMessage = { id: "done", role: "assistant", mode: "image", status: "done", content: "", createdAt: "2026-11-28T00:00:00Z", resultUrls: ["/first.png", "/second.png"] };
    const noop = () => {};
    const selectedImages: string[] = [];
    try {
        await act(async () =>
            root.render(
                <CreationMessageView
                    item={item}
                    shotNumber={0}
                    onRetryFailure={noop}
                    onRefreshResult={noop}
                    onRecoverMedia={noop}
                    onCreateVariant={noop}
                    onEditUserMessage={noop}
                    onContinueCanvas={noop}
                    openingCanvas={false}
                    onUseImageReference={async (image) => {
                        const attachment = await creationAttachmentFromResult(image, [item], []);
                        selectedImages.push(attachment.previewUrl);
                    }}
                />,
            ),
        );
        const actions = [...host.querySelectorAll("button")].filter((button) => button.textContent?.startsWith("用作参考图"));
        expect(actions.map((button) => button.textContent)).toEqual(["用作参考图 1", "用作参考图 2"]);
        await act(async () => actions[1].click());
        expect(selectedImages).toEqual(["/second.png"]);
    } finally {
        await act(async () => root.unmount());
        host.remove();
    }
});

test("文件与生成图片拖到编辑区均追加；标签替换只消费一次；忙碌时不接收", async () => {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const drops: unknown[] = [],
        replacements: unknown[] = [];
    const noop = () => {};
    const capability = defaultModelCapabilityConfig();
    const props: ComponentProps<typeof CreationComposer> = {
        variant: "thread",
        mode: "image",
        prompt: "",
        setPrompt: noop,
        busy: false,
        generationActive: false,
        referenceReplacementBusy: false,
        referenceDropBusy: false,
        onReferenceDrop: (drop) => drops.push(drop),
        attachments: [],
        maxReferences: 3,
        references: [],
        onRemoveAttachment: noop,
        onClearAttachments: noop,
        onClearComposer: noop,
        onReorderAttachments: noop,
        onReplaceAttachment: noop,
        onReplaceReferenceFiles: (...args) => replacements.push(args),
        onOpenLibrary: noop,
        onModeChange: noop,
        model: "",
        modelRequirements: {},
        videoProfile: capability.video!,
        imageProfile: capability.image!,
        config: defaultConfig,
        onModelChange: noop,
        ratio: "1:1",
        setRatio: noop,
        seconds: "5",
        setSeconds: noop,
        quality: "auto",
        setQuality: noop,
        imageResolution: "auto",
        setImageResolution: noop,
        setImageParameters: noop,
        setTransparentBackground: noop,
        videoQuality: "720",
        setVideoQuality: noop,
        count: "1",
        setCount: noop,
        textStreaming: true,
        setTextStreaming: noop,
        textThinkingLevels: [],
        textThinkingLevel: "",
        textThinkingRequest: "auto",
        setTextThinkingLevel: noop,
        promptOptimizerProvider: null,
        composerFocusRef: { current: null },
        onPromptFocus: noop,
        onSubmit: noop,
    };
    const fire = async (target: Element, type: string, transfer: unknown) => {
        const event = new dom.Event(type, { bubbles: true, cancelable: true });
        Object.defineProperty(event, "dataTransfer", { value: transfer });
        await act(async () => target.dispatchEvent(event as unknown as Event));
        return event.defaultPrevented;
    };
    const file = new File(["png"], "reference.png", { type: "image/png" });
    const transfer = { types: ["Files"], files: [file], items: [{ kind: "file", type: "image/png", getAsFile: () => file }], getData: () => "", dropEffect: "none" };
    try {
        await act(async () => root.render(<CreationComposer {...props} />));
        const editor = host.querySelector("textarea, [contenteditable]")!;
        expect(await fire(editor, "dragover", transfer)).toBe(true);
        expect(host.textContent).toContain("松开添加参考素材");
        expect(await fire(editor, "drop", transfer)).toBe(true);
        expect(drops).toEqual([{ kind: "files", files: [file] }]);
        await fire(editor, "drop", { types: [CREATION_IMAGE_DRAG_TYPE], files: [], items: [], getData: () => JSON.stringify({ messageId: "done", resultKey: "resource:image" }) });
        expect(drops[1]).toEqual({ kind: "result", image: { messageId: "done", resultKey: "resource:image" } });
        const attachment = { id: "image", name: "old.png", type: "image/png", dataUrl: "/old.png", previewUrl: "/old.png" };
        const references = buildCreationMentionReferences([], [attachment]);
        const renderWithLimit = async (maxReferences: number) => {
            const referenceIssue = creationReferenceIssue([attachment], props.mode, maxReferences);
            await act(async () => root.render(<CreationComposer {...props} maxReferences={maxReferences} referenceIssue={referenceIssue} attachments={[attachment]} references={references} prompt={canvasResourceMentionToken(references[0])} />));
        };
        const submit = () => host.querySelector<HTMLButtonElement>(".creation-submit")!;
        await renderWithLimit(0);
        expect(submit().disabled).toBe(true);
        expect(submit().title).toContain("1/0");
        expect(host.querySelector("[data-mention-reference-id] .canvas-resource-inline-label")?.textContent).toBe("old.png");
        expect(host.querySelector(".creation-reference-card-preview")?.getAttribute("title")).toBe("old.png");
        await renderWithLimit(3);
        expect(submit().disabled).toBe(false);
        const chip = host.querySelector("[data-mention-reference-id]")!;
        expect(chip).not.toBeNull();
        expect(chip.querySelector(".canvas-resource-inline-label")?.textContent).toBe("old.png");
        expect(host.querySelector(".creation-reference-card-preview")?.getAttribute("title")).toBe("old.png");
        await fire(chip, "drop", transfer);
        expect(replacements).toHaveLength(1);
        expect(drops).toHaveLength(2);
        const { useAssetStore } = await import("../../src/stores/use-asset-store");
        const libraryImage = { id: "sky", kind: "image" as const, title: "天空参考", coverUrl: "", tags: [], createdAt: "", updatedAt: "", category: "other" as const, data: { dataUrl: "/sky.png", width: 20, height: 20, bytes: 3, mimeType: "image/png" } };
        const previousAssets = useAssetStore.getState().assets;
        useAssetStore.setState({ assets: [libraryImage] });
        const attached: string[] = [];
        const prompts: string[] = [];
        const addAsset: NonNullable<typeof props.onAddMentionAsset> = (_, media) => {
            attached.push(media.id);
            return true;
        };
        await act(async () =>
            root.render(
                <CreationComposer
                    {...props}
                    variant="empty"
                    mode="video"
                    videoProfile={{ ...props.videoProfile, references: { ...props.videoProfile.references, maxImages: 0 } }}
                    videoReferenceLimits={{ maxImages: 2, maxVideos: 0, maxAudios: 0 }}
                    attachments={[attachment]}
                    references={references}
                    prompt="@"
                    setPrompt={(text) => prompts.push(text)}
                    onAddMentionAsset={addAsset}
                />,
            ),
        );
        const mentionEditor = host.querySelector<HTMLElement>('[role="textbox"]')!;
        await act(async () => {
            mentionEditor.focus();
            const range = document.createRange();
            range.selectNodeContents(mentionEditor);
            range.collapse(false);
            const selection = window.getSelection();
            selection?.removeAllRanges();
            selection?.addRange(range);
            mentionEditor.dispatchEvent(new dom.InputEvent("input", { bubbles: true }));
        });
        const menu = document.querySelector<HTMLElement>("[data-canvas-resource-mention-menu]");
        expect(menu).not.toBeNull();
        expect(menu?.querySelector("h4")?.textContent).toContain("当前参考内容");
        expect(menu?.querySelector(".canvas-resource-mention-item strong")?.textContent).toBe("old.png");
        const folder = menu!.querySelector<HTMLButtonElement>(".canvas-resource-mention-folder");
        expect(folder).not.toBeNull();
        await act(async () => folder!.click());
        const asset = menu!.querySelector<HTMLButtonElement>(".canvas-resource-mention-item")!;
        expect(asset.textContent).toContain("天空参考");
        await act(async () => asset.dispatchEvent(new dom.PointerEvent("pointerdown", { bubbles: true, cancelable: true })));
        expect(attached).toEqual(["asset:sky"]);
        expect(prompts.at(-1)).toContain("@[attachment:asset:sky]");
        await act(async () =>
            root.render(
                <CreationComposer
                    {...props}
                    imageProfile={{ ...props.imageProfile, references: { ...props.imageProfile.references, maxImages: 0 } }}
                    maxReferences={0}
                    prompt="已有对话"
                    onAddMentionAsset={addAsset}
                    setPrompt={(value) => prompts.push(value)}
                />,
            ),
        );
        expect(host.querySelector<HTMLButtonElement>('[aria-label="参考内容"]')?.disabled).toBe(false);
        const atButton = host.querySelector<HTMLButtonElement>('[aria-label="输入 @ 引用素材或技能"]')!;
        await act(async () => atButton.click());
        const threadMenu = document.querySelector<HTMLElement>("[data-canvas-resource-mention-menu]")!;
        await act(async () => threadMenu.querySelector<HTMLButtonElement>(".canvas-resource-mention-folder")!.click());
        const threadAsset = threadMenu.querySelector<HTMLButtonElement>(".canvas-resource-mention-item")!;
        await act(async () => threadAsset.dispatchEvent(new dom.PointerEvent("pointerdown", { bubbles: true, cancelable: true })));
        expect(attached).toEqual(["asset:sky", "asset:sky"]);
        expect(prompts.at(-1)).toContain("@[attachment:asset:sky]");
        expect(prompts.at(-1)).toContain("已有对话");
        const controls = host.querySelector<HTMLElement>(".creation-chat-controls")!;
        const more = () => host.querySelector<HTMLButtonElement>('[aria-label="查看更多工具"]');
        expect(more()).toBeNull();
        Object.defineProperties(controls, { clientWidth: { value: 220 }, scrollWidth: { value: 370 } });
        await act(async () => controls.dispatchEvent(new dom.Event("scroll")));
        expect(more()).not.toBeNull();
        controls.scrollBy = (options) => {
            controls.scrollLeft = Math.min(150, (typeof options === "object" && options.left) || 0);
            controls.dispatchEvent(new dom.Event("scroll"));
        };
        await act(async () => more()!.click());
        expect(controls.scrollLeft).toBe(150);
        expect(more()).toBeNull();
        await act(async () => useAssetStore.setState({ assets: previousAssets }));
        await act(async () => root.render(<CreationComposer {...props} referenceDropBusy />));
        await fire(host.querySelector(".creation-chat-composer")!, "drop", transfer);
        expect(drops).toHaveLength(2);
    } finally {
        await act(async () => root.unmount());
        host.remove();
    }
});

test("已发送消息的引用标签优先显示附件名，历史消息缺少展示名时回退编号", async () => {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const named = buildCreationMentionReferences([], [{ id: "liman", name: "李蔓.jpg", type: "image/png", dataUrl: "/liman.jpg", previewUrl: "/liman.jpg" }])[0];
    const legacy = {
        id: "upload:legacy",
        nodeId: "upload:legacy",
        kind: "image" as const,
        label: "图片2",
        title: "当前参考内容",
        active: true,
        attachmentId: "legacy",
        mentionToken: "@[attachment:legacy]",
    };
    try {
        await act(async () => root.render(<CreationMessageReferences references={[named, legacy]} />));
        const pills = Array.from(host.querySelectorAll<HTMLElement>(".creation-user-message-reference"));
        expect(pills).toHaveLength(2);
        expect(pills[0].textContent).toBe("李蔓.jpg");
        expect(pills[0].getAttribute("title")).toBe("李蔓.jpg");
        expect(pills[1].textContent).toBe("图片2");
    } finally {
        await act(async () => root.unmount());
        host.remove();
    }
});
