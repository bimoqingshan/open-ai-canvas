import { useEffect, useState } from "react";
import { Cpu } from "lucide-react";

import { cn } from "@/lib/utils";
import type { LobeIconComponent } from "./model-logo-loaders";

type ModelLogoLoadersModule = typeof import("./model-logo-loaders");

let resolvedLoadersModule: ModelLogoLoadersModule | null = null;
let loadersModulePromise: Promise<ModelLogoLoadersModule> | null = null;

function loadModelLogoLoaders(): Promise<ModelLogoLoadersModule> {
    if (resolvedLoadersModule) return Promise.resolve(resolvedLoadersModule);
    if (!loadersModulePromise) {
        loadersModulePromise = import("./model-logo-loaders")
            .then((mod) => {
                resolvedLoadersModule = mod;
                return mod;
            })
            .catch((error) => {
                loadersModulePromise = null;
                throw error;
            });
    }
    return loadersModulePromise;
}

export function ModelLogo({ icon: rawIcon, size = 18, className }: { icon?: string; size?: number; className?: string }) {
    const [Icon, setIcon] = useState<LobeIconComponent | undefined>(() => (rawIcon && resolvedLoadersModule ? resolvedLoadersModule.getCachedModelLogo(rawIcon) : undefined));

    useEffect(() => {
        let cancelled = false;
        if (!rawIcon) {
            setIcon(undefined);
            return () => {
                cancelled = true;
            };
        }
        const cached = resolvedLoadersModule?.getCachedModelLogo(rawIcon);
        if (cached) {
            setIcon(() => cached);
            return () => {
                cancelled = true;
            };
        }
        setIcon(undefined);
        void loadModelLogoLoaders()
            .then((mod) => mod.loadModelLogo(rawIcon))
            .then((loaded) => {
                if (!cancelled) setIcon(() => loaded);
            })
            .catch(() => {
                if (!cancelled) setIcon(undefined);
            });
        return () => {
            cancelled = true;
        };
    }, [rawIcon]);

    if (!Icon) return <Cpu className={cn("shrink-0 text-foreground/45", className)} size={size} aria-hidden />;
    return <Icon size={size} className={cn("shrink-0", className)} aria-hidden />;
}
