const SAFE_TEXT_ALIGN_VALUES = new Set(["left", "center", "right", "justify", "start", "end"]);

const CSS_NAMED_COLORS = new Set([
    "aliceblue",
    "antiquewhite",
    "aqua",
    "aquamarine",
    "azure",
    "beige",
    "bisque",
    "black",
    "blanchedalmond",
    "blue",
    "blueviolet",
    "brown",
    "burlywood",
    "cadetblue",
    "chartreuse",
    "chocolate",
    "coral",
    "cornflowerblue",
    "cornsilk",
    "crimson",
    "currentcolor",
    "cyan",
    "darkblue",
    "darkcyan",
    "darkgoldenrod",
    "darkgray",
    "darkgreen",
    "darkgrey",
    "darkkhaki",
    "darkmagenta",
    "darkolivegreen",
    "darkorange",
    "darkorchid",
    "darkred",
    "darksalmon",
    "darkseagreen",
    "darkslateblue",
    "darkslategray",
    "darkslategrey",
    "darkturquoise",
    "darkviolet",
    "deeppink",
    "deepskyblue",
    "dimgray",
    "dimgrey",
    "dodgerblue",
    "firebrick",
    "floralwhite",
    "forestgreen",
    "fuchsia",
    "gainsboro",
    "ghostwhite",
    "gold",
    "goldenrod",
    "gray",
    "green",
    "greenyellow",
    "grey",
    "honeydew",
    "hotpink",
    "indianred",
    "indigo",
    "ivory",
    "khaki",
    "lavender",
    "lavenderblush",
    "lawngreen",
    "lemonchiffon",
    "lightblue",
    "lightcoral",
    "lightcyan",
    "lightgoldenrodyellow",
    "lightgray",
    "lightgreen",
    "lightgrey",
    "lightpink",
    "lightsalmon",
    "lightseagreen",
    "lightskyblue",
    "lightslategray",
    "lightslategrey",
    "lightsteelblue",
    "lightyellow",
    "lime",
    "limegreen",
    "linen",
    "magenta",
    "maroon",
    "mediumaquamarine",
    "mediumblue",
    "mediumorchid",
    "mediumpurple",
    "mediumseagreen",
    "mediumslateblue",
    "mediumspringgreen",
    "mediumturquoise",
    "mediumvioletred",
    "midnightblue",
    "mintcream",
    "mistyrose",
    "moccasin",
    "navajowhite",
    "navy",
    "oldlace",
    "olive",
    "olivedrab",
    "orange",
    "orangered",
    "orchid",
    "palegoldenrod",
    "palegreen",
    "paleturquoise",
    "palevioletred",
    "papayawhip",
    "peachpuff",
    "peru",
    "pink",
    "plum",
    "powderblue",
    "purple",
    "rebeccapurple",
    "red",
    "rosybrown",
    "royalblue",
    "saddlebrown",
    "salmon",
    "sandybrown",
    "seagreen",
    "seashell",
    "sienna",
    "silver",
    "skyblue",
    "slateblue",
    "slategray",
    "slategrey",
    "snow",
    "springgreen",
    "steelblue",
    "tan",
    "teal",
    "thistle",
    "tomato",
    "transparent",
    "turquoise",
    "violet",
    "wheat",
    "white",
    "whitesmoke",
    "yellow",
    "yellowgreen",
]);

