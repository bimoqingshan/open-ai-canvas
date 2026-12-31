import { lazy, Suspense, useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { App } from "antd";
import { useTranslation } from "react-i18next";
import { ensureI18nAreas } from "@/i18n";
import { captureSkillLibraryAccess, isSkillLibraryAccessCurrent, useSkillLibraryAccess } from "@/lib/skill-access";
import type { Skill } from "@/services/api/skills";
import { SKILL_RUNTIME_PROFILES } from "@/services/skill-runtime";
import { useUserStore } from "@/stores/use-user-store";
import { creationSkillID, type CreationReference } from "./creation-references";

const SkillModal = lazy(async () => {
    await ensureI18nAreas(["canvasA"]);
    return { default: (await import("./creation-skill-picker")).CreationSkillModal };
});

export function useCreationSkills(initialIDs: string[] = []) {
    const { message } = App.useApp();
    const { t } = useTranslation();
    const enabled = useSkillLibraryAccess();
    const userID = useUserStore((state) => state.user?.id);
    const [open, setOpen] = useState(false);
    const [installed, setInstalled] = useState<Skill[]>([]);
    const [selectedIDs, setSelectedIDs] = useState(initialIDs);
    const [ready, setReady] = useState(false);
    const request = useRef<Promise<Skill[]> | null>(null);
    const owner = useRef(userID);
    useLayoutEffect(() => {
        if (!enabled || owner.current !== userID) {
            setOpen(false);
            setSelectedIDs([]);
            setInstalled([]);
            setReady(false);
            request.current = null;
        }
        owner.current = userID;
    }, [enabled, userID]);

    const updateInstalled = useCallback((skills: Skill[]) => {
        request.current = null;
        setInstalled(skills);
        setReady(true);
    }, []);
    const read = useCallback(() => {
        const access = captureSkillLibraryAccess();
        if (!access) return Promise.resolve([]);
        if (ready) return Promise.resolve(installed);
        if (request.current) return request.current;
        const pending = import("@/services/api/skills")
            .then(({ listAddedSkills }) => listAddedSkills())
            .then(({ skills }) => {
                if (request.current === pending && isSkillLibraryAccessCurrent(access)) updateInstalled(skills);
                return skills;
            })
            .catch((error) => {
                if (request.current === pending) request.current = null;
                throw error;
            });
        request.current = pending;
        return pending;
    }, [installed, ready, updateInstalled]);
    const load = useCallback(() => {
        const access = captureSkillLibraryAccess();
        if (!access || request.current || ready) return;
        void read().catch((error) => {
            if (isSkillLibraryAccessCurrent(access)) message.error(error instanceof Error ? error.message : t("create.page.skillContextFailed"));
        });
    }, [message, ready, read, t]);
    useEffect(() => {
        if (selectedIDs.length) load();
    }, [load, selectedIDs.length]);
    const limit = SKILL_RUNTIME_PROFILES.creation.maxSkills;
    const toggle = (id: string) => {
        setSelectedIDs((ids) => (ids.includes(id) ? ids.filter((value) => value !== id) : ids.length < limit ? [...ids, id] : ids));
    };
    const selection = (references: CreationReference[]) => {
        if (!enabled) return;
        return {
            open: () => setOpen(true),
            toggle,
            selected: selectedIDs.map((id) => ({
                id,
                name: installed.find((skill) => skill.skillId === id)?.skillName || references.find((item) => creationSkillID(item) === id)?.label || id,
            })),
        };
    };
    return {
        enabled,
        installed,
        ready,
        selectedIDs,
        setSelectedIDs,
        load,
        read,
        selection,
        modal:
            enabled && open ? (
                <Suspense fallback={null}>
                    <SkillModal key={userID} open installedSkills={installed} selectedSkillIds={selectedIDs} onClose={() => setOpen(false)} onToggle={toggle} onInstalledSkillsChange={updateInstalled} />
                </Suspense>
            ) : null,
    };
}
