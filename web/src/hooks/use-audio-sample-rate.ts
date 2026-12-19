import { useEffect, useState } from "react";

import { probeAudioSampleRate } from "@/services/audio-sample-rate-probe";

/** 按需读取音频源采样率（Hz）；读取中或无法识别时为 undefined。 */
export function useAudioSampleRate(storageKey: string | undefined, url: string, enabled = true) {
    const key = storageKey || url;
    const [result, setResult] = useState<{ key: string; sampleRate?: number } | null>(null);
    useEffect(() => {
        if (!key || !enabled) return;
        const controller = new AbortController();
        void probeAudioSampleRate(storageKey, url, controller.signal).then((sampleRate) => {
            if (!controller.signal.aborted) setResult({ key, sampleRate });
        });
        return () => {
            controller.abort();
        };
    }, [enabled, key, storageKey, url]);
    return result?.key === key ? result.sampleRate : undefined;
}
