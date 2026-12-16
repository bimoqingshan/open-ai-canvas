import { describe, expect, test } from "bun:test";
import { Line, LineBasicMaterial, Mesh, MeshBasicMaterial, MeshStandardMaterial, PlaneGeometry, Scene, ShaderMaterial, Texture, type Material } from "three";

import { applyClaySceneMaterials, PREVIS_CLAY_ORIGINAL_MATERIAL_KEY, restoreClayOriginalMaterials } from "../src/lib/canvas/previs/previs-clay-materials";
import { disposePrevisModelResources } from "../src/lib/canvas/previs/previs-resources";

const geometry = new PlaneGeometry(1, 1);

describe("世界引擎白膜材质切换", () => {
    test("标准材质 mesh 换成 clay，恢复后还原为原材质", () => {
        const scene = new Scene();
        const original = new MeshStandardMaterial({ color: "#ff0000" });
        const mesh = new Mesh(geometry, original);
        scene.add(mesh);
        const restore = applyClaySceneMaterials(scene);
        expect(mesh.material).not.toBe(original);
        expect(mesh.material).toBeInstanceOf(MeshStandardMaterial);
        restore();
        expect(mesh.material).toBe(original);
    });

    test("带 uniforms 的 shader 材质保持原样（Grid 逐帧崩溃回归）", () => {
        const scene = new Scene();
        const shader = new ShaderMaterial({ uniforms: { worldCamProjPosition: { value: null } } });
        const grid = new Mesh(geometry, shader);
        scene.add(grid);
        const restore = applyClaySceneMaterials(scene);
        expect(grid.material).toBe(shader);
        restore();
        expect(grid.material).toBe(shader);
    });

    test("previsActor mesh 与非 Mesh 对象不受影响", () => {
        const scene = new Scene();
        const actorMaterial = new MeshBasicMaterial();
        const actor = new Mesh(geometry, actorMaterial);
        actor.userData.previsActor = true;
        const line = new Line(geometry, new LineBasicMaterial());
        scene.add(actor, line);
        const restore = applyClaySceneMaterials(scene);
        expect(actor.material).toBe(actorMaterial);
        expect(line.material).toBeInstanceOf(LineBasicMaterial);
        restore();
        expect(actor.material).toBe(actorMaterial);
    });

    test("材质数组混入 uniforms 材质时整组跳过", () => {
        const scene = new Scene();
        const materials: Material[] = [new MeshStandardMaterial(), new ShaderMaterial({ uniforms: {} })];
        const mesh = new Mesh(geometry, materials);
        scene.add(mesh);
        const restore = applyClaySceneMaterials(scene);
        expect(mesh.material).toBe(materials);
        restore();
        expect(mesh.material).toBe(materials);
    });

    test("白膜模式下模型卸载前还原原材质，不误销毁共享 clay 材质且正确释放原材质与纹理", () => {
        const scene = new Scene();
        const texture = new Texture();
        const original = new MeshStandardMaterial({ color: "#336699", map: texture });
        const otherOriginal = new MeshStandardMaterial({ color: "#993366" });
        const modelMesh = new Mesh(new PlaneGeometry(1, 1), original);
        const otherMesh = new Mesh(new PlaneGeometry(1, 1), otherOriginal);
        scene.add(modelMesh, otherMesh);

        let originalDisposed = 0;
        let textureDisposed = 0;
        let clayDisposed = 0;
        const origDispose = original.dispose.bind(original);
        original.dispose = () => {
            originalDisposed += 1;
            origDispose();
        };
        const texDispose = texture.dispose.bind(texture);
        texture.dispose = () => {
            textureDisposed += 1;
            texDispose();
        };

        const restore = applyClaySceneMaterials(scene);
        const sharedClay = modelMesh.material as MeshStandardMaterial;
        expect(sharedClay).toBe(otherMesh.material as MeshStandardMaterial);
        expect(modelMesh.userData[PREVIS_CLAY_ORIGINAL_MATERIAL_KEY]).toBe(original);

        const clayDispose = sharedClay.dispose.bind(sharedClay);
        sharedClay.dispose = () => {
            clayDisposed += 1;
            clayDispose();
        };

        restoreClayOriginalMaterials(modelMesh);
        expect(modelMesh.material).toBe(original);
        expect(modelMesh.userData[PREVIS_CLAY_ORIGINAL_MATERIAL_KEY]).toBeUndefined();
        disposePrevisModelResources({ model: modelMesh });

        expect(originalDisposed).toBe(1);
        expect(textureDisposed).toBe(1);
        expect(clayDisposed).toBe(0);
        expect(otherMesh.material).toBe(sharedClay);

        restore();
        expect(otherMesh.material).toBe(otherOriginal);
        expect(clayDisposed).toBe(1);
    });
});
