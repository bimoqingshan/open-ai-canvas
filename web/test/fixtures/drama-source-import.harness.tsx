import { expect, test } from "bun:test";
import { act } from "react";

function sourceRadios(host: HTMLElement) {
    return Array.from(host.querySelectorAll<HTMLButtonElement>('[aria-label="素材类型"] [role="radio"]'));
}

async function choose(input: HTMLInputElement, file: File) {
    const transfer = new window.DataTransfer();
    transfer.items.add(file);
    input.files = transfer.files;
    await act(async () => {
        input.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(input.value).toBe("");
}

async function drag(target: Element, type: string, file?: File, relatedTarget: Element | null = null) {
    const event = new Event(type, { bubbles: true, cancelable: true });
    // happy-dom 的 DataTransfer.types 返回 MIME 类型，浏览器文件拖动在放下前只提供 Files 标记。
    Object.assign(event, { relatedTarget, dataTransfer: { types: file ? ["Files"] : ["text/plain"], files: type === "drop" && file ? [file] : [] } });
    await act(async () => {
        target.dispatchEvent(event);
    });
    return event.defaultPrevented;
}

export function registerDramaSourceImportTests(openPastePage: () => Promise<HTMLDivElement>, click: (label: string) => Promise<void>) {
    test("粘贴页可直接选文件，读取失败允许重选，换素材能找回原正文", async () => {
        const host = await openPastePage();
        await click("填入示例");
        const text = () => host.querySelector<HTMLTextAreaElement>('textarea[aria-label="短剧正文"]')?.value;
        const original = text();
        expect(original).toContain("退婚之夜");
        const input = host.querySelector<HTMLInputElement>('input[type="file"]')!;
        let opened = false;
        input.addEventListener("click", () => (opened = true));
        await click("上传文件");
        expect(opened).toBe(true);
        await choose(input, new window.File([""], "空表.csv"));
        expect(text()).toBe(original);
        expect(sourceRadios(host)[0].getAttribute("aria-checked")).toBe("true");
        const file = new window.File(["第一章 雨夜\n窗外响起敲门声。"], "敲门声.txt");
        const read = file.arrayBuffer.bind(file);
        file.arrayBuffer = async () => {
            throw new Error("文件读取中断");
        };
        await choose(input, file);
        expect(text()).toBe(original);
        file.arrayBuffer = read;
        await choose(input, file);
        expect(host.querySelector<HTMLInputElement>('input[placeholder="作品名称"]')?.value).toBe("敲门声");
        await click("换素材");
        expect(text()).toBe(original);
    });

    test("导入页保留文本拖放，跨子控件高亮稳定，页头可拖入分镜并启用直通", async () => {
        const host = await openPastePage();
        await click("分镜");
        const passthrough = () => host.querySelector<HTMLInputElement>(".drama-import-toggle input")!;
        await act(async () => passthrough().click());
        expect(passthrough().checked).toBe(false);
        await click("剧本");
        await click("填入示例");
        const header = host.querySelector(".drama-compose-head")!;
        const field = host.querySelector<HTMLTextAreaElement>('textarea[aria-label="短剧正文"]')!;
        const original = field.value;
        const active = () => Boolean(host.querySelector(".drama-drop.is-over"));
        expect(await drag(field, "dragover")).toBe(false);
        expect(active()).toBe(false);
        expect(await drag(field, "drop")).toBe(false);
        const file = new window.File(["镜号,画面,时长\n01,江面,4s"], "江面.csv");
        expect(await drag(header, "dragover", file)).toBe(true);
        expect(active()).toBe(true);
        await drag(header, "dragleave", file, field);
        expect(active()).toBe(true);
        await drag(field, "dragleave", file);
        expect(active()).toBe(false);
        expect(await drag(header, "drop", file)).toBe(true);
        expect(sourceRadios(host)[2].getAttribute("aria-checked")).toBe("true");
        expect(passthrough().checked).toBe(true);
        expect(await drag(host.querySelector(".drama-compose-head")!, "drop", file)).toBe(false);
        await click("换素材");
        expect(host.querySelector<HTMLTextAreaElement>('textarea[aria-label="短剧正文"]')?.value).toBe(original);
        expect(sourceRadios(host)[1].getAttribute("aria-checked")).toBe("true");
        await click("分镜");
        expect(passthrough().checked).toBe(false);
    });

    test("文件读取时修改素材类型，旧文件完成后不覆盖新选择", async () => {
        const host = await openPastePage();
        const file = new window.File(["镜号,画面,时长\n01,江面,4s"], "迟到.csv");
        const contents = await file.arrayBuffer();
        const pending = Promise.withResolvers<ArrayBuffer>();
        file.arrayBuffer = () => pending.promise;
        await choose(host.querySelector<HTMLInputElement>('input[type="file"]')!, file);
        await click("剧本");
        await act(async () => pending.resolve(contents));
        expect(sourceRadios(host)[1].getAttribute("aria-checked")).toBe("true");
        expect(host.querySelector('textarea[aria-label="短剧正文"]')).not.toBeNull();
    });

    test("素材类型只保留一个 Tab 入口，左右循环和首尾跳转同步焦点与选中项", async () => {
        const host = await openPastePage();
        const radios = sourceRadios(host);
        expect(radios.map((radio) => radio.tabIndex)).toEqual([0, -1, -1]);
        radios[0].focus();
        const press = async (key: string, index: number, ctrlKey = false) => {
            const event = new window.KeyboardEvent("keydown", { key, ctrlKey, bubbles: true, cancelable: true });
            await act(async () => {
                document.activeElement!.dispatchEvent(event);
            });
            expect(event.defaultPrevented).toBe(!ctrlKey);
            expect(document.activeElement === radios[index]).toBe(true);
            expect(radios.map((radio) => radio.tabIndex)).toEqual(radios.map((_, i) => (i === index ? 0 : -1)));
            expect(radios[index].getAttribute("aria-checked")).toBe("true");
        };
        await press("ArrowLeft", 2);
        await press("ArrowRight", 0);
        await press("ArrowRight", 1);
        await press("End", 2);
        await press("Home", 0);
        await press("ArrowRight", 0, true);
    });
}
