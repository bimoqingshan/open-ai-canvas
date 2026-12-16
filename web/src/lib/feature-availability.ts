import { getFeatureAvailability } from "@/services/api/auth";
import { useUserStore } from "@/stores/use-user-store";

export async function refreshFeatureAvailability() {
    const payload = await getFeatureAvailability();
    useUserStore.getState().setFeatures(payload.features);
    return payload.features;
}
