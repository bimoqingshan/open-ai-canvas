package app

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"os"
	"path"
	"strings"
	"unicode"

	"yingce/backend/internal/model"
)

const AgentAvatarBundleMaxBytes int64 = 128 << 20

const (
	agentAvatarBundleResourceKind        = "agent-avatar-bundle"
	agentAvatarBundleMaxExpanded  uint64 = 384 << 20
	agentAvatarBundleMaxFileBytes int64  = 64 << 20
	agentAvatarBundleMaxEntries          = 128
	agentAvatarManifestMaxBytes   int64  = 2 << 20
)

type AgentAvatarBundleManifest struct {
	Version int               `json:"version"`
	Width   int               `json:"width"`
	Height  int               `json:"height"`
	Clips   map[string]string `json:"clips"`
}

type AgentAvatarBundleImport struct {
	ResourceID string                    `json:"resourceId"`
	Manifest   AgentAvatarBundleManifest `json:"manifest"`
}

func validAgentAvatarBundlePath(name string) bool {
	return name != "" && len(name) <= 128 && path.Clean(name) == name && !path.IsAbs(name) &&
		!strings.ContainsAny(name, "\\:%?#") && strings.IndexFunc(name, unicode.IsControl) == -1
}

func ignoredAgentAvatarMetadata(name string) bool {
	return name == ".DS_Store" || strings.HasPrefix(name, "__MACOSX/") || strings.HasPrefix(path.Base(name), "._")
}

func readAgentAvatarZipFile(file *zip.File, maxBytes int64) ([]byte, error) {
	if file.UncompressedSize64 > uint64(maxBytes) {
		return nil, BadAuthRequest("动画包文件超过大小限制")
	}
	reader, err := file.Open()
	if err != nil {
		return nil, BadAuthRequest("动画包文件损坏")
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, maxBytes+1))
	if err != nil || int64(len(data)) > maxBytes || uint64(len(data)) != file.UncompressedSize64 {
		return nil, BadAuthRequest("动画包文件损坏或超过大小限制")
	}
	return data, nil
}

func parseAgentAvatarManifest(data []byte) (AgentAvatarBundleManifest, error) {
	var manifest AgentAvatarBundleManifest
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil {
		return manifest, BadAuthRequest("avatar.json 格式无效")
	}
	if decoder.Decode(new(any)) != io.EOF || manifest.Version != 1 || manifest.Width < 1 || manifest.Width > 4096 || manifest.Height < 1 || manifest.Height > 4096 || len(manifest.Clips) == 0 || len(manifest.Clips) > 64 {
		return manifest, BadAuthRequest("avatar.json 版本、尺寸或 clips 无效")
	}
	for id, file := range manifest.Clips {
		if !validAvatarClipID(id) || !validAgentAvatarBundlePath(file) || path.Base(file) != file || strings.ToLower(path.Ext(file)) != ".mp4" {
			return manifest, BadAuthRequest("avatar.json 包含无效的动画名称或 MP4 路径")
		}
	}
	return manifest, nil
}

func validAgentAvatarMP4Header(head []byte, totalSize int64) bool {
	if len(head) < 12 || totalSize < 12 {
		return false
	}
	sample := head
	if len(sample) > 512 {
		sample = sample[:512]
	}
	return detectAppearanceMIME(AppearanceAssetVideo, sample, totalSize) == "video/mp4"
}

func validAgentAvatarMP4(data []byte) bool {
	return validAgentAvatarMP4Header(data, int64(len(data)))
}

func validateAgentAvatarMP4File(file *zip.File, maxBytes int64) error {
	if file.UncompressedSize64 > uint64(maxBytes) {
		return BadAuthRequest("动画包文件超过大小限制")
	}
	reader, err := file.Open()
	if err != nil {
		return BadAuthRequest("动画包文件损坏")
	}
	defer reader.Close()
	head := make([]byte, 512)
	headLen, readErr := io.ReadFull(io.LimitReader(reader, maxBytes+1), head)
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		return BadAuthRequest("动画包文件损坏或超过大小限制")
	}
	head = head[:headLen]
	rest, copyErr := io.Copy(io.Discard, io.LimitReader(reader, maxBytes+1-int64(headLen)))
	total := int64(headLen) + rest
	if copyErr != nil || total > maxBytes || uint64(total) != file.UncompressedSize64 {
		return BadAuthRequest("动画包文件损坏或超过大小限制")
	}
	if !validAgentAvatarMP4Header(head, total) {
		return BadAuthRequest("动画文件不是有效 MP4：" + file.Name)
	}
	return nil
}

