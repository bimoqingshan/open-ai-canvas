package handler

import (
	"archive/zip"
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
)

//go:embed external_cli_script.mjs
var externalCLIScriptTemplate string

func sanitizeExternalOrigin(origin string, fallback string) string {
	clean := strings.TrimRight(strings.TrimSpace(origin), "/")
	if clean == "" || strings.ContainsAny(clean, " \t\r\n'\"`$\\;|&<>") {
		return fallback
	}
	if !strings.HasPrefix(clean, "http://") && !strings.HasPrefix(clean, "https://") {
		return fallback
	}
	return clean
}

func sanitizeExternalBrand(brandName string) string {
	clean := strings.TrimSpace(brandName)
	clean = strings.NewReplacer("\r", "", "\n", "", "\"", "", "'", "", "`", "", "$", "", "\\", "").Replace(clean)
	if clean == "" {
		return "LingHuaTV"
	}
	return clean
}

func renderExternalCLIScript(origin string) []byte {
	cleanOrigin := sanitizeExternalOrigin(origin, "")
	encoded, _ := json.Marshal(cleanOrigin)
	// external_cli_script.mjs 中占位符位于双引号内，去掉首尾引号后即合法 JS 字符串转义内容。
	escaped := strings.TrimSuffix(strings.TrimPrefix(string(encoded), `"`), `"`)
	rendered := strings.ReplaceAll(externalCLIScriptTemplate, "__LINGHUA_DEFAULT_ORIGIN__", escaped)
	return []byte(rendered)
}

func renderExternalInstallSh(origin string, brandName string) string {
	cleanOrigin := sanitizeExternalOrigin(origin, "http://localhost:3000")
	brandName = sanitizeExternalBrand(brandName)
	return fmt.Sprintf(`#!/usr/bin/env bash
set -euo pipefail

ORIGIN="${LINGHUA_URL:-%s}"
ORIGIN="${ORIGIN%%/}"
BIN_DIR="${LINGHUA_BIN_DIR:-$HOME/.local/bin}"
INSTALL_SKILL="${LINGHUA_INSTALL_SKILL:-1}"

if ! command -v node >/dev/null 2>&1; then
  echo "[%s CLI] 未检测到 Node.js，请先安装 Node.js 18 或更高版本。" >&2
  exit 1
fi

NODE_MAJOR="$(node -p 'Number(process.versions.node.split(".")[0])')"
if [ "$NODE_MAJOR" -lt 18 ]; then
  echo "[%s CLI] 当前 Node.js 版本低于 18，请升级后重试。" >&2
  exit 1
fi

mkdir -p "$BIN_DIR"
TMP_FILE="$(mktemp)"
trap 'rm -f "$TMP_FILE"' EXIT

echo "[%s CLI] 正在从 $ORIGIN 下载 CLI..."
curl -fsSL "$ORIGIN/api/linghua/cli/download/cli.mjs" -o "$TMP_FILE"
mv "$TMP_FILE" "$BIN_DIR/linghua.mjs"
chmod +x "$BIN_DIR/linghua.mjs"
ln -sf linghua.mjs "$BIN_DIR/linghua"

if [ "$INSTALL_SKILL" = "1" ]; then
  echo "[%s CLI] 已安装 $BIN_DIR/linghua，正在安装内置 Skill..."
  if [ -d "$HOME/.claude" ]; then
    node "$BIN_DIR/linghua.mjs" skill install-self --url "$ORIGIN"
  else
    node "$BIN_DIR/linghua.mjs" skill install-self --url "$ORIGIN" --target agents
  fi
fi

echo ""
echo "✅ 安装完成：$BIN_DIR/linghua"
case ":$PATH:" in
  *":$BIN_DIR:"*) ;;
  *)
    echo "提示：$BIN_DIR 当前不在 PATH 中，可执行："
    echo "  export PATH=\"$BIN_DIR:\$PATH\""
    ;;
esac
echo ""
echo "下一步：在网页端「CLI & Skill」页面创建密钥，然后执行："
echo "  linghua auth login --url $ORIGIN --token <你的_lhtv_密钥>"
echo "  linghua whoami"
`, cleanOrigin, brandName, brandName, brandName, brandName)
}

