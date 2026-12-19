import { existsSync, readFileSync } from "node:fs";
import { resolve } from "node:path";
import type { Plugin } from "vite";

const VIRTUAL_ID = "virtual:model-logo-loaders";
const RESOLVED_ID = `\0${VIRTUAL_ID}`;
const ALLOWED_GROUPS = new Set(["model", "provider", "application"]);

type TocEntry = { id?: string; group?: string };

// Generates exactly one dynamic import per icon (preferring Color.js over Mono.js),
// eliminating 216 dead Mono.js chunks that import.meta.glob used to emit alongside Color.js.
export function modelLogoLoaders(webDir: string): Plugin {
    const iconsRoot = resolve(webDir, "node_modules/@lobehub/icons/es");
    const tocPath = resolve(iconsRoot, "toc.json");
    return {
        name: "canvas-model-logo-loaders",
        resolveId(id) {
            if (id === VIRTUAL_ID) return RESOLVED_ID;
            return null;
        },
        load(id) {
            if (id !== RESOLVED_ID) return null;
            const toc = JSON.parse(readFileSync(tocPath, "utf8")) as TocEntry[];
            const entries: string[] = [];
            const seen = new Set<string>();
            for (const item of toc) {
                const iconId = item.id?.trim();
                if (!iconId || seen.has(iconId) || !item.group || !ALLOWED_GROUPS.has(item.group)) continue;
                const colorFile = resolve(iconsRoot, iconId, "components/Color.js");
                const monoFile = resolve(iconsRoot, iconId, "components/Mono.js");
                const target = existsSync(colorFile) ? colorFile : existsSync(monoFile) ? monoFile : "";
                if (!target) continue;
                seen.add(iconId);
                entries.push(`  ${JSON.stringify(iconId)}: () => import(${JSON.stringify(target)}).then((m) => m.default),`);
            }
            return `export const iconLoaders = {\n${entries.join("\n")}\n};\n`;
        },
    };
}
