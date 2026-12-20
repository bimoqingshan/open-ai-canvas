import { useEffect, useState } from "react";
import { useSkillLibraryAccess } from "@/lib/skill-access";
import { useUserStore } from "@/stores/use-user-store";
import { getActiveUserScope } from "@/lib/user-scope";
import { getSkillCuration, type SkillCuration } from "@/services/api/skill-curation";

export function curationQuery(data: SkillCuration | null, value: string) {
    if (!data?.enabled || !value) return {};
    if (value.startsWith("root:")) return { platformRootId: value.slice(5) };
    return value === "__uncategorized__" ? { platformUncategorized: true } : { platformCategoryId: value };
}

export function useSkillCuration(active = true) {
    const allowed = useSkillLibraryAccess();
    const userId = useUserStore((state) => state.user?.id);
    const scope = `${getActiveUserScope()}:${userId || ""}`;
    const [result, setResult] = useState<{ scope: string; data: SkillCuration } | null>(null);
    const [error, setError] = useState("");
    const [reload, setReload] = useState(0);
    useEffect(() => {
        if (!allowed) {
            setResult(null);
            setError("");
            return;
        }
        if (!active) return;
        let cancelled = false;
        setError("");
        void getSkillCuration()
            .then((data) => {
                if (!cancelled) setResult({ scope, data });
            })
            .catch((reason) => {
                if (!cancelled) {
                    setResult(null);
                    setError(reason instanceof Error ? reason.message : String(reason));
                }
            });
        return () => {
            cancelled = true;
        };
    }, [active, allowed, reload, scope]);
    const curation = allowed && result?.scope === scope ? result.data : null;
    return { curation, error: allowed ? error : "", retry: () => setReload((value) => value + 1) };
}
