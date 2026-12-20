import { describe, expect, test } from "bun:test";
import { workspaceApiPath } from "@/lib/workspace-routes";

describe("workspaceApiPath", () => {
    test("passes through account-scoped and global library prefixes in team workspace", () => {
        const teamId = "team_123";
        expect(workspaceApiPath("/referral", teamId)).toBe("/referral");
        expect(workspaceApiPath("/referral/invitees", teamId)).toBe("/referral/invitees");
        expect(workspaceApiPath("/traffic/events", teamId, "post")).toBe("/traffic/events");
        expect(workspaceApiPath("/style-profiles", teamId)).toBe("/style-profiles");
        expect(workspaceApiPath("/pose-library/poses", teamId)).toBe("/pose-library/poses");
        expect(workspaceApiPath("/pose-library/use", teamId, "post")).toBe("/pose-library/use");
        expect(workspaceApiPath("/tools?type=style", teamId)).toBe("/tools?type=style");
    });

    test("rewrites team workspace content routes", () => {
        const teamId = "team_123";
        expect(workspaceApiPath("/canvas-projects/p1", teamId)).toBe("/teams/team_123/workspace/canvas-projects/p1");
        expect(workspaceApiPath("/assets?page=1", teamId)).toBe("/teams/team_123/workspace/assets?page=1");
        expect(workspaceApiPath("/tasks", teamId, "post")).toBe("/teams/team_123/workspace/tasks");
    });

    test("rejects unsupported endpoints inside team workspace", () => {
        expect(() => workspaceApiPath("/characters", "team_123")).toThrow("此功能尚未在当前团队空间开放");
        expect(() => workspaceApiPath("/referrals", "team_123")).toThrow("此功能尚未在当前团队空间开放");
        expect(() => workspaceApiPath("/site-traffic", "team_123")).toThrow("此功能尚未在当前团队空间开放");
    });
});