const HEX_COLOR_RE = /^#(?:[0-9a-f]{3}|[0-9a-f]{4}|[0-9a-f]{6}|[0-9a-f]{8})$/i;
const RGB_COMMA_RE = /^rgba?\(\s*(\d+(?:\.\d+)?%?)\s*,\s*(\d+(?:\.\d+)?%?)\s*,\s*(\d+(?:\.\d+)?%?)(?:\s*,\s*(\d*\.?\d+%?))?\s*\)$/i;
const RGB_SPACE_RE = /^rgba?\(\s*(\d+(?:\.\d+)?%?)\s+(\d+(?:\.\d+)?%?)\s+(\d+(?:\.\d+)?%?)(?:\s*\/\s*(\d*\.?\d+%?))?\s*\)$/i;
const HSL_COMMA_RE = /^hsla?\(\s*(-?\d+(?:\.\d+)?(?:deg|rad|grad|turn)?)\s*,\s*(\d+(?:\.\d+)?)%\s*,\s*(\d+(?:\.\d+)?)%(?:\s*,\s*(\d*\.?\d+%?))?\s*\)$/i;
const HSL_SPACE_RE = /^hsla?\(\s*(-?\d+(?:\.\d+)?(?:deg|rad|grad|turn)?)\s+(\d+(?:\.\d+)?)%\s+(\d+(?:\.\d+)?)%(?:\s*\/\s*(\d*\.?\d+%?))?\s*\)$/i;
const UNSAFE_CSS_VALUE_RE = /[;\\"'<>!]|\/\*|\*\/|\burl\s*\(|\bexpression\s*\(|\bvar\s*\(|\bcalc\s*\(|@import|javascript:/i;

function isValidRgbChannel(token: string) {
    if (token.endsWith("%")) {
        const value = Number(token.slice(0, -1));
        return Number.isFinite(value) && value >= 0 && value <= 100;
    }
    const value = Number(token);
    return Number.isFinite(value) && value >= 0 && value <= 255;
}

function isValidAlpha(token?: string) {
    if (token === undefined) return true;
    if (token.endsWith("%")) {
        const value = Number(token.slice(0, -1));
        return Number.isFinite(value) && value >= 0 && value <= 100;
    }
    const value = Number(token);
    return Number.isFinite(value) && value >= 0 && value <= 1;
}

export function isSafeCanvasRichTextColor(rawValue: string) {
    const value = rawValue.trim();
    if (!value || UNSAFE_CSS_VALUE_RE.test(value)) return false;
    if (HEX_COLOR_RE.test(value)) return true;
    if (CSS_NAMED_COLORS.has(value.toLowerCase())) return true;
    const rgbMatch = RGB_COMMA_RE.exec(value) || RGB_SPACE_RE.exec(value);
    if (rgbMatch) {
        return isValidRgbChannel(rgbMatch[1]) && isValidRgbChannel(rgbMatch[2]) && isValidRgbChannel(rgbMatch[3]) && isValidAlpha(rgbMatch[4]);
    }
    const hslMatch = HSL_COMMA_RE.exec(value) || HSL_SPACE_RE.exec(value);
    if (hslMatch) {
        const hue = Number(hslMatch[1].replace(/(?:deg|rad|grad|turn)$/i, ""));
        const sat = Number(hslMatch[2]);
        const light = Number(hslMatch[3]);
        return Number.isFinite(hue) && Number.isFinite(sat) && sat >= 0 && sat <= 100 && Number.isFinite(light) && light >= 0 && light <= 100 && isValidAlpha(hslMatch[4]);
    }
    return false;
}

export function sanitizeCanvasRichTextStyle(style: string): string {
    if (!style) return "";
    const declarations: string[] = [];
    for (const part of style.split(";")) {
        const trimmed = part.trim();
        if (!trimmed) continue;
        const colonIndex = trimmed.indexOf(":");
        if (colonIndex <= 0) continue;
        const property = trimmed.slice(0, colonIndex).trim().toLowerCase();
        const value = trimmed.slice(colonIndex + 1).trim();
        if (!value || UNSAFE_CSS_VALUE_RE.test(value)) continue;
        if (property === "text-align") {
            const normalized = value.toLowerCase();
            if (SAFE_TEXT_ALIGN_VALUES.has(normalized)) declarations.push(`text-align: ${normalized}`);
            continue;
        }
        if ((property === "color" || property === "background-color") && isSafeCanvasRichTextColor(value)) {
            declarations.push(`${property}: ${value}`);
        }
    }
    return declarations.join("; ");
}

export function isSafeCanvasRichTextLink(href: string) {
    const value = href.trim();
    if (!value) return false;
    try {
        const base = typeof window !== "undefined" ? window.location.origin : "http://localhost";
        const url = new URL(value, base);
        return ["http:", "https:", "mailto:", "tel:"].includes(url.protocol);
    } catch {
        return false;
    }
}

type RichTextMark = {
    type?: string;
    attrs?: Record<string, unknown>;
};

type RichTextNode = {
    type?: string;
    text?: string;
    attrs?: Record<string, unknown>;
    marks?: RichTextMark[];
    content?: RichTextNode[];
};

function escapeHTML(value: string) {
    return value.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;").replace(/'/g, "&#39;");
}

function renderAlignAttr(attrs?: Record<string, unknown>) {
    const raw = typeof attrs?.textAlign === "string" ? attrs.textAlign.split(";")[0].trim().toLowerCase() : "";
    if (!raw || !SAFE_TEXT_ALIGN_VALUES.has(raw)) return "";
    return ` style="text-align: ${raw}"`;
}

function wrapMark(inner: string, mark: RichTextMark): string {
    switch (mark.type) {
        case "bold":
            return `<strong>${inner}</strong>`;
        case "italic":
            return `<em>${inner}</em>`;
        case "strike":
            return `<s>${inner}</s>`;
        case "underline":
            return `<u>${inner}</u>`;
        case "code":
            return `<code>${inner}</code>`;
        case "textStyle": {
            const color = typeof mark.attrs?.color === "string" ? mark.attrs.color.trim() : "";
            if (!color || !isSafeCanvasRichTextColor(color)) return `<span>${inner}</span>`;
            return `<span style="color: ${escapeHTML(color)}">${inner}</span>`;
        }
        case "highlight": {
            const color = typeof mark.attrs?.color === "string" ? mark.attrs.color.trim() : "";
            if (color && isSafeCanvasRichTextColor(color)) {
                return `<mark data-color="${escapeHTML(color)}" style="background-color: ${escapeHTML(color)}">${inner}</mark>`;
            }
            return `<mark>${inner}</mark>`;
        }
        case "link": {
            const href = typeof mark.attrs?.href === "string" ? mark.attrs.href.trim() : "";
            if (!href || !isSafeCanvasRichTextLink(href)) return `<a>${inner}</a>`;
            const target = typeof mark.attrs?.target === "string" && /^_(blank|self|parent|top)$/.test(mark.attrs.target) ? ` target="${mark.attrs.target}"` : "";
            return `<a href="${escapeHTML(href)}"${target} rel="noopener noreferrer nofollow">${inner}</a>`;
        }
        default:
            return inner;
    }
}

function renderRichTextNode(node: RichTextNode): string {
    if (!node || typeof node !== "object") return "";
    if (node.type === "text") {
        let html = escapeHTML(typeof node.text === "string" ? node.text : "");
        if (Array.isArray(node.marks)) {
            for (const mark of node.marks) {
                html = wrapMark(html, mark);
            }
        }
        return html;
    }
    const children = Array.isArray(node.content) ? node.content.map(renderRichTextNode).join("") : "";
    switch (node.type) {
        case "doc":
            return children;
        case "paragraph":
            return `<p${renderAlignAttr(node.attrs)}>${children}</p>`;
        case "heading": {
            const rawLevel = Number(node.attrs?.level);
            const level = rawLevel === 1 || rawLevel === 2 || rawLevel === 3 ? rawLevel : 2;
            return `<h${level}${renderAlignAttr(node.attrs)}>${children}</h${level}>`;
        }
        case "bulletList":
            return `<ul>${children}</ul>`;
        case "orderedList": {
            const start = Number(node.attrs?.start);
            const startAttr = Number.isInteger(start) && start > 1 ? ` start="${start}"` : "";
            return `<ol${startAttr}>${children}</ol>`;
        }
        case "listItem":
            return `<li>${children}</li>`;
        case "blockquote":
            return `<blockquote>${children}</blockquote>`;
        case "codeBlock":
            return `<pre><code>${children}</code></pre>`;
        case "hardBreak":
            return "<br>";
        case "horizontalRule":
            return "<hr>";
        default:
            return children;
    }
}

/**
 * 纯函数 TipTap JSONContent -> 消毒 HTML 序列化器。
 * 画布只读预览节点无需静态引入 356KB 的 @tiptap/ProseMirror，编辑弹窗再按需加载完整编辑器。
 */
export function canvasRichTextHTML(document?: Record<string, unknown>) {
    if (!document || typeof document !== "object") return "";
    try {
        const root = document as RichTextNode;
        if (root.type !== "doc" && !Array.isArray(root.content)) return "";
        return renderRichTextNode(root);
    } catch {
        return "";
    }
}
