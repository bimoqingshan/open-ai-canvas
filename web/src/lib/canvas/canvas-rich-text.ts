import type { JSONContent } from "@tiptap/core";
import { generateHTML } from "@tiptap/core";
import CharacterCount from "@tiptap/extension-character-count";
import Color from "@tiptap/extension-color";
import Highlight from "@tiptap/extension-highlight";
import Placeholder from "@tiptap/extension-placeholder";
import TextAlign from "@tiptap/extension-text-align";
import { TextStyle } from "@tiptap/extension-text-style";
import StarterKit from "@tiptap/starter-kit";

export function createCanvasRichTextExtensions(placeholder?: string) {
    return [
        StarterKit.configure({ heading: { levels: [1, 2, 3] }, link: { openOnClick: false, autolink: true } }),
        TextAlign.configure({ types: ["heading", "paragraph"] }),
        TextStyle,
        Color.configure({ types: ["textStyle"] }),
        Highlight.configure({ multicolor: true }),
        CharacterCount,
        ...(placeholder ? [Placeholder.configure({ placeholder })] : []),
    ];
}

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

function isSafeCanvasRichTextColor(rawValue: string) {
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

export function canvasRichTextHTML(document?: Record<string, unknown>) {
    if (!document) return "";
    try {
        // 仅接受 Tiptap 结构化 JSON，不启用原始 HTML；输出链接与内联样式再按白名单收口。
        const template = window.document.createElement("template");
        template.innerHTML = generateHTML(document as JSONContent, createCanvasRichTextExtensions());
        template.content.querySelectorAll("a[href]").forEach((link) => {
            if (!isSafeCanvasRichTextLink(link.getAttribute("href") || "")) link.removeAttribute("href");
        });
        template.content.querySelectorAll("[style]").forEach((element) => {
            const sanitized = sanitizeCanvasRichTextStyle(element.getAttribute("style") || "");
            if (sanitized) element.setAttribute("style", sanitized);
            else element.removeAttribute("style");
        });
        template.content.querySelectorAll("[data-color]").forEach((element) => {
            if (!isSafeCanvasRichTextColor(element.getAttribute("data-color") || "")) element.removeAttribute("data-color");
        });
        return template.innerHTML;
    } catch {
        return "";
    }
}

export function isSafeCanvasRichTextLink(href: string) {
    const value = href.trim();
    if (!value) return false;
    try {
        const url = new URL(value, window.location.origin);
        return ["http:", "https:", "mailto:", "tel:"].includes(url.protocol);
    } catch {
        return false;
    }
}