func validateAgentAvatarBundleArchive(reader io.ReaderAt, size int64) (AgentAvatarBundleManifest, error) {
	if size <= 0 || size > AgentAvatarBundleMaxBytes {
		return AgentAvatarBundleManifest{}, BadAuthRequest("Agent 动画包须为非空 ZIP 且不超过 128 MiB")
	}
	archive, err := zip.NewReader(reader, size)
	if err != nil {
		return AgentAvatarBundleManifest{}, BadAuthRequest("无法读取 Agent 动画 ZIP")
	}
	if len(archive.File) > agentAvatarBundleMaxEntries {
		return AgentAvatarBundleManifest{}, BadAuthRequest("Agent 动画 ZIP 最多 128 个条目")
	}
	files := make(map[string]*zip.File)
	folded := make(map[string]struct{})
	var total uint64
	for _, file := range archive.File {
		name := strings.TrimSuffix(file.Name, "/")
		if !validAgentAvatarBundlePath(name) {
			return AgentAvatarBundleManifest{}, BadAuthRequest("动画包包含非法路径")
		}
		if ignoredAgentAvatarMetadata(name) || file.FileInfo().IsDir() {
			continue
		}
		if !file.Mode().IsRegular() || strings.Contains(name, "/") {
			return AgentAvatarBundleManifest{}, BadAuthRequest("动画包仅允许根目录中的普通文件")
		}
		key := strings.ToLower(name)
		if _, exists := folded[key]; exists {
			return AgentAvatarBundleManifest{}, BadAuthRequest("动画包包含重复文件名")
		}
		folded[key] = struct{}{}
		if name != "avatar.json" && strings.ToLower(path.Ext(name)) != ".mp4" {
			return AgentAvatarBundleManifest{}, BadAuthRequest("动画包只允许 avatar.json 和 MP4 文件")
		}
		if file.UncompressedSize64 > uint64(agentAvatarBundleMaxFileBytes) || total > agentAvatarBundleMaxExpanded-file.UncompressedSize64 {
			return AgentAvatarBundleManifest{}, BadAuthRequest("动画包解压内容超过 384 MiB 限制")
		}
		total += file.UncompressedSize64
		files[name] = file
	}
	manifestFile := files["avatar.json"]
	if manifestFile == nil {
		return AgentAvatarBundleManifest{}, BadAuthRequest("动画包缺少根目录 avatar.json")
	}
	manifestBytes, err := readAgentAvatarZipFile(manifestFile, agentAvatarManifestMaxBytes)
	if err != nil {
		return AgentAvatarBundleManifest{}, err
	}
	manifest, err := parseAgentAvatarManifest(manifestBytes)
	if err != nil {
		return AgentAvatarBundleManifest{}, err
	}
	usedFiles := make(map[string]struct{}, len(manifest.Clips))
	for _, fileName := range manifest.Clips {
		file := files[fileName]
		if file == nil {
			return AgentAvatarBundleManifest{}, BadAuthRequest("avatar.json 引用的 MP4 不存在：" + fileName)
		}
		if _, used := usedFiles[fileName]; used {
			return AgentAvatarBundleManifest{}, BadAuthRequest("多个动画不能重复引用同一个 MP4：" + fileName)
		}
		usedFiles[fileName] = struct{}{}
		if err := validateAgentAvatarMP4File(file, agentAvatarBundleMaxFileBytes); err != nil {
			return AgentAvatarBundleManifest{}, err
		}
	}
	if len(usedFiles) != len(files)-1 {
		return AgentAvatarBundleManifest{}, BadAuthRequest("动画包包含未在 avatar.json 中引用的 MP4")
	}
	return manifest, nil
}

