import { App } from "antd";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";

import type { CanvasZoomProfile } from "@/lib/canvas/canvas-wheel";
import type { CanvasDotSpacing } from "@/lib/canvas/canvas-live-viewport";
import { getActiveUserScope, scopedLocalStorage } from "@/lib/user-scope";

type Preferences = {
    dotSpacing: CanvasDotSpacing;
    zoomProfile: CanvasZoomProfile;
    snapToGrid: boolean;
};

const storageKey = "open-ai-canvas:interaction-preferences";
const defaults: Preferences = { dotSpacing: "adaptive", zoomProfile: "auto", snapToGrid: false };

function readPreferences() {
    try {
        const saved = JSON.parse(scopedLocalStorage.getItem(storageKey) ?? "null") as Partial<Preferences> | null;
        const values: Preferences = {
            dotSpacing: saved?.dotSpacing === "sparse" ? "sparse" : defaults.dotSpacing,
            zoomProfile: saved?.zoomProfile === "standard" || saved?.zoomProfile === "sensitive" ? saved.zoomProfile : defaults.zoomProfile,
            snapToGrid: saved?.snapToGrid === true,
        };
        return { values, failed: false };
    } catch {
        return { values: defaults, failed: true };
    }
}

export function useCanvasInteractionPreferences(scope: string) {
    const { message } = App.useApp();
    const { t } = useTranslation();
    const [snapshot, setSnapshot] = useState(() => ({ scope, ...readPreferences() }));
    const { values, failed } = useMemo(() => (snapshot.scope === scope ? snapshot : readPreferences()), [scope, snapshot]);
    useEffect(() => {
        if (failed) void message.warning(t("canvasA.appearance.preferencesReadFailed"));
    }, [failed, message, t]);

    const update = useCallback(
        (patch: Partial<Preferences>) => {
            if (scope !== getActiveUserScope()) return;
            const next = { ...values, ...patch };
            setSnapshot({ scope, values: next, failed: false });
            try {
                scopedLocalStorage.setItem(storageKey, JSON.stringify(next));
            } catch {
                void message.warning(t("canvasA.appearance.preferencesWriteFailed"));
            }
        },
        [message, scope, t, values],
    );
    return useMemo(() => ({ ...values, update }), [values, update]);
}

export type CanvasInteractionPreferences = ReturnType<typeof useCanvasInteractionPreferences>;
