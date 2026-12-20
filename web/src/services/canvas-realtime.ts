import { registerSessionCacheCleaner } from "@/lib/session-cache-registry";
import { apiBaseURL } from "@/services/api/request";
import { getActiveUserScope } from "@/lib/user-scope";
import { canvasRealtimeURL, createCanvasRealtimeClient, type CanvasRealtimeEvent, type CanvasRealtimeSnapshot, type PresenceNode, type PresencePoint } from "./canvas-realtime-client";

const clients = new Map<string, { client: ReturnType<typeof createCanvasRealtimeClient>; consumers: number }>();
const keyFor = (canvasId: string) => JSON.stringify([getActiveUserScope(), canvasId]);

export function subscribeCanvasRealtime(canvasId: string, listener: (state: CanvasRealtimeSnapshot, event: CanvasRealtimeEvent) => void) {
    const key = keyFor(canvasId);
    const scope = getActiveUserScope();
    let entry = clients.get(key);
    if (entry?.client.isStopped()) {
        clients.delete(key);
        entry = undefined;
    }
    if (!entry) {
        entry = { client: createCanvasRealtimeClient({ url: canvasRealtimeURL(apiBaseURL, canvasId, window.location.href) }), consumers: 0 };
        clients.set(key, entry);
    }
    entry.consumers++;
    const unsubscribe = entry.client.subscribe((state, event) => {
        if (entry!.client.isStopped() && clients.get(key) === entry) {
            clients.delete(key);
        }
        if (scope === getActiveUserScope()) listener(state, event);
        else {
            entry!.client.close();
            if (clients.get(key) === entry) clients.delete(key);
        }
    });
    let closed = false;
    return () => {
        if (closed) return;
        closed = true;
        unsubscribe();
        if (--entry!.consumers <= 0) {
            entry!.client.close();
            if (clients.get(key) === entry) clients.delete(key);
        }
    };
}

export function updateCanvasPresence(canvasId: string, cursor: PresencePoint | null, drag: PresenceNode[] | null, immediate = false) {
    clients.get(keyFor(canvasId))?.client.update(cursor, drag, immediate);
}

export function closeAllCanvasRealtimeClients() {
    for (const [key, entry] of clients) {
        entry.client.close();
        clients.delete(key);
    }
}

registerSessionCacheCleaner(closeAllCanvasRealtimeClients);
