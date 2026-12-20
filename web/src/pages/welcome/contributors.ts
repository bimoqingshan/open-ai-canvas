import readmeMarkdown from "../../../../README.md?raw";

import { parseContributors } from "./contributors-parse";

export type { WelcomeContributor } from "./contributors-parse";

function resolveContributorAvatar(avatarPath: string) {
    const match = avatarPath.match(/(?:^|\/)(user-[^/]+)\.[^./]+$/i);
    if (!match) return undefined;
    return `/welcome/contributors/${encodeURIComponent(match[1])}.webp`;
}

export const welcomeContributors = parseContributors(readmeMarkdown, resolveContributorAvatar);
