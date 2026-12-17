import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import type { Plugin } from "vite";

type AstIdentifier = { type: "Identifier"; name: string };
type AstLiteral = { type: "Literal"; value: unknown };
type AstImportSpecifier = {
    type: string;
    importKind?: string;
    imported?: AstIdentifier | AstLiteral;
    local?: AstIdentifier;
};
type AstImportDeclaration = {
    type: "ImportDeclaration";
    start: number;
    end: number;
    importKind?: string;
    source?: AstLiteral;
    specifiers?: AstImportSpecifier[];
};
type AstProgram = {
    body?: Array<{ type: string } & Partial<AstImportDeclaration>>;
};

function loadAntdExportMap(webDir: string): Map<string, string> {
    const map = new Map<string, string>();
    const entryPath = resolve(webDir, "node_modules/antd/es/index.js");
    const source = readFileSync(entryPath, "utf8");
    const exportRe = /export\s*\{\s*default\s+as\s+([A-Za-z0-9_$]+)\s*\}\s*from\s*['"]\.\/([^'"]+)['"]\s*;/g;
    for (const match of source.matchAll(exportRe)) {
        const [, exportName, subPath] = match;
        if (exportName && subPath) {
            map.set(exportName, `antd/es/${subPath}`);
        }
    }
    if (map.size === 0) {
        throw new Error(`antdDirectImports: failed to parse any exports from ${entryPath}`);
    }
    return map;
}

/**
 * Rewrites `import { Button, ConfigProvider } from "antd"` in application code into direct
 * `antd/es/<component>` default imports during production builds.
 *
 * Under Rolldown `strictExecutionOrder: true`, importing from the `antd/es/index.js` barrel
 * pulls all component init wrappers (including Table/DatePicker/Upload/Tree/QRCode/ColorPicker)
 * into the shared `vendor-antd` chunk, forcing `app-bootstrap` to statically download
 * `vendor-antd-heavy`. Rewriting to direct subpath imports preserves tree-shaking and keeps
 * heavy admin/editor components isolated to lazy routes.
 */
export function antdDirectImports(webDir: string): Plugin {
    let exportMap: Map<string, string> | null = null;
    return {
        name: "canvas-antd-direct-imports",
        apply: "build",
        enforce: "post",
        buildStart() {
            exportMap = loadAntdExportMap(webDir);
        },
        transform(code, id) {
            if (!exportMap || !/[\\/]src[\\/]/.test(id) || !code.includes("antd")) return null;
            const ast = this.parse(code) as AstProgram;
            const edits: Array<{ start: number; end: number; replacement: string }> = [];
            for (const node of ast.body || []) {
                if (node.type !== "ImportDeclaration" || node.importKind === "type" || node.source?.value !== "antd" || typeof node.start !== "number" || typeof node.end !== "number") continue;
                const specifiers = node.specifiers || [];
                if (specifiers.some((spec) => spec.type !== "ImportSpecifier")) continue;
                const directLines: string[] = [];
                const fallbackSpecifiers: string[] = [];
                for (const spec of specifiers) {
                    if (spec.importKind === "type") continue;
                    const importedName = spec.imported?.type === "Identifier" ? spec.imported.name : spec.imported?.type === "Literal" && typeof spec.imported.value === "string" ? spec.imported.value : "";
                    const localName = spec.local?.name || importedName;
                    if (!importedName || !localName) continue;
                    const targetPath = exportMap.get(importedName);
                    if (targetPath) {
                        directLines.push(`import ${localName} from "${targetPath}";`);
                    } else {
                        fallbackSpecifiers.push(localName === importedName ? importedName : `${importedName} as ${localName}`);
                    }
                }
                if (directLines.length === 0) continue;
                if (fallbackSpecifiers.length > 0) {
                    directLines.push(`import { ${fallbackSpecifiers.join(", ")} } from "antd";`);
                }
                edits.push({ start: node.start, end: node.end, replacement: directLines.join("\n") });
            }
            if (edits.length === 0) return null;
            let transformed = code;
            for (let i = edits.length - 1; i >= 0; i -= 1) {
                const edit = edits[i];
                transformed = `${transformed.slice(0, edit.start)}${edit.replacement}${transformed.slice(edit.end)}`;
            }
            return { code: transformed, map: null };
        },
    };
}
