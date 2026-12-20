import { useEffect, useRef } from "react";
import { observeCanvasGestureActive } from "@/lib/canvas/canvas-live-viewport";

const VERTEX_SHADER = `
attribute vec2 a_position;
varying vec2 v_texCoord;
void main() {
    gl_Position = vec4(a_position, 0.0, 1.0);
    v_texCoord = vec2((a_position.x + 1.0) * 0.5, 1.0 - (a_position.y + 1.0) * 0.5);
}
`;

const FRAGMENT_SHADER = `
precision mediump float;
uniform sampler2D u_video;
varying vec2 v_texCoord;
void main() {
    vec4 color = texture2D(u_video, v_texCoord);
    float red = color.r;
    float green = color.g;
    float blue = color.b;
    float maxRB = max(red, blue);
    float greenLead = green - maxRB;
    float alpha = color.a;
    if (green > (70.0 / 255.0) && greenLead > (12.0 / 255.0) && green > red * 1.12 && green > blue * 1.08) {
        float opacity = clamp((38.0 / 255.0 - greenLead) / (26.0 / 255.0), 0.0, 1.0);
        green = max(maxRB, green - (1.0 - opacity) * greenLead * 0.75);
        alpha = alpha * opacity;
    }
    gl_FragColor = vec4(red, green, blue, alpha);
}
`;

type WebGLChromaRenderer = {
    draw: (video: HTMLVideoElement, width: number, height: number) => void;
    dispose: () => void;
};

function createWebGLChromaRenderer(canvas: HTMLCanvasElement): WebGLChromaRenderer | null {
    const gl = canvas.getContext("webgl2", { alpha: true, premultipliedAlpha: false }) || canvas.getContext("webgl", { alpha: true, premultipliedAlpha: false });
    if (!gl) return null;
    const compile = (type: number, source: string) => {
        const shader = gl.createShader(type);
        if (!shader) return null;
        gl.shaderSource(shader, source);
        gl.compileShader(shader);
        if (!gl.getShaderParameter(shader, gl.COMPILE_STATUS)) {
            gl.deleteShader(shader);
            return null;
        }
        return shader;
    };
    const vert = compile(gl.VERTEX_SHADER, VERTEX_SHADER);
    const frag = compile(gl.FRAGMENT_SHADER, FRAGMENT_SHADER);
    const program = vert && frag ? gl.createProgram() : null;
    if (!vert || !frag || !program) {
        if (vert) gl.deleteShader(vert);
        if (frag) gl.deleteShader(frag);
        return null;
    }
    gl.attachShader(program, vert);
    gl.attachShader(program, frag);
    gl.linkProgram(program);
    if (!gl.getProgramParameter(program, gl.LINK_STATUS)) {
        gl.deleteProgram(program);
        gl.deleteShader(vert);
        gl.deleteShader(frag);
        return null;
    }
    const buffer = gl.createBuffer();
    const texture = gl.createTexture();
    if (!buffer || !texture) {
        if (buffer) gl.deleteBuffer(buffer);
        if (texture) gl.deleteTexture(texture);
        gl.deleteProgram(program);
        gl.deleteShader(vert);
        gl.deleteShader(frag);
        return null;
    }
    gl.bindBuffer(gl.ARRAY_BUFFER, buffer);
    gl.bufferData(gl.ARRAY_BUFFER, new Float32Array([-1, -1, 1, -1, -1, 1, 1, 1]), gl.STATIC_DRAW);
    const posLoc = gl.getAttribLocation(program, "a_position");
    const texLoc = gl.getUniformLocation(program, "u_video");
    gl.bindTexture(gl.TEXTURE_2D, texture);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_S, gl.CLAMP_TO_EDGE);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_T, gl.CLAMP_TO_EDGE);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, gl.LINEAR);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MAG_FILTER, gl.LINEAR);
    gl.clearColor(0, 0, 0, 0);

    return {
        draw(video, width, height) {
            if (gl.isContextLost()) return;
            gl.viewport(0, 0, width, height);
            gl.clear(gl.COLOR_BUFFER_BIT);
            gl.useProgram(program);
            gl.bindBuffer(gl.ARRAY_BUFFER, buffer);
            gl.enableVertexAttribArray(posLoc);
            gl.vertexAttribPointer(posLoc, 2, gl.FLOAT, false, 0, 0);
            gl.activeTexture(gl.TEXTURE0);
            gl.bindTexture(gl.TEXTURE_2D, texture);
            gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, gl.RGBA, gl.UNSIGNED_BYTE, video);
            gl.uniform1i(texLoc, 0);
            gl.drawArrays(gl.TRIANGLE_STRIP, 0, 4);
        },
        dispose() {
            if (!gl.isContextLost()) {
                gl.deleteTexture(texture);
                gl.deleteBuffer(buffer);
                gl.deleteProgram(program);
                gl.deleteShader(vert);
                gl.deleteShader(frag);
                gl.getExtension("WEBGL_lose_context")?.loseContext();
            }
        },
    };
}

