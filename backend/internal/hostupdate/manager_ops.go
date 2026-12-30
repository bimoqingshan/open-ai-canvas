package hostupdate

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

type githubRelease struct {
	TagName     string    `json:"tag_name"`
	Name        string    `json:"name"`
	Body        string    `json:"body"`
	HTMLURL     string    `json:"html_url"`
	PublishedAt time.Time `json:"published_at"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
}

func (m *Manager) latestRelease(ctx context.Context, sources Sources) (*Release, error) {
	baseURL := "https://api.github.com/repos/" + m.config.Repository + "/releases?per_page=30"
	pageURL := baseURL
	for page := 1; ; page++ {
		releases, hasNext, err := m.githubReleasePage(ctx, pageURL, sources)
		if err != nil {
			return nil, err
		}
		filtered := make([]githubRelease, 0, len(releases))
		for _, release := range releases {
			if !release.Draft && strings.HasPrefix(release.TagName, "v") && IsReleaseVersion(release.TagName) {
				filtered = append(filtered, release)
			}
		}
		if len(filtered) > 0 {
			sort.SliceStable(filtered, func(i, j int) bool { return CompareVersions(filtered[i].TagName, filtered[j].TagName) > 0 })
			latest := filtered[0]
			return &Release{Version: latest.TagName, Name: latest.Name, Body: latest.Body, URL: latest.HTMLURL, PublishedAt: latest.PublishedAt, Prerelease: latest.Prerelease}, nil
		}
		if !hasNext {
			return nil, errors.New("GitHub 尚未发布可用 Release")
		}
		pageURL = fmt.Sprintf("%s&page=%d", baseURL, page+1)
	}
}

func (m *Manager) githubReleasePage(ctx context.Context, pageURL string, sources Sources) ([]githubRelease, bool, error) {
	response, err := m.githubGet(ctx, pageURL, sources, "application/vnd.github+json")
	if err != nil {
		return nil, false, fmt.Errorf("请求 GitHub Release：%w", err)
	}
	defer response.Body.Close()
	var releases []githubRelease
	decoder := json.NewDecoder(io.LimitReader(response.Body, maxReleaseResponseBytes))
	if err := decoder.Decode(&releases); err != nil {
		return nil, false, fmt.Errorf("解析 GitHub Release：%w", err)
	}
	return releases, hasNextGitHubPage(response.Header.Values("Link")), nil
}

func hasNextGitHubPage(linkHeaders []string) bool {
	for _, header := range linkHeaders {
		for _, link := range strings.Split(header, ",") {
			_, parameters, _ := strings.Cut(link, ">")
			for _, parameter := range strings.Split(parameters, ";") {
				if strings.TrimSpace(parameter) == `rel="next"` {
					return true
				}
			}
		}
	}
	return false
}

func (m *Manager) currentVersion() (string, error) {
	values, err := readEnvFile(m.envPath())
	if err != nil {
		return "", err
	}
	version := strings.TrimSpace(values["CANVAS_IMAGE_TAG"])
	if version == "" || version == "latest" {
		return "", errors.New("CANVAS_IMAGE_TAG 必须固定为发布版本，不能使用 latest")
	}
	if !strings.HasPrefix(version, "v") {
		version = "v" + version
	}
	return version, nil
}

func parseReleasePublicKey(raw string) (ed25519.PublicKey, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	if decoded, err := hex.DecodeString(trimmed); err == nil && len(decoded) == ed25519.PublicKeySize {
		return ed25519.PublicKey(decoded), nil
	}
	if decoded, err := base64.StdEncoding.DecodeString(trimmed); err == nil && len(decoded) == ed25519.PublicKeySize {
		return ed25519.PublicKey(decoded), nil
	}
	return nil, errors.New("CANVAS_UPDATER_RELEASE_PUBLIC_KEY 格式无效（需 32 字节 Ed25519 hex 或 base64 公钥）")
}

func parseReleaseSignature(raw []byte) ([]byte, error) {
	if len(raw) == ed25519.SignatureSize {
		return raw, nil
	}
	trimmed := strings.TrimSpace(string(raw))
	if decoded, err := base64.StdEncoding.DecodeString(trimmed); err == nil && len(decoded) == ed25519.SignatureSize {
		return decoded, nil
	}
	if decoded, err := hex.DecodeString(trimmed); err == nil && len(decoded) == ed25519.SignatureSize {
		return decoded, nil
	}
	return nil, errors.New("发布校验清单签名格式无效")
}

// loadVerifiedReleaseChecksums 下载并验签目标版本的 SHA256SUMS 清单：
// 1. 若配置了 Ed25519 公钥，强制下载 SHA256SUMS.sig 并完成离线验签；
// 2. 未配置公钥时，禁止通过不可信第三方代理（gh_proxy）无验签执行宿主机 root 更新（除非显式开启 AllowUnsignedMirror）。
func (m *Manager) loadVerifiedReleaseChecksums(targetVersion string, sources Sources) ([]byte, error) {
	pubKey, err := parseReleasePublicKey(m.config.ReleasePublicKey)
	if err != nil {
		return nil, err
	}
	if pubKey == nil && sources.GitHubSource == "gh_proxy" && m.config.RequireSignedMirror {
		return nil, errors.New("未配置发布验签公钥（CANVAS_UPDATER_RELEASE_PUBLIC_KEY），已拒绝通过第三方镜像 gh-proxy.com 执行无签名宿主机更新")
	}
	baseURL := fmt.Sprintf("https://github.com/%s/releases/download/%s/", m.config.Repository, targetVersion)
	checksums, err := m.downloadReleaseAsset(baseURL+"SHA256SUMS", 1<<20, sources)
	if err != nil {
		if pubKey == nil && !m.config.SelfUpdate {
			return nil, nil
		}
		return nil, fmt.Errorf("下载目标版本校验清单：%w", err)
	}
	if pubKey != nil {
		rawSig, sigErr := m.downloadReleaseAsset(baseURL+"SHA256SUMS.sig", 4<<10, sources)
		if sigErr != nil {
			return nil, fmt.Errorf("下载发布校验清单签名失败：%w", sigErr)
		}
		sig, parseErr := parseReleaseSignature(rawSig)
		if parseErr != nil {
			return nil, parseErr
		}
		if !ed25519.Verify(pubKey, checksums, sig) {
			return nil, errors.New("发布校验清单 Ed25519 签名验证失败，已中止更新")
		}
	}
	return checksums, nil
}

func (m *Manager) prepareTargetCompose(targetVersion string, sources Sources, checksums []byte) (string, error) {
	url := fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/%s", m.config.Repository, targetVersion, m.config.ComposeFile)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	response, err := m.githubGet(ctx, url, sources, "")
	if err != nil {
		return "", fmt.Errorf("下载目标 Compose：%w", err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, (2<<20)+1))
	if err != nil {
		return "", err
	}
	if len(data) == 0 {
		return "", errors.New("目标 Compose 文件为空")
	}
	if len(data) > 2<<20 {
		return "", errors.New("目标 Compose 文件超过允许大小")
	}
	if len(checksums) > 0 {
		expected, checkErr := releaseChecksum(checksums, filepath.Base(m.config.ComposeFile))
		if checkErr != nil && filepath.Base(m.config.ComposeFile) != m.config.ComposeFile {
			expected, checkErr = releaseChecksum(checksums, m.config.ComposeFile)
		}
		if checkErr == nil {
			hash := sha256.Sum256(data)
			actual := hex.EncodeToString(hash[:])
			if actual != expected {
				return "", fmt.Errorf("目标 Compose SHA256 校验失败：期望 %s，实际 %s", expected, actual)
			}
		} else if strings.TrimSpace(m.config.ReleasePublicKey) != "" || (sources.GitHubSource == "gh_proxy" && m.config.RequireSignedMirror) {
			return "", fmt.Errorf("发布校验清单缺少 %s 的摘要记录，已拒绝执行未校验 Compose", m.config.ComposeFile)
		}
	}
	path := filepath.Join(m.config.StateDir, "compose-"+strings.TrimPrefix(targetVersion, "v")+".next.yml")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", fmt.Errorf("保存目标 Compose：%w", err)
	}
	return path, nil
}

func (m *Manager) preflight(composePath, targetVersion string, sources Sources) error {
	if _, err := os.Stat(m.composePath()); err != nil {
		return fmt.Errorf("读取当前 Compose：%w", err)
	}
	if _, err := os.Stat(m.envPath()); err != nil {
		return fmt.Errorf("读取部署环境：%w", err)
	}
	if m.config.SelfUpdate {
		if strings.TrimSpace(m.config.BinaryPath) == "" {
			return errors.New("检查 Host Updater 安装目录：二进制路径为空")
		}
		if err := checkWritableDirectory(filepath.Dir(m.config.BinaryPath)); err != nil {
			return fmt.Errorf("检查 Host Updater 安装目录：%w", err)
		}
	}
	if err := checkBackupDiskSpace(m.config.BackupDir); err != nil {
		return err
	}
	if err := m.composeWithImages(composePath, targetVersion, sources.images(m.config.Repository, targetVersion), 2*time.Minute, nil, "config", "--quiet"); err != nil {
		return fmt.Errorf("目标 Compose 校验失败：%w", err)
	}
	current, err := m.currentVersion()
	if err != nil {
		return err
	}
	if err := m.checkHealthOnce(m.healthURL(), current); err != nil {
		return fmt.Errorf("当前运行版本与部署配置不一致或服务未就绪：%w", err)
	}
	return nil
}

func checkWritableDirectory(directory string) error {
	directory = strings.TrimSpace(directory)
	if directory == "" {
		return errors.New("Host Updater 二进制路径为空")
	}
	temporary, err := os.CreateTemp(directory, ".updater-write-test-*")
	if err != nil {
		return err
	}
	name := temporary.Name()
	if closeErr := temporary.Close(); closeErr != nil {
		_ = os.Remove(name)
		return closeErr
	}
	if removeErr := os.Remove(name); removeErr != nil {
		return removeErr
	}
	return nil
}

func (m *Manager) prepareUpdaterBinary(targetVersion string, sources Sources, checksums []byte) (string, error) {
	if !m.config.SelfUpdate {
		return "", nil
	}
	if runtime.GOOS != "linux" || (runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64") {
		return "", fmt.Errorf("Host Updater 自更新不支持 %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	if strings.TrimSpace(m.config.BinaryPath) == "" {
		return "", errors.New("未配置 Host Updater 二进制路径")
	}
	baseURL := fmt.Sprintf("https://github.com/%s/releases/download/%s/", m.config.Repository, targetVersion)
	asset := "open-ai-canvas-host-updater-linux-" + runtime.GOARCH
	if len(checksums) == 0 {
		var err error
		checksums, err = m.loadVerifiedReleaseChecksums(targetVersion, sources)
		if err != nil {
			return "", err
		}
	}
	expected, err := releaseChecksum(checksums, asset)
	if err != nil {
		return "", err
	}
	binary, err := m.downloadReleaseAsset(baseURL+asset, 128<<20, sources)
	if err != nil {
		return "", fmt.Errorf("下载目标 Host Updater：%w", err)
	}
	hash := sha256.Sum256(binary)
	actual := hex.EncodeToString(hash[:])
	if actual != expected {
		return "", fmt.Errorf("Host Updater 校验失败：期望 %s，实际 %s", expected, actual)
	}
	path := filepath.Join(m.config.StateDir, asset+"-"+strings.TrimPrefix(targetVersion, "v")+".next")
	if err := os.WriteFile(path, binary, 0o700); err != nil {
		return "", err
	}
	return path, nil
}

func (m *Manager) downloadReleaseAsset(url string, limit int64, sources Sources) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	response, err := m.githubGet(ctx, url, sources, "")
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	reader := io.LimitReader(response.Body, limit+1)
	data, err := io.ReadAll(reader)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("Release 资产超过允许大小")
	}
	return data, nil
}

func releaseChecksum(data []byte, asset string) (string, error) {
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || strings.TrimPrefix(fields[1], "*") != asset {
			continue
		}
		digest, err := hex.DecodeString(fields[0])
		if err == nil && len(digest) == sha256.Size {
			return strings.ToLower(fields[0]), nil
		}
		break
	}
	return "", fmt.Errorf("目标 Release 的 SHA256SUMS 缺少有效的 %s 校验值", asset)
}

func (m *Manager) installUpdaterBinary(next string) error {
	previous := filepath.Join(m.config.StateDir, "host-updater.previous")
	if err := replaceFile(m.config.BinaryPath, previous, 0o700); err != nil {
		return fmt.Errorf("保留旧 Host Updater 二进制：%w", err)
	}
	if err := replaceFile(next, m.config.BinaryPath, 0o755); err != nil {
		return fmt.Errorf("安装新 Host Updater 二进制：%w", err)
	}
	if m.config.ServiceName == "" {
		return nil
	}
	if err := m.restartSelf(); err != nil {
		if restoreErr := replaceFile(previous, m.config.BinaryPath, 0o755); restoreErr != nil {
			return errors.Join(err, fmt.Errorf("恢复旧 Host Updater 二进制：%w", restoreErr))
		}
		return fmt.Errorf("%w，已恢复旧更新器二进制", err)
	}
	return nil
}

func (m *Manager) restartSelf() error {
	// 由独立的 systemd 定时单元执行重启，避免等候当前服务退出时阻塞更新任务。
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var stderr bytes.Buffer
	args := []string{"--on-active=1s", "--collect", "--unit", "open-ai-canvas-updater-self-restart", "systemctl", "restart", m.config.ServiceName}
	if err := m.runner.Run(ctx, "systemd-run", args, nil, io.Discard, &stderr); err != nil {
		if detail := strings.TrimSpace(stderr.String()); detail != "" {
			return fmt.Errorf("调度 Host Updater 重启失败：%s：%w", detail, err)
		}
		return fmt.Errorf("调度 Host Updater 重启失败：%w", err)
	}
	return nil
}

type deploymentImages struct {
	backend string
	web     string
	agent   string
}

func immutableImageRefs(repository, version string) deploymentImages {
	owner := strings.SplitN(repository, "/", 2)[0]
	tag := strings.TrimPrefix(version, "v")
	return deploymentImages{
		backend: "ghcr.io/" + owner + "/open-ai-canvas-backend:" + tag,
		web:     "ghcr.io/" + owner + "/open-ai-canvas-web:" + tag,
		agent:   "ghcr.io/" + owner + "/open-ai-canvas-yingce-agent:" + tag,
	}
}

func (m *Manager) compose(composePath, imageTag string, timeout time.Duration, stdout io.Writer, arguments ...string) error {
	return m.composeWithImages(composePath, imageTag, deploymentImages{}, timeout, stdout, arguments...)
}

func (m *Manager) composeWithImages(composePath, imageTag string, images deploymentImages, timeout time.Duration, stdout io.Writer, arguments ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	envFile := m.envPath()
	if images.backend != "" {
		var err error
		envFile, err = m.writeComposeEnvOverride(images)
		if err != nil {
			return fmt.Errorf("准备目标 Compose 环境：%w", err)
		}
		defer os.Remove(envFile)
	}
	args := []string{"compose", "--project-name", composeProjectName(m.config.InstallDir), "--env-file", envFile, "-f", composePath}
	args = append(args, arguments...)
	var stderr bytes.Buffer
	if stdout == nil {
		stdout = io.Discard
	}
	environment := []string{"CANVAS_IMAGE_TAG=" + strings.TrimPrefix(imageTag, "v")}
	// Shell 环境优先于 --env-file，必须显式覆盖，防止已导出的旧镜像绕过所选来源。
	values, err := readEnvFile(envFile)
	if err != nil {
		return err
	}
	for _, key := range []string{"CANVAS_BACKEND_IMAGE", "CANVAS_WEB_IMAGE", "CANVAS_YINGCE_AGENT_IMAGE"} {
		if value := values[key]; value != "" {
			environment = append(environment, key+"="+value)
		}
	}
	err = m.runner.Run(ctx, "docker", args, environment, stdout, &stderr)
	if err != nil {
		message := strings.TrimSpace(stderr.String())
		if len(message) > 1000 {
			message = message[len(message)-1000:]
		}
		if message != "" {
			return fmt.Errorf("docker compose %s：%s", strings.Join(arguments, " "), message)
		}
		return fmt.Errorf("docker compose %s：%w", strings.Join(arguments, " "), err)
	}
	return nil
}

func composeProjectName(installDir string) string {
	name := filepath.Base(filepath.Clean(installDir))
	if name == "." || name == string(filepath.Separator) || name == "" {
		return "open-ai-canvas"
	}
	var builder strings.Builder
	for _, char := range strings.ToLower(name) {
		if (char >= 'a' && char <= 'z') || (char >= '0' && char <= '9') || char == '-' || char == '_' {
			builder.WriteRune(char)
		}
	}
	if result := strings.Trim(builder.String(), "-_ "); result != "" {
		return result
	}
	return "open-ai-canvas"
}

func (m *Manager) writeComposeEnvOverride(images deploymentImages) (string, error) {
	data, err := os.ReadFile(m.envPath())
	if err != nil {
		return "", err
	}
	path := filepath.Join(m.config.StateDir, ".compose-env-override-"+randomID())
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", err
	}
	cleanup := func() { _ = os.Remove(path) }
	if err := setEnvValue(path, "CANVAS_BACKEND_IMAGE", images.backend); err != nil {
		cleanup()
		return "", err
	}
	if err := setEnvValue(path, "CANVAS_WEB_IMAGE", images.web); err != nil {
		cleanup()
		return "", err
	}
	if err := setEnvValue(path, "CANVAS_YINGCE_AGENT_IMAGE", images.agent); err != nil {
		cleanup()
		return "", err
	}
	// Backfill required secrets in the temporary override file so preflight/pull/migrate
	// can validate and run the target Compose file on legacy .env installations before
	// setDeploymentImages persists the final values.
	if err := ensureAgentToken(path); err != nil {
		cleanup()
		return "", err
	}
	return path, nil
}

func (m *Manager) verifyImages(images deploymentImages) (deploymentImages, error) {
	return m.verifyImagesWithChecksums(images, nil)
}

func (m *Manager) verifyImagesWithChecksums(images deploymentImages, checksums []byte) (deploymentImages, error) {
	type imageEntry struct {
		name string
		ref  string
	}
	entries := []imageEntry{
		{name: "backend", ref: images.backend},
		{name: "web", ref: images.web},
		{name: "yingce-agent", ref: images.agent},
	}
	digests := make([]string, 0, len(entries))
	for _, entry := range entries {
		image := entry.ref
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		var output bytes.Buffer
		var stderr bytes.Buffer
		err := m.runner.Run(ctx, "docker", []string{"image", "inspect", image, "--format", "{{json .RepoDigests}}"}, nil, &output, &stderr)
		cancel()
		if err != nil {
			return deploymentImages{}, fmt.Errorf("校验目标镜像摘要失败：%s", strings.TrimSpace(stderr.String()))
		}
		var repositoryDigests []string
		if err := json.Unmarshal(output.Bytes(), &repositoryDigests); err != nil {
			return deploymentImages{}, fmt.Errorf("解析目标镜像摘要失败：%w", err)
		}
		repository := strings.Split(image, ":")[0]
		var digest string
		var actualHex string
		for _, candidate := range repositoryDigests {
			if strings.HasPrefix(candidate, repository+"@sha256:") {
				hexPart := strings.TrimPrefix(candidate, repository+"@sha256:")
				decoded, err := hex.DecodeString(hexPart)
				if err != nil || len(decoded) != sha256.Size {
					continue
				}
				digest = candidate
				actualHex = strings.ToLower(hexPart)
				break
			}
		}
		if digest == "" {
			return deploymentImages{}, fmt.Errorf("目标镜像 %s 未包含仓库摘要", image)
		}
		if len(checksums) > 0 {
			expectedHex, checkErr := releaseChecksum(checksums, entry.name+".image.digest")
			if checkErr != nil {
				m.mu.Lock()
				imageSource := m.state.Sources.ImageSource
				m.mu.Unlock()
				if strings.TrimSpace(m.config.ReleasePublicKey) != "" || imageSource == "nju" {
					return deploymentImages{}, fmt.Errorf("目标 Release 缺少 %s 镜像摘要校验项：%w", entry.name, checkErr)
				}
			} else if actualHex != expectedHex {
				return deploymentImages{}, fmt.Errorf("目标镜像 %s 摘要校验失败：期望 sha256:%s，实际 sha256:%s", entry.name, expectedHex, actualHex)
			}
		}
		digests = append(digests, digest)
	}
	return deploymentImages{backend: digests[0], web: digests[1], agent: digests[2]}, nil
}

func setDeploymentImages(path, version string, images deploymentImages) error {
	if err := setEnvValue(path, "CANVAS_IMAGE_TAG", strings.TrimPrefix(version, "v")); err != nil {
		return err
	}
	if err := setEnvValue(path, "CANVAS_BACKEND_IMAGE", images.backend); err != nil {
		return err
	}
	if err := setEnvValue(path, "CANVAS_WEB_IMAGE", images.web); err != nil {
		return err
	}
	if err := setEnvValue(path, "CANVAS_YINGCE_AGENT_IMAGE", images.agent); err != nil {
		return err
	}
	if err := ensureAgentToken(path); err != nil {
		return err
	}
	return ensureRedisPassword(path)
}

func ensureRedisPassword(path string) error {
	values, err := readEnvFile(path)
	if err != nil {
		return err
	}
	if strings.TrimSpace(values["CANVAS_REDIS_PASSWORD"]) != "" {
		return nil
	}
	redisURL := strings.TrimSpace(values["REDIS_URL"])
	// Only backfill password for deployments using the built-in unauthenticated redis service.
	// External Redis instances (or URLs already carrying credentials) must be left untouched.
	var dbSuffix string
	switch {
	case redisURL == "":
		dbSuffix = "/0"
	case strings.HasPrefix(redisURL, "redis://redis:6379"):
		dbSuffix = strings.TrimPrefix(redisURL, "redis://redis:6379")
		if dbSuffix == "" {
			dbSuffix = "/0"
		}
	case strings.HasPrefix(redisURL, "redis://redis/"):
		dbSuffix = strings.TrimPrefix(redisURL, "redis://redis")
	default:
		return nil
	}
	secret := make([]byte, 24)
	if _, err := rand.Read(secret); err != nil {
		return fmt.Errorf("生成 Redis 密码：%w", err)
	}
	password := hex.EncodeToString(secret)
	if err := setEnvValue(path, "CANVAS_REDIS_PASSWORD", password); err != nil {
		return err
	}
	return setEnvValue(path, "REDIS_URL", "redis://:"+password+"@redis:6379"+dbSuffix)
}

func ensureAgentToken(path string) error {
	values, err := readEnvFile(path)
	if err != nil {
		return err
	}
	agentToken := strings.TrimSpace(values["YINGCE_AGENT_TOKEN"])
	updaterToken := strings.TrimSpace(values["CANVAS_UPDATER_TOKEN"])
	if len(agentToken) >= 32 && (updaterToken == "" || agentToken != updaterToken) {
		return nil
	}
	token := make([]byte, 32)
	if _, err := rand.Read(token); err != nil {
		return fmt.Errorf("生成 Agent 服务凭证：%w", err)
	}
	return setEnvValue(path, "YINGCE_AGENT_TOKEN", hex.EncodeToString(token))
}

func (m *Manager) createBackup(version string) (Backup, error) {
	now := time.Now().UTC()
	id := "backup-" + now.Format("20060102-150405")
	path := filepath.Join(m.config.BackupDir, id+".zip")
	temporary := path + ".partial"
	file, err := os.OpenFile(temporary, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return Backup{}, fmt.Errorf("创建备份文件：%w", err)
	}
	removeTemporary := true
	defer func() {
		_ = file.Close()
		if removeTemporary {
			_ = os.Remove(temporary)
		}
	}()
	hasher := sha256.New()
	archive := zip.NewWriter(io.MultiWriter(file, hasher))
	metadata, _ := json.MarshalIndent(map[string]any{"id": id, "version": version, "createdAt": now, "format": 1}, "", "  ")
	if err := writeZipBytes(archive, "metadata.json", metadata); err != nil {
		return Backup{}, err
	}
	databaseEntry, err := archive.CreateHeader(&zip.FileHeader{Name: "database.dump", Method: zip.Store})
	if err != nil {
		return Backup{}, err
	}
	values, err := readEnvFile(m.envPath())
	if err != nil {
		return Backup{}, err
	}
	postgresUser := firstNonEmpty(values["POSTGRES_USER"], "open_ai_canvas")
	postgresDB := firstNonEmpty(values["POSTGRES_DB"], "open_ai_canvas")
	if err := m.compose(m.composePath(), version, m.config.StepTimeout, databaseEntry, "exec", "-T", "postgres", "pg_dump", "-U", postgresUser, "-d", postgresDB, "-Fc"); err != nil {
		return Backup{}, fmt.Errorf("备份 PostgreSQL：%w", err)
	}
	dataEntry, err := archive.CreateHeader(&zip.FileHeader{Name: "backend-data.tar", Method: zip.Store})
	if err != nil {
		return Backup{}, err
	}
	// Backend 已停止；复用旧镜像与原数据卷，以默认非 root 用户（app）直接读取 /data，避免 cap_drop=[ALL] 下 --user root 失去 DAC_OVERRIDE 权限。
	if err := m.compose(m.composePath(), version, m.config.StepTimeout, dataEntry, "run", "--rm", "--no-deps", "--pull", "never", "-T", "--entrypoint", "tar", "backend", "-C", "/data", "--exclude=./database-backups", "-cf", "-", "."); err != nil {
		return Backup{}, fmt.Errorf("备份数据目录：%w", err)
	}
	if err := archive.Close(); err != nil {
		return Backup{}, fmt.Errorf("完成 ZIP 备份：%w", err)
	}
	if err := file.Sync(); err != nil {
		return Backup{}, fmt.Errorf("同步 ZIP 备份：%w", err)
	}
	if err := file.Close(); err != nil {
		return Backup{}, err
	}
	stat, err := os.Stat(temporary)
	if err != nil {
		return Backup{}, err
	}
	checksum := "sha256:" + hex.EncodeToString(hasher.Sum(nil))
	if err := verifyZipBackup(temporary, checksum); err != nil {
		return Backup{}, err
	}
	if err := os.Rename(temporary, path); err != nil {
		return Backup{}, fmt.Errorf("提交 ZIP 备份：%w", err)
	}
	removeTemporary = false
	return Backup{ID: id, Path: path, Checksum: checksum, Size: stat.Size(), CreatedAt: now, Version: version}, nil
}

func writeZipBytes(writer *zip.Writer, name string, data []byte) error {
	entry, err := writer.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate})
	if err != nil {
		return err
	}
	_, err = entry.Write(data)
	return err
}

func verifyZipBackup(path, expected string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	hasher := sha256.New()
	if _, err := io.Copy(hasher, file); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	actual := "sha256:" + hex.EncodeToString(hasher.Sum(nil))
	if actual != expected {
		return fmt.Errorf("ZIP 备份校验失败：期望 %s，实际 %s", expected, actual)
	}
	archive, err := zip.OpenReader(path)
	if err != nil {
		return fmt.Errorf("ZIP 备份无法打开：%w", err)
	}
	defer archive.Close()
	required := map[string]bool{"metadata.json": false, "database.dump": false, "backend-data.tar": false}
	for _, entry := range archive.File {
		if entry.Name == "database.dump" && entry.UncompressedSize64 > 0 {
			if err := validateDatabaseDump(entry); err != nil {
				return fmt.Errorf("备份数据库校验失败：%w", err)
			}
		}
		if _, ok := required[entry.Name]; ok && entry.UncompressedSize64 > 0 {
			required[entry.Name] = true
		}
	}
	for name, present := range required {
		if !present {
			return fmt.Errorf("ZIP 备份缺少有效文件 %s", name)
		}
	}
	return nil
}

const pgDumpCustomHeader = "PGDMP"

// 迁移前和回退删库前均校验 database.dump。pg_dump -Fc 归档
// 以 "PGDMP" 开头，并且整个条目必须能完整读出（zip 读取器在结尾校验 CRC）。
func validateDatabaseDump(dump *zip.File) error {
	if dump.UncompressedSize64 < uint64(len(pgDumpCustomHeader)) {
		return errors.New("备份中的 database.dump 为空或过小")
	}
	reader, err := dump.Open()
	if err != nil {
		return fmt.Errorf("打开备份数据库：%w", err)
	}
	defer reader.Close()
	header := make([]byte, len(pgDumpCustomHeader))
	if _, err := io.ReadFull(reader, header); err != nil {
		return fmt.Errorf("读取备份数据库头：%w", err)
	}
	if string(header) != pgDumpCustomHeader {
		return errors.New("备份中的 database.dump 不是 pg_dump 自定义格式归档")
	}
	if _, err := io.Copy(io.Discard, reader); err != nil {
		return fmt.Errorf("备份数据库无法完整读取：%w", err)
	}
	return nil
}

func (m *Manager) restoreDatabase(backup Backup) error {
	if err := verifyZipBackup(backup.Path, backup.Checksum); err != nil {
		return fmt.Errorf("拒绝恢复未通过校验的备份：%w", err)
	}
	archive, err := zip.OpenReader(backup.Path)
	if err != nil {
		return err
	}
	defer archive.Close()
	var dump *zip.File
	for _, entry := range archive.File {
		if entry.Name == "database.dump" {
			dump = entry
			break
		}
	}
	if dump == nil {
		return errors.New("备份中不存在 database.dump")
	}
	reader, err := dump.Open()
	if err != nil {
		return err
	}
	defer reader.Close()
	values, err := readEnvFile(m.envPath())
	if err != nil {
		return err
	}
	postgresUser := firstNonEmpty(values["POSTGRES_USER"], "open_ai_canvas")
	postgresDB := firstNonEmpty(values["POSTGRES_DB"], "open_ai_canvas")
	if postgresDB == "postgres" || strings.HasPrefix(postgresDB, "template") {
		return fmt.Errorf("拒绝覆盖 PostgreSQL 系统数据库 %q", postgresDB)
	}
	if err := m.compose(m.composePath(), backup.Version, 5*time.Minute, nil, "exec", "-T", "postgres", "dropdb", "-U", postgresUser, "--if-exists", "--force", postgresDB); err != nil {
		return fmt.Errorf("删除待恢复数据库：%w", err)
	}
	if err := m.compose(m.composePath(), backup.Version, 5*time.Minute, nil, "exec", "-T", "postgres", "createdb", "-U", postgresUser, "-O", postgresUser, postgresDB); err != nil {
		return fmt.Errorf("重建待恢复数据库：%w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), m.config.StepTimeout)
	defer cancel()
	args := []string{"compose", "--project-name", composeProjectName(m.config.InstallDir), "--env-file", m.envPath(), "-f", m.composePath(), "exec", "-T", "postgres", "pg_restore", "-U", postgresUser, "-d", postgresDB, "--no-owner", "--no-privileges"}
	environment := []string{"CANVAS_IMAGE_TAG=" + strings.TrimPrefix(backup.Version, "v")}
	for _, key := range []string{"CANVAS_BACKEND_IMAGE", "CANVAS_WEB_IMAGE", "CANVAS_YINGCE_AGENT_IMAGE"} {
		if value := values[key]; value != "" {
			environment = append(environment, key+"="+value)
		}
	}
	var stderr bytes.Buffer
	command := execCommandWithInput{runner: m.runner, input: reader}
	if err := command.Run(ctx, "docker", args, environment, io.Discard, &stderr); err != nil {
		if detail := strings.TrimSpace(stderr.String()); detail != "" {
			return fmt.Errorf("恢复 PostgreSQL：%s：%w", detail, err)
		}
		return fmt.Errorf("恢复 PostgreSQL：%w", err)
	}
	return nil
}

// restoreBackendDataScript 在目标卷内先解压到同文件系统临时目录再切换，
// 确保 tar 流中断或损坏时不会清空原有 /data，同时保留 createBackup 排除的 database-backups 目录。
const restoreBackendDataScript = `set -eu
data_dir="$1"
test -d "$data_dir"
stage=$(mktemp -d "$data_dir/.rollback-stage.XXXXXX")
prev=""
cleanup() {
    rm -rf "$stage"
    if [ -n "$prev" ] && [ -d "$prev" ]; then
        rmdir "$prev" 2>/dev/null || true
    fi
}
trap cleanup EXIT
tar -xpf - -C "$stage"
prev=$(mktemp -d "$data_dir/.rollback-prev.XXXXXX")
restore_prev() {
    if [ "${1:-0}" = "1" ]; then
        for partial in "$data_dir"/* "$data_dir"/.[!.]* "$data_dir"/..?*; do
            [ -e "$partial" ] || [ -L "$partial" ] || continue
            base=$(basename "$partial")
            if [ "$base" = "database-backups" ] || [ "$partial" = "$stage" ] || [ "$partial" = "$prev" ]; then
                continue
            fi
            rm -rf "$partial" || true
        done
    fi
    for item in "$prev"/* "$prev"/.[!.]* "$prev"/..?*; do
        [ -e "$item" ] || [ -L "$item" ] || continue
        mv "$item" "$data_dir/" || true
    done
    rm -rf "$prev"
}
for entry in "$data_dir"/* "$data_dir"/.[!.]* "$data_dir"/..?*; do
    [ -e "$entry" ] || [ -L "$entry" ] || continue
    base=$(basename "$entry")
    if [ "$base" = "database-backups" ] || [ "$entry" = "$stage" ] || [ "$entry" = "$prev" ]; then
        continue
    fi
    if ! mv "$entry" "$prev/"; then
        restore_prev 0
        exit 1
    fi
done
for entry in "$stage"/* "$stage"/.[!.]* "$stage"/..?*; do
    [ -e "$entry" ] || [ -L "$entry" ] || continue
    base=$(basename "$entry")
    if [ "$base" = "database-backups" ]; then
        continue
    fi
    if ! mv "$entry" "$data_dir/"; then
        restore_prev 1
        exit 1
    fi
done
rm -rf "$prev" "$stage"
`

func (m *Manager) restoreBackendData(backup Backup) error {
	if err := verifyZipBackup(backup.Path, backup.Checksum); err != nil {
		return fmt.Errorf("拒绝恢复未通过校验的备份：%w", err)
	}
	archive, err := zip.OpenReader(backup.Path)
	if err != nil {
		return err
	}
	defer archive.Close()
	var dataArchive *zip.File
	for _, entry := range archive.File {
		if entry.Name == "backend-data.tar" {
			dataArchive = entry
			break
		}
	}
	if dataArchive == nil {
		return errors.New("备份中不存在 backend-data.tar")
	}
	reader, err := dataArchive.Open()
	if err != nil {
		return err
	}
	defer reader.Close()
	values, err := readEnvFile(m.envPath())
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), m.config.StepTimeout)
	defer cancel()
	args := []string{
		"compose",
		"--project-name", composeProjectName(m.config.InstallDir),
		"--env-file", m.envPath(),
		"-f", m.composePath(),
		"run", "--rm", "--no-deps", "--pull", "never", "-T",
		"--entrypoint", "sh",
		"backend",
		"-ec", restoreBackendDataScript,
		"_", "/data",
	}
	environment := []string{"CANVAS_IMAGE_TAG=" + strings.TrimPrefix(backup.Version, "v")}
	for _, key := range []string{"CANVAS_BACKEND_IMAGE", "CANVAS_WEB_IMAGE", "CANVAS_YINGCE_AGENT_IMAGE"} {
		if value := values[key]; value != "" {
			environment = append(environment, key+"="+value)
		}
	}
	var stderr bytes.Buffer
	command := execCommandWithInput{runner: m.runner, input: reader}
	if err := command.Run(ctx, "docker", args, environment, io.Discard, &stderr); err != nil {
		if detail := strings.TrimSpace(stderr.String()); detail != "" {
			return fmt.Errorf("恢复数据目录：%s：%w", detail, err)
		}
		return fmt.Errorf("恢复数据目录：%w", err)
	}
	return nil
}

type execCommandWithInput struct {
	runner commandRunner
	input  io.Reader
}

func (c execCommandWithInput) Run(ctx context.Context, name string, args, environment []string, stdout, stderr io.Writer) error {
	runner, ok := c.runner.(execRunner)
	if !ok {
		return errors.New("当前命令执行器不支持标准输入")
	}
	command := exec.CommandContext(ctx, name, args...)
	command.Dir = runner.dir
	command.Env = append(os.Environ(), environment...)
	command.Stdin = c.input
	command.Stdout = stdout
	command.Stderr = stderr
	return command.Run()
}

func (m *Manager) verifyHealthy(targetVersion string) error {
	healthURL := m.healthURL()
	deadline := time.Now().Add(10 * time.Minute)
	stableSince := time.Time{}
	for time.Now().Before(deadline) {
		if err := m.checkHealthOnce(healthURL, targetVersion); err != nil {
			stableSince = time.Time{}
		} else if stableSince.IsZero() {
			stableSince = time.Now()
		} else if time.Since(stableSince) >= m.config.StableWindow {
			return nil
		}
		time.Sleep(2 * time.Second)
	}
	return fmt.Errorf("目标版本 %s 未在健康检查窗口内稳定就绪", targetVersion)
}

func (m *Manager) healthURL() string {
	if configured := strings.TrimSpace(m.config.HealthURL); configured != "" {
		return configured
	}
	values, err := readEnvFile(m.envPath())
	if err != nil {
		return "http://127.0.0.1:3000/api/health/ready"
	}
	host := strings.TrimSpace(values["CANVAS_BIND_HOST"])
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		host = "127.0.0.1"
	default:
		trimmed := strings.Trim(host, "[]")
		if strings.Contains(trimmed, ":") {
			host = "[" + trimmed + "]"
		} else {
			host = trimmed
		}
	}
	return "http://" + host + ":" + firstNonEmpty(values["CANVAS_HTTP_PORT"], "3000") + "/api/health/ready"
}

func (m *Manager) checkHealthOnce(healthURL, targetVersion string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, healthURL, nil)
	if err != nil {
		return fmt.Errorf("构造健康检查请求：%w", err)
	}
	response, err := m.httpClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("健康接口返回 HTTP %d", response.StatusCode)
	}
	var payload struct {
		Code int `json:"code"`
		Data struct {
			Build struct {
				Version string `json:"version"`
			} `json:"build"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 256<<10)).Decode(&payload); err != nil {
		return err
	}
	if payload.Code != 0 {
		return errors.New("健康接口业务状态异常")
	}
	if IsReleaseVersion(targetVersion) {
		if strings.TrimSpace(payload.Data.Build.Version) == "" {
			return fmt.Errorf("健康接口未返回运行版本号，期望 %s", targetVersion)
		}
		if CompareVersions(payload.Data.Build.Version, targetVersion) != 0 {
			return fmt.Errorf("运行版本仍为 %s，期望 %s", payload.Data.Build.Version, targetVersion)
		}
	}
	return nil
}

func readEnvFile(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取 %s：%w", path, err)
	}
	values := make(map[string]string)
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if ok {
			values[strings.TrimSpace(key)] = strings.Trim(strings.TrimSpace(value), "\"")
		}
	}
	return values, nil
}

func setEnvValue(path, key, value string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	found := false
	for index, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, key+"=") {
			lines[index] = key + "=" + value
			found = true
		}
	}
	if !found {
		lines = append(lines, key+"="+value)
	}
	stat, err := os.Stat(path)
	if err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".env-*.tmp")
	if err != nil {
		return err
	}
	temporaryName := temporary.Name()
	defer os.Remove(temporaryName)
	if err := temporary.Chmod(stat.Mode().Perm()); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporaryName, path)
}

func replaceFile(source, target string, mode os.FileMode) error {
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	if mode == 0 {
		if stat, statErr := os.Stat(target); statErr == nil {
			mode = stat.Mode().Perm()
		} else {
			mode = 0o600
		}
	}
	temporary, err := os.CreateTemp(filepath.Dir(target), ".compose-*.tmp")
	if err != nil {
		return err
	}
	temporaryName := temporary.Name()
	defer os.Remove(temporaryName)
	if err := temporary.Chmod(mode); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporaryName, target)
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
