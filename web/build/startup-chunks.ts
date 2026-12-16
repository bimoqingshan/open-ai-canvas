import type { Plugin } from "vite";

/** Keep the startup dependency graph together without pulling in lazy routes. */
export function startupChunks(): Plugin {
    const startupModules = new Set<string>();
    const entryModules = new Set<string>();
    const welcomeModules = new Set<string>();
    return {
        name: "canvas-startup-chunks",
        apply: "build",
        buildEnd(error) {
            if (error) return;
            const visit = (id: string, target: Set<string>) => {
                if (target.has(id)) return;
                target.add(id);
                const info = this.getModuleInfo(id);
                for (const dependency of info?.importedIds || []) visit(dependency, target);
            };
            for (const id of this.getModuleIds()) {
                if (/[\\/]src[\\/]main\.tsx$/.test(id)) visit(id, entryModules);
                if (/[\\/]src[\\/]application\.tsx$/.test(id)) visit(id, startupModules);
                if (/[\\/]src[\\/]welcome-application\.tsx$/.test(id)) visit(id, welcomeModules);
            }
        },
        outputOptions(options) {
            const splitting = typeof options.codeSplitting === "object" ? options.codeSplitting : {};
            return {
                ...options,
                codeSplitting: {
                    ...splitting,
                    groups: [
                        ...(splitting.groups || []),
                        {
                            name: "app-bootstrap",
                            // 排除与 /welcome 欢迎页共享的轻量模块，防止欢迎页反向拉入整包 app-bootstrap JS/CSS。
                            test: (id) => startupModules.has(id) && !entryModules.has(id) && !welcomeModules.has(id),
                            // Dedicated framework groups remain authoritative.
                            priority: 5,
                            minSize: 0,
                            includeDependenciesRecursively: false,
                        },
                    ],
                },
            };
        },
    };
}
