import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import type { Plugin } from "vite";

export function changelogContent(webDir: string): Plugin {
    const filePath = resolve(webDir, "../CHANGELOG.md");
    return {
        name: "canvas-changelog-content",
        configureServer(server) {
            server.middlewares.use((request, response, next) => {
                const path = (request.url ?? "").split("?", 1)[0];
                if (path !== "/changelog.md") return next();
                if (request.method !== "HEAD" && request.method !== "GET") {
                    response.statusCode = 405;
                    response.setHeader("Allow", "GET, HEAD");
                    return response.end();
                }
                const bytes = Buffer.from(readFileSync(filePath, "utf8"), "utf8");
                response.setHeader("Content-Type", "text/markdown; charset=utf-8");
                response.setHeader("Cache-Control", "no-cache");
                response.setHeader("Content-Length", bytes.byteLength);
                response.end(request.method === "HEAD" ? undefined : bytes);
            });
        },
        generateBundle() {
            this.emitFile({ type: "asset", fileName: "changelog.md", source: readFileSync(filePath, "utf8") });
        },
    };
}
