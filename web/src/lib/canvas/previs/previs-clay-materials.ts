import { Mesh, MeshStandardMaterial, Object3D, Scene, type Material } from "three";

export const PREVIS_CLAY_ORIGINAL_MATERIAL_KEY = "previsOriginalMaterial" as const;

/**
 * 还原节点子树上由白膜模式暂存的原材质。
 * 模型在白膜模式下卸载/重试前必须先还原，否则 dispose 会误销毁共享 clay 材质并漏掉原材质与纹理。
 */
export function restoreClayOriginalMaterials(root: Object3D | null | undefined) {
    if (!root) return;
    root.traverse((child) => {
        const mesh = child as Mesh;
        if (!mesh.isMesh) return;
        const original = mesh.userData[PREVIS_CLAY_ORIGINAL_MATERIAL_KEY] as Material | Material[] | undefined;
        if (original === undefined) return;
        mesh.material = original;
        delete mesh.userData[PREVIS_CLAY_ORIGINAL_MATERIAL_KEY];
    });
}

/**
 * 将场景整体切换为白膜材质，返回恢复函数；恢复时销毁共享的 clay 材质。
 *
 * 两类 mesh 必须跳过，否则切换本身会破坏渲染：
 * - previsActor mesh 的材质由展示层按展示状态自行管理；
 * - 带 uniforms 的 ShaderMaterial（drei Grid/Line 等）由组件自身 useFrame 逐帧读写 uniforms，
 *   换成 clay 后渲染循环会逐帧抛错、画布冻结，白膜录制只剩启动前手动渲染的首帧。
 */
export function applyClaySceneMaterials(scene: Scene) {
    const clayMaterial = new MeshStandardMaterial({ color: "#d6d9dd", roughness: 0.88, metalness: 0 });
    const originals = new Map<Mesh, Material | Material[]>();
    const refresh = () => {
        for (const mesh of originals.keys()) {
            let parent: Object3D | null = mesh;
            while (parent && parent !== scene) parent = parent.parent;
            if (!parent) {
                if (mesh.material === clayMaterial) mesh.material = originals.get(mesh)!;
                delete mesh.userData[PREVIS_CLAY_ORIGINAL_MATERIAL_KEY];
                originals.delete(mesh);
            }
        }
        scene.traverse((child) => {
            const mesh = child as Mesh;
            if (!mesh.isMesh || mesh.material === clayMaterial || hasPrevisActorAncestor(mesh)) return;
            const material = mesh.material;
            const shaderBacked = Array.isArray(material) ? material.some((item) => "uniforms" in item) : "uniforms" in material;
            if (shaderBacked) return;
            originals.set(mesh, material);
            mesh.userData[PREVIS_CLAY_ORIGINAL_MATERIAL_KEY] = material;
            mesh.material = clayMaterial;
        });
    };
    refresh();
    return Object.assign(
        () => {
            originals.forEach((material, mesh) => {
                if (mesh.material === clayMaterial) mesh.material = material;
                if (mesh.userData[PREVIS_CLAY_ORIGINAL_MATERIAL_KEY] === material) {
                    delete mesh.userData[PREVIS_CLAY_ORIGINAL_MATERIAL_KEY];
                }
            });
            originals.clear();
            clayMaterial.dispose();
        },
        { refresh },
    );
}

function hasPrevisActorAncestor(object: Object3D) {
    let current: Object3D | null = object;
    while (current) {
        if (current.userData.previsActor) return true;
        current = current.parent;
    }
    return false;
}
