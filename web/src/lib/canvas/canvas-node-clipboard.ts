import copyToClipboard from "copy-to-clipboard";

export const CANVAS_NODES_CLIPBOARD_PREFIX = "open-ai-canvas-nodes:";
export const CANVAS_NODES_JSON_CLIPBOARD_PREFIX = "open-ai-canvas-nodes-json:";
const customType = "web application/x-open-ai-canvas-nodes";

export function canvasNodesClipboardPlainText(brandName: string) {
    return `当前内容只能在${brandName}画布中粘贴，如需复制图片，请使用右键菜单中“复制图片”`;
}

// 只写入关联本次复制的标记，节点内容留在当前账户的会话存储中。
export function writeCanvasNodesMarker(marker: string, brandName: string) {
    const text = canvasNodesClipboardPlainText(brandName);
    const escaped = text.replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;");
    const html = `<span><!--${marker}-->${escaped}</span>`;
    return copyToClipboard(text, {
        format: "text/plain",
        onCopy(item) {
            if ("setData" in item) {
                item.setData("text/html", html);
                return;
            }
            const formats: Record<string, Blob> = {
                "text/plain": new Blob([text], { type: "text/plain" }),
                "text/html": new Blob([html], { type: "text/html" }),
            };
            if (ClipboardItem.supports?.(customType)) formats[customType] = new Blob([marker], { type: "application/x-open-ai-canvas-nodes" });
            return new ClipboardItem(formats);
        },
    });
}

export function extractCanvasNodesMarker(plain: string, html = "", custom = "") {
    if (custom.startsWith(CANVAS_NODES_CLIPBOARD_PREFIX)) return custom;
    const marker = html.match(/<!--(open-ai-canvas-nodes:[0-9]+:[0-9]+)-->/);
    if (marker) return marker[1];
    const text = plain.trim();
    if (text.startsWith(CANVAS_NODES_CLIPBOARD_PREFIX) || text.startsWith(CANVAS_NODES_JSON_CLIPBOARD_PREFIX)) return text;
    // 浏览器可能仅保留纯文本。
    if (/^当前内容只能在.+画布中粘贴，如需复制图片，请使用右键菜单中“复制(?:为)?图片”$/.test(text)) return text;
    return null;
}

export function canvasNodesMarkerFromEvent(data: DataTransfer) {
    return extractCanvasNodesMarker(data.getData("text/plain"), data.getData("text/html"), data.getData(customType));
}

export async function readCanvasNodesMarker(item: ClipboardItem, plain: string) {
    const read = async (format: string) => (item.types.includes(format) ? (await item.getType(format)).text() : "");
    return extractCanvasNodesMarker(plain, await read("text/html"), await read(customType)) ?? plain;
}