func (s *Service) UploadAgentAvatarBundle(actor *model.User, header *multipart.FileHeader) (*AgentAvatarBundleImport, error) {
	if err := s.RequireAdmin(actor); err != nil {
		return nil, err
	}
	return s.uploadAgentAvatarBundle(actor, header)
}

func (s *Service) uploadAgentAvatarBundle(actor *model.User, header *multipart.FileHeader) (*AgentAvatarBundleImport, error) {
	if header == nil || header.Size <= 0 || header.Size > AgentAvatarBundleMaxBytes {
		return nil, BadAuthRequest("请选择不超过 128 MiB 的 Agent 动画 ZIP")
	}
	file, err := header.Open()
	if err != nil {
		return nil, err
	}
	defer file.Close()
	reader, ok := file.(io.ReaderAt)
	if !ok {
		return nil, BadAuthRequest("Agent 动画 ZIP 无法随机读取")
	}
	manifest, err := validateAgentAvatarBundleArchive(reader, header.Size)
	if err != nil {
		return nil, err
	}
	if tempPath, outSize, repacked, repackErr := normalizeAgentAvatarBundleZip(reader, header.Size, manifest, s.mediaStagingDir()); repackErr != nil {
		return nil, repackErr
	} else if repacked {
		defer func() { _ = os.Remove(tempPath) }()
		normalized, openErr := os.Open(tempPath)
		if openErr != nil {
			return nil, openErr
		}
		defer normalized.Close()
		resource, storeErr := s.uploadLocalResourceFile(actor.ID, header.Filename, outSize, agentAvatarBundleResourceKind, "application/zip", normalized)
		if storeErr != nil {
			return nil, storeErr
		}
		return &AgentAvatarBundleImport{ResourceID: resource.ID, Manifest: manifest}, nil
	}
	if header.Header == nil {
		header.Header = make(map[string][]string)
	}
	header.Header.Set("Content-Type", "application/zip")
	resource, err := s.uploadLocalResource(actor.ID, header, agentAvatarBundleResourceKind, 0, 0, 0)
	if err != nil {
		return nil, err
	}
	return &AgentAvatarBundleImport{ResourceID: resource.ID, Manifest: manifest}, nil
}

// normalizeAgentAvatarBundleZip rewrites Deflate-compressed MP4 entries into zip.Store
// so browsers can issue HTTP 206 Range requests directly via io.NewSectionReader without
// triggering repeated CPU-heavy Deflate decompression.
func normalizeAgentAvatarBundleZip(reader io.ReaderAt, size int64, manifest AgentAvatarBundleManifest, tempDir string) (string, int64, bool, error) {
	archive, err := zip.NewReader(reader, size)
	if err != nil {
		return "", 0, false, BadAuthRequest("无法读取 Agent 动画 ZIP")
	}
	files := make(map[string]*zip.File, len(archive.File))
	needsRepack := false
	for _, f := range archive.File {
		name := strings.TrimSuffix(f.Name, "/")
		if ignoredAgentAvatarMetadata(name) || f.FileInfo().IsDir() {
			continue
		}
		files[name] = f
		if strings.ToLower(path.Ext(name)) == ".mp4" && f.Method != zip.Store {
			needsRepack = true
		}
	}
	if !needsRepack {
		return "", 0, false, nil
	}
	if tempDir != "" {
		if mkErr := os.MkdirAll(tempDir, 0o700); mkErr != nil {
			tempDir = ""
		}
	}
	tmp, err := os.CreateTemp(tempDir, "avatar-bundle-store-*")
	if err != nil {
		return "", 0, false, err
	}
	tempPath := tmp.Name()
	cleanup := true
	defer func() {
		if tmp != nil {
			_ = tmp.Close()
		}
		if cleanup {
			_ = os.Remove(tempPath)
		}
	}()
	zw := zip.NewWriter(tmp)
	ordered := make([]string, 0, len(manifest.Clips)+1)
	ordered = append(ordered, "avatar.json")
	seen := map[string]struct{}{"avatar.json": {}}
	for _, name := range manifest.Clips {
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		ordered = append(ordered, name)
	}
	for _, name := range ordered {
		src := files[name]
		if src == nil {
			return "", 0, false, BadAuthRequest("动画包缺少文件：" + name)
		}
		maxEntryBytes := agentAvatarBundleMaxFileBytes
		if name == "avatar.json" {
			maxEntryBytes = agentAvatarManifestMaxBytes
		}
		entryReader, openErr := src.Open()
		if openErr != nil {
			return "", 0, false, BadAuthRequest("动画包文件损坏")
		}
		dstHeader := &zip.FileHeader{
			Name:     name,
			Method:   zip.Store,
			Modified: src.Modified,
		}
		dst, createErr := zw.CreateHeader(dstHeader)
		if createErr != nil {
			_ = entryReader.Close()
			return "", 0, false, createErr
		}
		copied, copyErr := io.Copy(dst, io.LimitReader(entryReader, maxEntryBytes+1))
		_ = entryReader.Close()
		if copyErr != nil || copied > maxEntryBytes || uint64(copied) != src.UncompressedSize64 {
			return "", 0, false, BadAuthRequest("动画包文件损坏或超过大小限制")
		}
	}
	if err := zw.Close(); err != nil {
		return "", 0, false, err
	}
	info, err := tmp.Stat()
	if err != nil {
		return "", 0, false, err
	}
	if info.Size() <= 0 || info.Size() > AgentAvatarBundleMaxBytes {
		return "", 0, false, BadAuthRequest("动画包解压后超过 128 MiB 限制")
	}
	if err := tmp.Close(); err != nil {
		return "", 0, false, err
	}
	tmp = nil
	cleanup = false
	return tempPath, info.Size(), true, nil
}

