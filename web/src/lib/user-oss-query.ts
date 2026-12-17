import { queryOptions } from "@tanstack/react-query";
import { getUserOSSSetting } from "@/services/api/resources";

export function userOSSSettingQuery(userId: string | undefined) {
    return queryOptions({
        queryKey: ["user-oss-setting", userId] as const,
        queryFn: async ({ signal }) => (await getUserOSSSetting(signal)).setting,
        staleTime: 60_000,
        gcTime: 5 * 60_000,
        refetchOnWindowFocus: false,
    });
}