func renderExternalInstallPs1(origin string, brandName string) string {
	cleanOrigin := sanitizeExternalOrigin(origin, "http://localhost:3000")
	brandName = sanitizeExternalBrand(brandName)
	return fmt.Sprintf(`$ErrorActionPreference = "Stop"
$Origin = if ($env:LINGHUA_URL) { $env:LINGHUA_URL.TrimEnd('/') } else { "%s" }
$BinDir = if ($env:LINGHUA_BIN_DIR) { $env:LINGHUA_BIN_DIR } else { Join-Path $HOME ".local\bin" }

if (-not (Get-Command node -ErrorAction SilentlyContinue)) {
    throw "[%s CLI] 未检测到 Node.js，请先安装 Node.js 18 或更高版本。"
}
if ([int](& node -p "parseInt(process.versions.node)") -lt 18) {
    throw "当前 Node.js 版本低于 18，请升级后重试。"
}

New-Item -ItemType Directory -Force -Path $BinDir | Out-Null
$ScriptPath = Join-Path $BinDir "linghua.mjs"
$ShimPath = Join-Path $BinDir "linghua.cmd"

Write-Host "[%s CLI] 正在从 $Origin 下载 CLI..."
Invoke-WebRequest -UseBasicParsing "$Origin/api/linghua/cli/download/cli.mjs" -OutFile $ScriptPath
"@echo off`+"`r`n"+`node ""%%~dp0linghua.mjs"" %%*" | Set-Content -Path $ShimPath -Encoding ASCII

if ($env:LINGHUA_INSTALL_SKILL -ne "0") {
    & node $ScriptPath skill install-self --url $Origin --target agents
    if ($LASTEXITCODE -ne 0) {
        throw "CLI 已安装到 $ShimPath，内置 Skill 安装失败，请按上述提示处理。"
    }
}

Write-Host ""
Write-Host "安装完成: $ShimPath"
Write-Host "如需全局调用，请将 $BinDir 加入系统环境变量 PATH。"
Write-Host "下一步: linghua auth login --url $Origin --token <你的_lhtv_密钥>"
`, cleanOrigin, brandName, brandName)
}