func (s *Service) validateAgentAvatarBundleResourceMetadata(actor *model.User, id, currentID string) (*model.Resource, error) {
	resource, err := s.repo.Resource(id)
	if err != nil || resource.Kind != agentAvatarBundleResourceKind || resource.Provider != "local" || resource.Status != model.ResourceStatusReady {
		return nil, BadAuthRequest("Agent 动画包不存在或未就绪")
	}
	if id != currentID && resource.UserID != actor.ID {
		return nil, Forbidden("只能启用自己上传的 Agent 动画包")
	}
	return resource, nil
}

func (s *Service) validateAgentAvatarBundleResource(actor *model.User, id, currentID string) (AgentAvatarBundleManifest, error) {
	resource, err := s.validateAgentAvatarBundleResourceMetadata(actor, id, currentID)
	if err != nil {
		return AgentAvatarBundleManifest{}, err
	}
	_, body, err := s.OpenResource(resource.UserID, id)
	if err != nil {
		return AgentAvatarBundleManifest{}, err
	}
	defer body.Close()
	reader, ok := body.(io.ReaderAt)
	if !ok {
		return AgentAvatarBundleManifest{}, BadAuthRequest("Agent 动画包无法读取")
	}
	return validateAgentAvatarBundleArchive(reader, resource.Size)
}

