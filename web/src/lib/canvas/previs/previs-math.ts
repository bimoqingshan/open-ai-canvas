import type { PrevisQuat, PrevisVec3 } from "@/types/previs";

function srgbToLinear(c: number): number {
    return c < 0.04045 ? c * 0.0773993808 : Math.pow(c * 0.9478672986 + 0.0521327014, 2.4);
}

function linearToSrgb(c: number): number {
    return c < 0.0031308 ? c * 12.92 : 1.055 * Math.pow(c, 0.41666) - 0.055;
}

const NAMED_HEX_COLORS: Record<string, string> = {
    black: "#000000",
    white: "#ffffff",
    red: "#ff0000",
    green: "#008000",
    blue: "#0000ff",
    yellow: "#ffff00",
    cyan: "#00ffff",
    magenta: "#ff00ff",
    gray: "#808080",
    grey: "#808080",
    orange: "#ffa500",
    purple: "#800080",
    pink: "#ffc0cb",
};

function parseHexToSrgb(input: string): [number, number, number] {
    const raw = input.trim().toLowerCase();
    const hex = (NAMED_HEX_COLORS[raw] ?? raw).replace(/^#/, "");
    if (/^[0-9a-f]{3}$/.test(hex)) {
        return [parseInt(hex[0]! + hex[0]!, 16) / 255, parseInt(hex[1]! + hex[1]!, 16) / 255, parseInt(hex[2]! + hex[2]!, 16) / 255];
    }
    if (/^[0-9a-f]{6}$/.test(hex)) {
        return [parseInt(hex.slice(0, 2), 16) / 255, parseInt(hex.slice(2, 4), 16) / 255, parseInt(hex.slice(4, 6), 16) / 255];
    }
    const rgbMatch = raw.match(/^rgba?\(\s*([\d.]+)\s*,\s*([\d.]+)\s*,\s*([\d.]+)/);
    if (rgbMatch) {
        return [Math.max(0, Math.min(255, Number(rgbMatch[1]))) / 255, Math.max(0, Math.min(255, Number(rgbMatch[2]))) / 255, Math.max(0, Math.min(255, Number(rgbMatch[3]))) / 255];
    }
    return [1, 1, 1];
}

/** 轻量线性 RGB 颜色，语义对齐 Three.js Color，避免 2D 画布拉入 Three.js。 */
export class PrevisColor {
    r: number;
    g: number;
    b: number;

    constructor(value?: string | number) {
        if (typeof value === "number") {
            const hex = Math.floor(value);
            this.r = srgbToLinear(((hex >> 16) & 255) / 255);
            this.g = srgbToLinear(((hex >> 8) & 255) / 255);
            this.b = srgbToLinear((hex & 255) / 255);
        } else if (typeof value === "string") {
            const [sr, sg, sb] = parseHexToSrgb(value);
            this.r = srgbToLinear(sr);
            this.g = srgbToLinear(sg);
            this.b = srgbToLinear(sb);
        } else {
            this.r = 1;
            this.g = 1;
            this.b = 1;
        }
    }

    clone(): PrevisColor {
        const copy = new PrevisColor();
        copy.r = this.r;
        copy.g = this.g;
        copy.b = this.b;
        return copy;
    }

    lerp(color: PrevisColor, alpha: number): this {
        this.r += (color.r - this.r) * alpha;
        this.g += (color.g - this.g) * alpha;
        this.b += (color.b - this.b) * alpha;
        return this;
    }

    multiplyScalar(s: number): this {
        this.r *= s;
        this.g *= s;
        this.b *= s;
        return this;
    }

    getHex(): number {
        const r = Math.max(0, Math.min(255, Math.round(linearToSrgb(Math.max(0, this.r)) * 255)));
        const g = Math.max(0, Math.min(255, Math.round(linearToSrgb(Math.max(0, this.g)) * 255)));
        const b = Math.max(0, Math.min(255, Math.round(linearToSrgb(Math.max(0, this.b)) * 255)));
        return (r << 16) ^ (g << 8) ^ b;
    }

    getHexString(): string {
        return ("000000" + this.getHex().toString(16)).slice(-6);
    }

    getHSL(target: { h: number; s: number; l: number }) {
        const { r, g, b } = this;
        const max = Math.max(r, g, b);
        const min = Math.min(r, g, b);
        let h = 0;
        let s = 0;
        const l = (min + max) / 2;
        if (min !== max) {
            const delta = max - min;
            s = l <= 0.5 ? delta / (max + min) : delta / (2 - max - min);
            switch (max) {
                case r:
                    h = (g - b) / delta + (g < b ? 6 : 0);
                    break;
                case g:
                    h = (b - r) / delta + 2;
                    break;
                case b:
                    h = (r - g) / delta + 4;
                    break;
            }
            h /= 6;
        }
        target.h = h;
        target.s = s;
        target.l = l;
        return target;
    }
}

/** 轻量三维向量，语义对齐 Three.js Vector3。 */
export class PrevisVector3 {
    constructor(
        public x = 0,
        public y = 0,
        public z = 0,
    ) {}

    clone(): PrevisVector3 {
        return new PrevisVector3(this.x, this.y, this.z);
    }

    multiplyScalar(s: number): this {
        this.x *= s;
        this.y *= s;
        this.z *= s;
        return this;
    }

    normalize(): this {
        const len = Math.hypot(this.x, this.y, this.z);
        if (len > 0) {
            this.x /= len;
            this.y /= len;
            this.z /= len;
        }
        return this;
    }

    toArray(): PrevisVec3 {
        return [this.x, this.y, this.z];
    }
}

/** Three.js 默认 XYZ 欧拉角转四元数 [x, y, z, w]。 */
export function eulerXYZToQuaternion(x: number, y: number, z: number): PrevisQuat {
    const c1 = Math.cos(x / 2);
    const c2 = Math.cos(y / 2);
    const c3 = Math.cos(z / 2);
    const s1 = Math.sin(x / 2);
    const s2 = Math.sin(y / 2);
    const s3 = Math.sin(z / 2);
    return [s1 * c2 * c3 + c1 * s2 * s3, c1 * s2 * c3 - s1 * c2 * s3, c1 * c2 * s3 + s1 * s2 * c3, c1 * c2 * c3 - s1 * s2 * s3];
}

/** 四元数球面线性插值（与 Three.js Quaternion.slerp 一致）。 */
export function slerpQuaternion(qa: PrevisQuat, qb: PrevisQuat, t: number): PrevisQuat {
    if (t === 0) return [...qa];
    if (t === 1) return [...qb];

    const [ax, ay, az, aw] = qa;
    let [bx, by, bz, bw] = qb;
    let cosHalfTheta = aw * bw + ax * bx + ay * by + az * bz;

    if (cosHalfTheta < 0) {
        bw = -bw;
        bx = -bx;
        by = -by;
        bz = -bz;
        cosHalfTheta = -cosHalfTheta;
    }

    if (cosHalfTheta >= 1.0) {
        return [ax, ay, az, aw];
    }

    const sqrSinHalfTheta = 1.0 - cosHalfTheta * cosHalfTheta;
    if (sqrSinHalfTheta <= Number.EPSILON) {
        const s = 1 - t;
        const rx = s * ax + t * bx;
        const ry = s * ay + t * by;
        const rz = s * az + t * bz;
        const rw = s * aw + t * bw;
        const len = Math.hypot(rx, ry, rz, rw) || 1;
        return [rx / len, ry / len, rz / len, rw / len];
    }

    const sinHalfTheta = Math.sqrt(sqrSinHalfTheta);
    const halfTheta = Math.atan2(sinHalfTheta, cosHalfTheta);
    const ratioA = Math.sin((1 - t) * halfTheta) / sinHalfTheta;
    const ratioB = Math.sin(t * halfTheta) / sinHalfTheta;
    return [ax * ratioA + bx * ratioB, ay * ratioA + by * ratioB, az * ratioA + bz * ratioB, aw * ratioA + bw * ratioB];
}

/** 四元数转 Three.js 默认 XYZ 欧拉角 [x, y, z]。 */
export function quaternionToEulerXYZ(q: PrevisQuat): PrevisVec3 {
    const [qx, qy, qz, qw] = q;
    const x2 = qx + qx;
    const y2 = qy + qy;
    const z2 = qz + qz;
    const xx = qx * x2;
    const xy = qx * y2;
    const xz = qx * z2;
    const yy = qy * y2;
    const yz = qy * z2;
    const zz = qz * z2;
    const wx = qw * x2;
    const wy = qw * y2;
    const wz = qw * z2;

    const m11 = 1 - (yy + zz);
    const m12 = xy - wz;
    const m13 = xz + wy;
    const m22 = 1 - (xx + zz);
    const m23 = yz - wx;
    const m32 = yz + wx;
    const m33 = 1 - (xx + yy);

    const y = Math.asin(Math.max(-1, Math.min(1, m13)));
    if (Math.abs(m13) < 0.9999999) {
        return [Math.atan2(-m23, m33), y, Math.atan2(-m12, m11)];
    }
    return [Math.atan2(m32, m22), y, 0];
}
