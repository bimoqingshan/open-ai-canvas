import { describe, expect, test } from "bun:test";
import { EcommerceDraftParseError, emptyEcommerceDraft, projectDraft, type EcommerceProject } from "../src/services/api/ecommerce";

const project = (draftJson: string) => ({ id: "proj-1", name: "测试项目", revision: 1, draftJson, planJson: "" }) as EcommerceProject;

describe("电商草稿解析", () => {
    test("draftJson 损坏时抛出带项目标识的错误而不是空草稿", () => {
        let error: unknown;
        try {
            projectDraft(project("{"));
        } catch (cause) {
            error = cause;
        }
        expect(error).toBeInstanceOf(EcommerceDraftParseError);
        expect((error as Error).message).toContain("proj-1");
        expect(error).not.toEqual(emptyEcommerceDraft());
    });

    test("拒绝把数组、标量或空值解释为默认草稿", () => {
        for (const raw of ["[]", "42", "null"]) expect(() => projectDraft(project(raw))).toThrow(EcommerceDraftParseError);
    });

    test("合法草稿仍正常恢复并补齐默认值", () => {
        const restored = projectDraft(project(JSON.stringify({ productName: "水杯" })));
        expect(restored.productName).toBe("水杯");
        expect(restored.platform).toBe(emptyEcommerceDraft().platform);
    });
});