func (s *Service) OpenAgentAvatarBundleAsset(actor *model.User, id, name string) (*AppearanceAssetStream, error) {
	if !validAgentAvatarBundlePath(name) || name != "avatar.json" && (path.Base(name) != name || strings.ToLower(path.Ext(name)) != ".mp4") {
		return nil, BadAuthRequest("Agent 动画文件路径无效")
	}
	_, appearance, err := s.readAppearance()
	if err != nil {
		return nil, err
	}
	active := appearance.Canvas.AvatarType == "bundle" && appearance.Canvas.AvatarBundleResourceID == id
	resource, err := s.repo.Resource(id)
	if err != nil || resource.Kind != agentAvatarBundleResourceKind || resource.Provider != "local" || resource.Status != model.ResourceStatusReady {
		return nil, NotFound("Agent 动画包不存在")
	}
	if !active {
		if actor == nil {
			return nil, NotFound("Agent 动画包未启用")
		}
		if err := requirePersonalAppearanceActor(actor); err != nil {
			return nil, err
		}
		if resource.UserID != actor.ID {
			return nil, Forbidden("不能读取其他账号未启用的 Agent 动画包")
		}
	}
	_, body, err := s.OpenResource(resource.UserID, id)
	if err != nil {
		return nil, err
	}
	keepOpen := false
	defer func() {
		if !keepOpen {
			_ = body.Close()
		}
	}()
	reader, ok := body.(io.ReaderAt)
	if !ok {
		return nil, BadAuthRequest("Agent 动画包无法读取")
	}
	archive, err := zip.NewReader(reader, resource.Size)
	if err != nil {
		return nil, BadAuthRequest("Agent 动画 ZIP 损坏")
	}
	files := make(map[string]*zip.File, len(archive.File))
	for _, file := range archive.File {
		if !file.FileInfo().IsDir() && validAgentAvatarBundlePath(file.Name) && !ignoredAgentAvatarMetadata(file.Name) {
			files[file.Name] = file
		}
	}
	manifestFile := files["avatar.json"]
	if manifestFile == nil {
		return nil, BadAuthRequest("Agent 动画包缺少 avatar.json")
	}
	manifestData, err := readAgentAvatarZipFile(manifestFile, agentAvatarManifestMaxBytes)
	if err != nil {
		return nil, err
	}
	manifest, err := parseAgentAvatarManifest(manifestData)
	if err != nil {
		return nil, err
	}
	if name == "avatar.json" {
		memReader := bytes.NewReader(manifestData)
		return &AppearanceAssetStream{
			Body:        io.NopCloser(memReader),
			Seeker:      memReader,
			ContentType: "application/json",
			Size:        int64(len(manifestData)),
		}, nil
	}
	referenced := false
	for _, file := range manifest.Clips {
		if file == name {
			referenced = true
			break
		}
	}
	file := files[name]
	if !referenced || file == nil {
		return nil, NotFound("Agent 动画文件不存在")
	}
	if file.UncompressedSize64 > uint64(agentAvatarBundleMaxFileBytes) {
		return nil, BadAuthRequest("动画包文件超过大小限制")
	}
	size := int64(file.UncompressedSize64)
	if file.Method == zip.Store {
		if offset, offErr := file.DataOffset(); offErr == nil {
			section := io.NewSectionReader(reader, offset, size)
			head := make([]byte, min(size, 512))
			if len(head) > 0 {
				if _, readErr := section.ReadAt(head, 0); readErr != nil && !errors.Is(readErr, io.EOF) {
					return nil, BadAuthRequest("动画包文件损坏")
				}
			}
			if !validAgentAvatarMP4Header(head, size) {
				return nil, BadAuthRequest("Agent 动画文件不是有效 MP4")
			}
			keepOpen = true
			return &AppearanceAssetStream{
				Body:        &compositeReadCloser{Reader: section, closers: []io.Closer{body}},
				Seeker:      section,
				ContentType: "video/mp4",
				Size:        size,
			}, nil
		}
	}
	entryReader, err := file.Open()
	if err != nil {
		return nil, BadAuthRequest("动画包文件损坏")
	}
	head := make([]byte, min(size, 512))
	headLen, readErr := io.ReadFull(entryReader, head)
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		_ = entryReader.Close()
		return nil, BadAuthRequest("动画包文件损坏")
	}
	head = head[:headLen]
	if !validAgentAvatarMP4Header(head, size) {
		_ = entryReader.Close()
		return nil, BadAuthRequest("Agent 动画文件不是有效 MP4")
	}
	keepOpen = true
	remaining := max(size-int64(headLen), int64(0))
	streamReader := io.MultiReader(bytes.NewReader(head), io.LimitReader(entryReader, remaining))
	return &AppearanceAssetStream{
		Body:        &compositeReadCloser{Reader: streamReader, closers: []io.Closer{entryReader, body}},
		ContentType: "video/mp4",
		Size:        size,
	}, nil
}

func (s *Service) AgentAvatarBundleAsset(actor *model.User, id, name string) ([]byte, string, error) {
	stream, err := s.OpenAgentAvatarBundleAsset(actor, id, name)
	if err != nil {
		return nil, "", err
	}
	defer stream.Body.Close()
	data, err := io.ReadAll(io.LimitReader(stream.Body, agentAvatarBundleMaxFileBytes+1))
	if err != nil || int64(len(data)) > agentAvatarBundleMaxFileBytes || (stream.Size >= 0 && int64(len(data)) != stream.Size) {
		return nil, "", BadAuthRequest("动画包文件损坏或超过大小限制")
	}
	return data, stream.ContentType, nil
}