func renderExternalSkillMarkdown(origin string, brandName string) string {
	cleanOrigin := strings.TrimRight(strings.TrimSpace(origin), "/")
	if cleanOrigin == "" {
		cleanOrigin = "https://your-linghua-domain"
	}
	if strings.TrimSpace(brandName) == "" {
		brandName = "LingHuaTV"
	}
	return fmt.Sprintf(`---
name: linghua-tv
metadata:
  version: "1.4.0"
description: Operate %s creative workspace via the linghua CLI to list available AI models, generate images, videos, text, and audio, upload/download assets, inspect canvas projects, and pull platform skills. Use whenever the user asks to generate visual/video/audio media with %s, check credits/models, upload reference images, or inspect their %s assets, canvases, or skills.
---

# %s External Agent Skill

Use the local `+"`linghua`"+` CLI (connected to `+"`%s`"+`) to execute creative generation and workspace operations on behalf of the user.

## Prerequisites & Verification

Before running generation commands, verify authentication and available models:

`+"```bash"+`
linghua whoami --json
linghua models --type image --json
`+"```"+`

If `+"`linghua`"+` is not installed yet, instruct the user to install it:

`+"```bash"+`
curl -fsSL %s/api/linghua/cli/download/install.sh | bash
linghua auth login --url %s --token <lhtv_token>
`+"```"+`

Or pass credentials via environment variables (`+"`LINGHUA_URL`"+` and `+"`LINGHUA_TOKEN`"+`).

## Core Workflows

### 1. Discover Available Models First
Never guess model keys or channel IDs. Always inspect the user's real catalog first:

`+"```bash"+`
linghua models --type image --json
linghua models --type video --json
linghua models --type text --json
linghua models --type audio --json
linghua models --type image --q "<name-or-key>" --json
linghua models get <modelId> --channel <channelId> --json
`+"```"+`

Use the exact `+"`id`"+` from a search result to inspect a single model's defaults, capabilities and price tiers. The equivalent MCP tools are `+"`linghua_list_models`"+` (optional type, q, channelId) and `+"`linghua_get_model`"+` (modelId and optional channelId).

Pick a model where `+"`available: true`"+` and pass both `+"`--model <modelKey>`"+` and `+"`--channel <channelId>`"+` when generating. Each model includes `+"`priceLabel`"+` and `+"`priceTiers`"+` (with `+"`priceCredits`"+` / `+"`inputPriceCredits`"+` / `+"`outputPriceCredits`"+` already converted to the current user's credit pricing).

### 2. Image Generation (Text-to-Image & Image-to-Image)

`+"```bash"+`
# Text to image (waits for completion and downloads output)
linghua image "赛博朋克雨夜霓虹街头，电影感宽银幕" \
  --model <modelKey> \
  --ratio 16:9 \
  --resolution 2K \
  --out ./output/scene.png \
  --json

# Image to image with local reference file (auto-uploads reference)
linghua image "保持主角服装一致，切换为海边日落特写镜头" \
  --model <modelKey> \
  --ref ./character.png \
  --ratio 9:16 \
  --out ./output/scene-2.png \
  --json
`+"```"+`

### 3. Video Generation (Text-to-Video & Image-to-Video)

`+"```bash"+`
linghua video "镜头缓慢推近，主角回头微笑，电影级光影" \
  --model <modelKey> \
  --ref ./output/scene.png \
  --ratio 16:9 \
  --duration 5 \
  --quality 1080p \
  --out ./output/clip.mp4 \
  --json
`+"```"+`

For long-running video tasks, you may submit with `+"`--no-wait`"+` and poll later:

`+"```bash"+`
linghua video "..." --no-wait --json
linghua task get <taskId> --wait --timeout 10m --interval 3s --out ./output/clip.mp4 --json
`+"```"+`

Generation commands wait by default. They and `+"`task get --wait`"+` accept
`+"`--timeout`"+` and `+"`--interval`"+` with units ms, s, m or h. Waiting starts
after submission and defaults to unlimited time with a 2.5s poll interval (minimum 1s).
On timeout the CLI exits with code 1 and reports `+"`reason=wait_timeout`"+`,
taskId, last known status and resumeCommand in JSON. The server task stays active.
Resume with the same ID and add --out for downloads. Never resubmit on timeout.

### 4. Text & Audio Generation

`+"```bash"+`
linghua text "为30秒科幻短剧写出5个分镜脚本" --model <modelKey> --json
linghua audio "欢迎来到灵画创作空间" --model <modelKey> --out ./output/voice.mp3 --json
`+"```"+`

### 5. Canvas Creation & Node Editing

Find existing canvases by title. A search or page argument enables
pagination (page 1, 20 items by default, up to 50). For MCP, use
linghua_list_canvases with q, page and pageSize. Follow hasMore to fetch
subsequent pages. Without arguments the original list returns only items.

`+"```bash"+`
linghua canvas list --q "分镜" --page 1 --limit 20 --json

# Create a canvas and add/edit/connect nodes
linghua canvas create "赛博短剧分镜板" --json
linghua canvas add-node <canvasId> --type text --title "剧情大纲" --content "雨夜追逐开场" --json
linghua canvas add-node <canvasId> --type image --title "分镜01" --prompt "霓虹街头特写" --ref ./scene.png --from <textNodeId> --json
linghua canvas edit-node <canvasId> <nodeId> --title "分镜01-精修" --x 520 --y 160 --json
linghua canvas connect <canvasId> <fromNodeId> <toNodeId> --json
linghua canvas delete-node <canvasId> <nodeId> --json
linghua canvas get <canvasId> --mode summary --json
linghua canvas get <canvasId> --node <nodeId> --json
linghua canvas batch <canvasId> --file batch.json --json
`+"```"+`

Read a summary before editing. Use its revision as expectedRevision in batch.json.
For example, if the revision is 3, the file could contain the following changes.

`+"```json"+`
{"expectedRevision":3,"operations":[
  {"type":"create_node","node":{"id":"shot01","type":"text","content":"开场"}},
  {"type":"create_node","node":{"type":"image","prompt":"雨夜街头","connectFromNodeId":"shot01"}}
]}
`+"```"+`

Each batch applies 1–25 operations together. On a revision conflict, read the
latest canvas and review the changes before resubmitting. The MCP equivalents
are linghua_get_canvas (mode or nodeId) and linghua_batch_canvas (canvasId,
expectedRevision and operations). Use resourceId for an uploaded image, video
or audio file. The server reuses or creates its library asset during the edit.

### 6. Short Drama Projects (Episodes, Shots, Cast & Pipeline)

`+"```bash"+`
# List / create / inspect / control short drama projects
linghua drama list --json
linghua drama create "霓虹迷城" --file ./story.txt --format novel --json
linghua drama get <dramaId> --json
linghua drama start <dramaId> --json
linghua drama pause <dramaId> --json

# Episodes, storyboard shots, and cast
linghua drama episode add <dramaId> --title "第2集" --text "..." --json
linghua drama episode get <dramaId> <episodeId> --json
linghua drama episode get <dramaId> 2 --json
linghua drama episode approve <dramaId> <episodeId> --json
linghua drama shot edit <dramaId> <shotId> --dialogue "台词" --image-prompt "画面提示词" --json
linghua drama cast list <dramaId> --json
linghua drama cast list <dramaId> --kind scene --json
linghua drama cast add <dramaId> --kind character --name "林夜" --appearance "黑衣短发" --json
linghua drama cast set-image <dramaId> <castId> ./character.png --json
`+"```"+`

Only episode reads accept a 1-based number. In MCP, pass it as a string
in episodeId for linghua_get_drama_episode. Use the returned episode.id
for edits and approvals. Filter linghua_list_drama_cast by kind
(character, scene or prop), or omit kind for all settings.

### 7. Workspace Assets & Platform Skills

`+"```bash"+`
# Assets
linghua asset list --kind image --limit 20 --json
linghua asset upload ./local-ref.png --json
linghua resource list --kind image --page 1 --limit 20 --json
linghua resource get <resourceId> --json
linghua asset download <resourceId> --out ./downloaded.png

# Platform Skills
linghua skill list --scope public --q "分镜" --json
linghua skill get <skillId> --json
linghua skill pull <skillId> --dir ~/.agents/skills/<skill-slug> --json

# Check this built-in skill without writing files. Add --offline for local inspection only.
linghua skill status --json
`+"```"+`

Use linghua_list_resources (kind, page, pageSize) or linghua_get_resource (resourceId)
to inspect uploaded and generated files, including files outside the asset library.
Use a ready resource's id as resourceId for matching media references and downloads.
An asset library entry's own id identifies the asset, not its file.

The built-in Skill includes SKILL.md, scripts/linghua.mjs and references/api.md.
Use `+"`node <skill-directory>/scripts/linghua.mjs`"+` if the CLI is outside PATH.
Check missingFiles and modifiedFiles for each target. Offline checks list missing
files and the installed version only. Run `+"`linghua skill install-self --target <target>`"+`
to add missing files. If any files differ, review the changes and back up local
edits. Only with explicit approval, run `+"`linghua skill install-self --target <target> --force`"+`
to replace those files. Other files are preserved.

### 8. MCP Server Endpoint (No Local CLI Needed)

Remote Streamable HTTP MCP endpoint: `+"`%s/api/linghua/mcp`"+` (with `+"`Authorization: Bearer <lhtv_token>`"+`).

## Guardrails

- Always pass `+"`--json`"+` when parsing CLI output programmatically.
- Check `+"`linghua whoami --json`"+` before large batch generations to verify the user has sufficient credits and required token scopes (`+"`read`"+`, `+"`generate`"+`, `+"`assets`"+`, `+"`canvas`"+`, `+"`drama`"+`, `+"`skills`"+`).
- Never log, echo, or commit plaintext `+"`lhtv_*`"+` tokens into project files or git repositories.
- If a command returns `+"`401`"+` or `+"`403`"+`, inform the user to check token expiry/scopes on the `+"`%s/cli-skill`"+` page.
`, brandName, brandName, brandName, brandName, cleanOrigin, cleanOrigin, cleanOrigin, cleanOrigin, cleanOrigin)
}

