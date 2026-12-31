import { useLayoutEffect, useRef, useState } from "react";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { Alert, App, Button } from "antd";
import { useTranslation } from "react-i18next";

import { CanvasAgentSkillLibraryModal } from "@/components/canvas/canvas-agent-skill-library-modal";
import "@/components/canvas/canvas-cloud-agent.css";
import { curationQuery, useSkillCuration } from "@/components/skills/use-skill-curation";
import { useDebouncedValue } from "@/hooks/use-debounced-value";
import { canvasThemes } from "@/lib/canvas-theme";
import { captureSkillLibraryAccess, isSkillLibraryAccessCurrent, useSkillLibraryAccess } from "@/lib/skill-access";
import { addSkill, listAddedSkills, listSkillLibraryCategories, listSkills, type Skill } from "@/services/api/skills";
import { SKILL_RUNTIME_PROFILES } from "@/services/skill-runtime";
import { useActiveTheme } from "@/stores/canvas/use-canvas-theme-store";
import { useUserStore } from "@/stores/use-user-store";

const creationLimit = SKILL_RUNTIME_PROFILES.creation.maxSkills;

type CreationSkillModalProps = {
    open: boolean;
    installedSkills: Skill[];
    selectedSkillIds: string[];
    onClose: () => void;
    onToggle: (skillId: string) => void;
    onInstalledSkillsChange: (skills: Skill[]) => void;
};

export function CreationSkillModal(props: CreationSkillModalProps) {
    const allowed = useSkillLibraryAccess();
    const userId = useUserStore((state) => state.user?.id);
    if (!props.open || !allowed || !userId) return null;
    return <SkillPicker key={userId} userId={userId} {...props} />;
}

function SkillPicker({ userId, installedSkills, selectedSkillIds, onClose, onToggle, onInstalledSkillsChange }: CreationSkillModalProps & { userId: string }) {
    const { t } = useTranslation();
    const { message } = App.useApp();
    const theme = canvasThemes[useActiveTheme()];
    const curationState = useSkillCuration();
    const [platformCategory, setPlatformCategory] = useState("");
    const [category, setCategory] = useState("all");
    const [search, setSearch] = useState("");
    const keyword = useDebouncedValue(search.trim(), 250);
    const platform = curationQuery(curationState.curation, platformCategory);
    const tag = category === "all" || curationState.curation?.enabled ? undefined : category;
    const market = useInfiniteQuery({
        queryKey: ["skills", "creation-market", userId, keyword, tag, platform],
        queryFn: ({ pageParam, signal }) => listSkills({ scope: "public", ...platform, tag, search: keyword || undefined, page: pageParam, pageSize: 20, sort: "popular" }, signal),
        initialPageParam: 1,
        getNextPageParam: (page) => (page.hasMore ? page.page + 1 : undefined),
        retry: false,
        gcTime: 0,
    });
    const installed = useQuery({
        queryKey: ["skills", "creation-installed", userId],
        queryFn: () => listAddedSkills(),
        refetchOnWindowFocus: false,
        retry: false,
        gcTime: 0,
    });
    const folders = useQuery({
        queryKey: ["skills", "creation-folders", userId],
        queryFn: () => listSkillLibraryCategories(),
        gcTime: 0,
    });

    const library = useRef(installedSkills);
    useLayoutEffect(() => {
        if (!installed.data) return;
        library.current = installed.data.skills;
        onInstalledSkillsChange(installed.data.skills);
    }, [installed.data, onInstalledSkillsChange]);
    const selection = useRef<{ ids: string[]; toggle: (id: string) => void } | null>(null);
    useLayoutEffect(() => {
        selection.current = { ids: selectedSkillIds, toggle: onToggle };
        return () => {
            selection.current = null;
        };
    }, [selectedSkillIds, onToggle]);

    const install = async (skill: Skill) => {
        const access = captureSkillLibraryAccess();
        if (!access) return;
        try {
            const { skill: added } = await addSkill(skill.skillId);
            if (!selection.current || !isSkillLibraryAccessCurrent(access)) return;
            // 两张卡可以同时安装，按完成时的技能库合并，避免后返回的请求覆盖前一个。
            library.current = [...library.current.filter((item) => item.skillId !== added.skillId), added];
            onInstalledSkillsChange(library.current);
            if (selection.current.ids.includes(added.skillId)) return;
            if (selection.current.ids.length >= creationLimit) {
                void message.warning(t("canvasA.skillLibrary.pinLimitTitle", { limit: creationLimit }));
                return;
            }
            selection.current.toggle(added.skillId);
        } catch (error) {
            if (selection.current && isSkillLibraryAccessCurrent(access)) void message.error(error instanceof Error ? error.message : t("canvasA.skillSuggestion.installFailed"));
        }
    };

    const installedIds = new Set(installedSkills.filter((item) => item.isAdded).map((item) => item.skillId));
    const marketSkills = new Map<string, Skill>();
    for (const page of market.data?.pages || []) {
        for (const skill of page.skills) marketSkills.set(skill.skillId, { ...skill, isAdded: installedIds.has(skill.skillId) });
    }
    const libraryError = installed.error || folders.error;
    const searching = keyword !== search.trim();
    return (
        <CanvasAgentSkillLibraryModal
            open
            theme={theme}
            creationLimit={creationLimit}
            curationState={curationState}
            platformCategory={platformCategory}
            onPlatformCategoryChange={(value) => {
                setPlatformCategory(value);
                setCategory("all");
            }}
            installedSkills={installed.data ? installedSkills : []}
            marketSkills={installed.data && !searching ? [...marketSkills.values()] : []}
            selectedSkillIds={selectedSkillIds}
            categories={market.data?.pages[0]?.categories || []}
            libraryCategories={folders.data?.categories || []}
            category={category}
            search={search}
            loading={installed.isPending || market.isFetching || searching}
            hasMore={Boolean(installed.data) && !searching && (market.hasNextPage || market.isError)}
            loadError={market.error?.message}
            presets={libraryError && <Alert type="warning" title={libraryError.message} action={<Button onClick={() => void (installed.error ? installed.refetch() : folders.refetch())}>{t("common.retry")}</Button>} />}
            onClose={onClose}
            onCategoryChange={setCategory}
            onSearch={setSearch}
            onToggle={onToggle}
            onInstall={install}
            onLoadMore={async () => {
                if (market.isFetching || searching) return;
                if (market.isError && !market.isFetchNextPageError) await market.refetch();
                else await market.fetchNextPage();
            }}
        />
    );
}