/**
 * 绿幕形象视频：优先使用 WebGL 片元着色器做 GPU 抠像（零 CPU 回读），不可用时退回 2D Canvas 逐像素处理。
 * paused（入口被面板挡住时）和页面隐藏时都不处理帧，也暂停视频解码。
 */
export function AgentAvatarVideo({
    src,
    loop = true,
    paused = false,
    pauseDuringCanvasGesture = false,
    onReady,
    onError,
    className,
}: {
    src: string;
    loop?: boolean;
    paused?: boolean;
    pauseDuringCanvasGesture?: boolean;
    onReady?: (src: string) => void;
    onError?: () => void;
    className?: string;
}) {
    const videoRef = useRef<HTMLVideoElement>(null);
    const canvasRef = useRef<HTMLCanvasElement>(null);
    const rendererRef = useRef<WebGLChromaRenderer | null | "2d">(null);
    const errorRef = useRef(onError);
    errorRef.current = onError;
    const readyRef = useRef(onReady);
    readyRef.current = onReady;
    const readySourceRef = useRef("");

    useEffect(() => {
        const canvas = canvasRef.current;
        if (!canvas) return;
        const onContextLost = (event: Event) => {
            event.preventDefault();
        };
        canvas.addEventListener("webglcontextlost", onContextLost);
        return () => {
            canvas.removeEventListener("webglcontextlost", onContextLost);
            if (rendererRef.current && rendererRef.current !== "2d") {
                rendererRef.current.dispose();
            }
            rendererRef.current = null;
            const video = videoRef.current;
            if (video) {
                video.pause();
                video.removeAttribute("src");
                video.load();
            }
        };
    }, []);

    useEffect(() => {
        const video = videoRef.current;
        const canvas = canvasRef.current;
        if (!video || !canvas) return;
        if (paused) {
            video.pause();
            if (video.getAttribute("src")) {
                video.removeAttribute("src");
                video.load();
            }
            return;
        }
        // Always attempt WebGL2/WebGL1 before 2D since canvas context type is permanent once requested.
        if (rendererRef.current === null) {
            const glRenderer = createWebGLChromaRenderer(canvas);
            rendererRef.current = glRenderer ?? "2d";
        }
        const glRenderer = rendererRef.current !== "2d" ? rendererRef.current : null;
        const context = glRenderer ? null : canvas.getContext("2d", { willReadFrequently: true });
        if (!glRenderer && !context) return;
        let animationFrame = 0;
        let videoFrame = 0;
        let disposed = false;
        let canvasBusy = false;
        let isVisible = true;
        let lastFrameTime = -1;
        const drawFrame = () => {
            if (video.readyState < HTMLMediaElement.HAVE_CURRENT_DATA || video.videoWidth <= 0 || video.videoHeight <= 0 || video.currentTime === lastFrameTime) return;
            lastFrameTime = video.currentTime;
            const scale = Math.min(1, 320 / Math.max(video.videoWidth, video.videoHeight));
            const width = Math.max(1, Math.round(video.videoWidth * scale));
            const height = Math.max(1, Math.round(video.videoHeight * scale));
            if (canvas.width !== width || canvas.height !== height) {
                canvas.width = width;
                canvas.height = height;
            }
            if (glRenderer) {
                glRenderer.draw(video, width, height);
            } else if (context) {
                context.drawImage(video, 0, 0, width, height);
                const image = context.getImageData(0, 0, width, height);
                const pixels = image.data;
                for (let index = 0; index < pixels.length; index += 4) {
                    const red = pixels[index];
                    const green = pixels[index + 1];
                    const blue = pixels[index + 2];
                    const greenLead = green - Math.max(red, blue);
                    if (green > 70 && greenLead > 12 && green > red * 1.12 && green > blue * 1.08) {
                        const opacity = Math.max(0, Math.min(1, (38 - greenLead) / 26));
                        pixels[index + 1] = Math.max(red, blue, green - Math.round((1 - opacity) * greenLead * 0.75));
                        pixels[index + 3] = Math.round(pixels[index + 3] * opacity);
                    }
                }
                context.putImageData(image, 0, 0);
            }
            // 首帧完成抠像后才撤掉占位，loadeddata 仍可能早于画布绘制。
            if (readySourceRef.current !== src) {
                readySourceRef.current = src;
                readyRef.current?.(src);
            }
        };
        const scheduleFrame = () => {
            if (disposed || canvasBusy || document.hidden || !isVisible) return;
            if (typeof video.requestVideoFrameCallback === "function") {
                videoFrame = video.requestVideoFrameCallback(() => {
                    drawFrame();
                    scheduleFrame();
                });
            } else {
                animationFrame = requestAnimationFrame(() => {
                    drawFrame();
                    scheduleFrame();
                });
            }
        };
        const cancelFrame = () => {
            if (animationFrame) cancelAnimationFrame(animationFrame);
            if (videoFrame && typeof video.cancelVideoFrameCallback === "function") video.cancelVideoFrameCallback(videoFrame);
            animationFrame = 0;
            videoFrame = 0;
        };
        const updatePlayback = () => {
            cancelFrame();
            if (canvasBusy || document.hidden || !isVisible) {
                video.pause();
                return;
            }
            if (video.ended && !video.loop) return;
            void video.play().catch(() => undefined);
            scheduleFrame();
        };
        document.addEventListener("visibilitychange", updatePlayback);
        const observer =
            typeof IntersectionObserver !== "undefined"
                ? new IntersectionObserver(([entry]) => {
                      const nextVisible = entry ? entry.isIntersecting : true;
                      if (nextVisible === isVisible) return;
                      isVisible = nextVisible;
                      updatePlayback();
                  })
                : null;
        observer?.observe(canvas);
        const stopObserving = pauseDuringCanvasGesture
            ? observeCanvasGestureActive(video.ownerDocument, (active) => {
                  canvasBusy = active;
                  updatePlayback();
              })
            : undefined;
        if (!stopObserving) updatePlayback();
        return () => {
            disposed = true;
            cancelFrame();
            video.pause();
            observer?.disconnect();
            stopObserving?.();
            document.removeEventListener("visibilitychange", updatePlayback);
        };
    }, [src, paused, pauseDuringCanvasGesture]);

    return (
        <>
            <canvas ref={canvasRef} className={className ?? "canvas-agent-keyed-video"} style={{ position: "absolute", inset: 0, width: "100%", height: "100%", objectFit: "contain", pointerEvents: "none", userSelect: "none" }} aria-hidden="true" />
            <video
                ref={videoRef}
                src={paused ? undefined : src}
                muted
                loop={loop}
                playsInline
                preload={paused ? "none" : "auto"}
                aria-hidden="true"
                draggable={false}
                onError={() => {
                    if (!paused && videoRef.current?.getAttribute("src")) errorRef.current?.();
                }}
                className="canvas-agent-video-source"
                style={{ position: "absolute", width: 1, height: 1, opacity: 0, pointerEvents: "none" }}
            />
        </>
    );
}