func renderExternalAPIReference(origin string, brandName string) string {
	cleanOrigin := strings.TrimRight(strings.TrimSpace(origin), "/")
	if cleanOrigin == "" {
		cleanOrigin = "https://your-linghua-domain"
	}
	if strings.TrimSpace(brandName) == "" {
		brandName = "LingHuaTV"
	}
	return fmt.Sprintf(`# %s External CLI & Agent REST API Reference

Base URL: `+"`%s/api/linghua/cli`"+`

Authentication header:
`+"```http"+`
Authorization: Bearer lhtv_<your_token>
`+"```"+`

Response envelope:
`+"```json"+`
{ "code": 0, "data": { ... }, "msg": "ok" }
`+"```"+`

## Endpoints

| Method | Path | Scope | Description |
| --- | --- | --- | --- |
| GET | `+"`/api/linghua/cli/whoami`"+` | `+"`read`"+` | Verify token, user profile, credits balance, and model counts |
| GET | `+"`/api/linghua/cli/models?type=image&q=keyword&channelId=channel`"+` | `+"`read`"+` | Search by name, model key or ID, optionally filtered by type and channel |
| GET | `+"`/api/linghua/cli/models/:id?channelId=channel`"+` | `+"`read`"+` | Use the exact catalog ID to inspect a model's capabilities, defaults and pricing. The channel filter is optional. |
| POST | `+"`/api/linghua/cli/generate`"+` | `+"`generate`"+` | Create an image, video, text, or audio generation task |
| GET | `+"`/api/linghua/cli/tasks?limit=20&activeOnly=false`"+` | `+"`read`"+` | List recent generation tasks |
| GET | `+"`/api/linghua/cli/tasks/:id`"+` | `+"`read`"+` | Poll task status, progress, text output, and downloadable outputs |
| POST | `+"`/api/linghua/cli/tasks/:id/cancel`"+` | `+"`generate`"+` | Cancel a queued or running task |
| GET | `+"`/api/linghua/cli/assets?page=1&pageSize=20&kind=&q=`"+` | `+"`read`"+` | List user workspace assets |
| POST | `+"`/api/linghua/cli/assets/upload`"+` | `+"`assets`"+` | Multipart upload (`+"`file`"+`, optional `+"`kind`"+`) returning `+"`resource.id`"+` |
| GET | `+"`/api/linghua/cli/resources/:id/file`"+` | `+"`read`"+` | Download resource binary file |
| GET | `+"`/api/linghua/cli/resources?kind=image&page=1&pageSize=20`"+` | `+"`read`"+` | List own files by kind (image, video, audio or file), up to 50 per page |
| GET | `+"`/api/linghua/cli/resources/:id`"+` | `+"`read`"+` | Inspect status, MIME type, size in bytes, dimensions and duration in milliseconds |
| GET | `+"`/api/linghua/cli/canvases?q=keyword&page=1&pageSize=20`"+` | `+"`canvas`"+` | Search titles. Any filter enables pagination with items, page, pageSize (max 50), total and hasMore. Omit parameters for the original list. |
| POST | `+"`/api/linghua/cli/canvases`"+` | `+"`canvas`"+` | Create a canvas project with optional initial nodes/connections |
| GET / DELETE | `+"`/api/linghua/cli/canvases/:id`"+` | `+"`canvas`"+` | Fetch (full by default, mode=summary or nodeId for partial reads) or delete a canvas |
| POST | `+"`/api/linghua/cli/canvases/:id/batch`"+` | `+"`canvas`"+` | Apply 1–25 operations at expectedRevision. Supported types are create_node (node), update_node (nodeId, patch), delete_node (nodeId), create_connection (connection), delete_connection (connectionId) |
| POST | `+"`/api/linghua/cli/canvases/:id/nodes`"+` | `+"`canvas`"+` | Add a node (text/image/video/audio/script/frame) to canvas |
| PATCH / DELETE | `+"`/api/linghua/cli/canvases/:id/nodes/:nodeId`"+` | `+"`canvas`"+` | Edit or delete a canvas node |
| POST / DELETE | `+"`/api/linghua/cli/canvases/:id/connections`"+` | `+"`canvas`"+` | Connect or disconnect canvas nodes |
| GET / POST | `+"`/api/linghua/cli/dramas`"+` | `+"`drama`"+` | List or create short drama projects |
| GET / DELETE | `+"`/api/linghua/cli/dramas/:id`"+` | `+"`drama`"+` | Get summary or delete a short drama project |
| POST | `+"`/api/linghua/cli/dramas/:id/{start,pause,retry-failed}`"+` | `+"`drama`"+` | Control short drama production pipeline |
| GET | `+"`/api/linghua/cli/dramas/:id/episodes/:episodeId`"+` | `+"`drama`"+` | Read by exact ID or 1-based episode number. Use the returned episode.id for all writes. |
| POST | `+"`/api/linghua/cli/dramas/:id/episodes`"+` | `+"`drama`"+` | Add a drama episode |
| PATCH | `+"`/api/linghua/cli/dramas/:id/episodes/:episodeId`"+` | `+"`drama`"+` | Edit a drama episode by ID |
| POST | `+"`/api/linghua/cli/dramas/:id/episodes/:episodeId/approve`"+` | `+"`drama`"+` | Approve a drama episode by ID |
| POST / PATCH / DELETE | `+"`/api/linghua/cli/dramas/:id/shots/:shotId`"+` | `+"`drama`"+` | Add, edit, or delete drama storyboard shots |
| GET | `+"`/api/linghua/cli/dramas/:id/cast?kind=scene`"+` | `+"`drama`"+` | List settings. The optional kind is character, scene or prop. |
| POST | `+"`/api/linghua/cli/dramas/:id/cast`"+` | `+"`drama`"+` | Add a character, scene or prop |
| PATCH | `+"`/api/linghua/cli/dramas/:id/cast/:castId`"+` | `+"`drama`"+` | Edit a character, scene or prop by ID |
| PUT | `+"`/api/linghua/cli/dramas/:id/cast/:castId/image`"+` | `+"`drama`"+` | Set the reference image for a character, scene or prop |
| GET | `+"`/api/linghua/cli/skills?scope=public&search=`"+` | `+"`skills`"+` | Search platform and personal skills |
| GET | `+"`/api/linghua/cli/skills/:id`"+` | `+"`skills`"+` | Get skill metadata, file list, and SKILL.md content |
| GET | `+"`/api/linghua/cli/skills/:id/bundle`"+` | `+"`skills`"+` | Download complete skill package files |
| POST | `+"`/api/linghua/mcp`"+` | Per tool | Streamable HTTP MCP Server (JSON-RPC 2.0: initialize, tools/list, tools/call, resources/list, resources/read) |
`, brandName, cleanOrigin)
}

func buildExternalSkillBundleZip(origin string, brandName string) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	files := []struct {
		name    string
		content []byte
	}{
		{name: "linghua-tv/SKILL.md", content: []byte(renderExternalSkillMarkdown(origin, brandName))},
		{name: "linghua-tv/scripts/linghua.mjs", content: renderExternalCLIScript(origin)},
		{name: "linghua-tv/references/api.md", content: []byte(renderExternalAPIReference(origin, brandName))},
	}
	for _, f := range files {
		w, err := zw.Create(f.name)
		if err != nil {
			_ = zw.Close()
			return nil, err
		}
		if _, err := w.Write(f.content); err != nil {
			_ = zw.Close()
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
