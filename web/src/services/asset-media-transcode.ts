import { fetchFile } from "@ffmpeg/util";
import { runFFmpegTask } from "@/lib/canvas/canvas-video-merge";
import { resolveRecordingTranscodeTimeout } from "@/lib/canvas/canvas-video-merge-args";
import { isMp3Bytes } from "@/lib/canvas/canvas-video-segment-args";

export function transcodeAssetMedia(blob: Blob, kind: "audio" | "video", durationMs?: number) {
    const audio = kind === "audio";
    const inputName = "asset-input";
    const outputName = audio ? "asset-output.mp3" : "asset-output.mp4";
    const args = audio
        ? ["-map", "0:a:0", "-c:a", "libmp3lame", "-q:a", "2"]
        : ["-map", "0:V:0", "-map", "0:a?", "-vf", "pad=ceil(iw/2)*2:ceil(ih/2)*2", "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-c:a", "aac", "-movflags", "+faststart"];
    return runFFmpegTask(async (ffmpeg) => {
        try {
            await ffmpeg.writeFile(inputName, await fetchFile(blob));
            const timeout = resolveRecordingTranscodeTimeout(durationMs === undefined ? undefined : durationMs / 1000);
            const exitCode = await ffmpeg.exec(["-i", inputName, ...args, outputName], timeout);
            if (exitCode !== 0) throw new Error(audio ? "音频转换为 MP3 失败" : "视频转换为 MP4 失败");
            const output = await ffmpeg.readFile(outputName);
            if (typeof output === "string" || !output.length || (audio && !isMp3Bytes(output))) throw new Error("媒体转换输出无效");
            return new Blob([output as BlobPart], { type: audio ? "audio/mpeg" : "video/mp4" });
        } finally {
            await Promise.all([inputName, outputName].map((file) => ffmpeg.deleteFile(file).catch(() => undefined)));
        }
    });
}
