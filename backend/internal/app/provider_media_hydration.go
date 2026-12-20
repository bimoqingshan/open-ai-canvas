// 生成输入媒体的准备：把画布上的资源引用转换成供应商可读取的形式（签名 URL 或 data URL）。
//
// 供应商能读取公网地址时优先给签名 URL；不能时才内联为 data URL，避免请求体过大。
// 看图（imageOnly）必然内联，超过模型的单张图片上限时先压缩，见 text_model_image_compression.go。

package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"yingce/backend/internal/model"
)

const maxInlineBase64ReferenceBytes int64 = 32 << 20

func (s *Service) hydrateGenerationMedia(userID string, input *canvasGenerationInput, policy providerMediaHydrationPolicy) error {
	return s.hydrateGenerationMediaContext(context.Background(), userID, input, policy)
}

func (s *Service) hydrateGenerationMediaContext(ctx context.Context, userID string, input *canvasGenerationInput, policy providerMediaHydrationPolicy) error {
	type hydrationWork struct {
		media  *providerMedia
		policy providerMediaHydrationPolicy
	}
	var work []hydrationWork
	groups := [][]providerMedia{input.ReferenceImages, input.ReferenceVideos, input.ReferenceAudios}
	for groupIndex, group := range groups {
		mediaPolicy := policy
		// 识图规划与 Agent 看图都发送归属校验后的实际像素，避免供应商无法读取签名 URL。
		// 视频、音频及其他普通生成任务保留原来的协议策略。
		inlineVision := input.Mode == "text" && ((input.AgentRequests != nil && input.AgentRequests.Canonical != nil) || metadataString(input.Metadata, "edit") == "layer-planning")
		if groupIndex == 0 && inlineVision {
			mediaPolicy = providerMediaHydrationPolicy{imageOnly: true}
			if input.Config.CapabilityConfig != nil && input.Config.CapabilityConfig.Text != nil {
				limits := input.Config.CapabilityConfig.Text.References
				if len(group) > limits.MaxImages {
					return errors.New("参考图片数量超过当前模型限制")
				}
				mediaPolicy.maxBytes = limits.MaxImageBytes
			}
		}
		// Agent vision uses its own inline-pixel contract; ordinary generation follows admin policy.
		if !inlineVision && len(group) > 0 {
			mode := []string{input.Config.mediaTransport.Image, input.Config.mediaTransport.Video, input.Config.mediaTransport.Audio}[groupIndex]
			var err error
			mediaPolicy, err = referenceMediaPolicy(mediaPolicy, mode, input.Mask != nil && groupIndex == 0)
			if err != nil {
				return err
			}
		}
		for index := range group {
			work = append(work, hydrationWork{media: &group[index], policy: mediaPolicy})
		}
	}
	if input.Mask != nil {
		work = append(work, hydrationWork{media: input.Mask, policy: policy})
	}
	if len(work) == 0 {
		return nil
	}
	if len(work) == 1 {
		return s.hydrateProviderMediaContext(ctx, userID, work[0].media, work[0].policy)
	}
	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	const maxHydrationWorkers = 4
	sem := make(chan struct{}, min(maxHydrationWorkers, len(work)))
	var wg sync.WaitGroup
	var errOnce sync.Once
	var firstErr error
	for _, item := range work {
		if workCtx.Err() != nil {
			break
		}
		wg.Add(1)
		go func(item hydrationWork) {
			defer wg.Done()
			defer func() {
				if rec := recover(); rec != nil {
					slog.Error("provider media hydration panic recovered", "userId", userID, "panic", rec, "stack", string(debug.Stack()))
					errOnce.Do(func() {
						firstErr = fmt.Errorf("准备参考媒体发生内部异常：%v", rec)
						cancel()
					})
				}
			}()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-workCtx.Done():
				return
			}
			if err := s.hydrateProviderMediaContext(workCtx, userID, item.media, item.policy); err != nil {
				errOnce.Do(func() {
					firstErr = err
					cancel()
				})
			}
		}(item)
	}
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	return workCtx.Err()
}

func (s *Service) hydrateProviderMedia(userID string, media *providerMedia, policy providerMediaHydrationPolicy) error {
	return s.hydrateProviderMediaContext(context.Background(), userID, media, policy)
}

func (s *Service) hydrateProviderMediaContext(ctx context.Context, userID string, media *providerMedia, policy providerMediaHydrationPolicy) error {
	if !strings.HasPrefix(media.StorageKey, "resource:") {
		value := strings.TrimSpace(media.URL)
		dataURLValue := strings.TrimSpace(media.DataURL)
		if dataURLValue != "" && !hasDataURLPrefix(dataURLValue) {
			return BadAuthRequest("参考素材 dataUrl 仅支持 data: 内嵌数据")
		}
		if policy.explicitTransport == "url" {
			if value == "" || hasDataURLPrefix(value) {
				return errors.New("URL 模式需要已上传素材或公网地址，请先把素材上传到画布")
			}
			if !strings.HasPrefix(strings.ToLower(value), "asset://") {
				if _, err := ValidateUserMediaURL(value); err != nil {
					return err
				}
			}
			media.URL = value
			media.DataURL = ""
			return nil
		}
		if value != "" && !strings.HasPrefix(strings.ToLower(value), "asset://") && !hasDataURLPrefix(value) {
			normalized, err := validateUserInputMediaURLSyntax(value)
			if err != nil {
				return err
			}
			media.URL = normalized
		}
		if policy.forceBase64 {
			if !hasDataURLPrefix(dataURLValue) {
				return errors.New("Base64 模式需要已上传素材或内嵌数据，请先把外部链接素材上传到画布")
			}
			media.URL = ""
			return nil
		}
		if policy.requireURL && hasDataURLPrefix(dataURLValue) {
			return errors.New("当前 JSON 视频协议的参考素材不能使用内嵌数据，请先上传到对象存储或提供公网素材地址")
		}
		return nil
	}
	resourceID := strings.TrimPrefix(media.StorageKey, "resource:")
	resource, err := s.resourceForUserOrOfficial(userID, resourceID)
	if err != nil {
		return fmt.Errorf("读取任务参考资源失败：%w", err)
	}
	if resource.Status != "ready" {
		return errors.New("任务参考资源尚未上传完成")
	}
	if policy.imageOnly && !strings.HasPrefix(strings.ToLower(resource.MimeType), "image/") {
		return errors.New("看图资源不是图片")
	}
	if policy.imageOnly {
		// 模型声明的单张图片上限不再是准入理由：超限图会在下面被压回上限以内；
		// 只有"上限本身就把硬顶当目标"的模型才在读取前拒绝（见 textModelImageRejectable）。
		if textModelImageRejectable(policy.maxBytes) && resource.Size > textModelImageCompressionMaxInput {
			return errors.New(textModelImageOversizedMessage())
		}
	} else if policy.maxBytes > 0 && resource.Size > policy.maxBytes {
		return errors.New("参考图片文件超过当前模型大小限制")
	}
	// 看图必然内联真实像素，不走签名 URL：URL 交付会让上游自己取回原始字节，
	// 压缩与缓存全部失效，模型声明的单图上限也随之形同虚设。
	// 正常调用方（hydrateGenerationMedia）已经用 imageOnly 覆盖了 preferURL，
	// 这条守卫是给直接传组合策略的调用方兜底，并把"必须读字节"变成显式契约。
	if policy.imageOnly && policy.preferURL && resourceUsesObjectStorage(resource) {
		return errTextModelImageLimitNeedsPixels
	}
	useObjectURL := policy.requireURL || (policy.preferURL && resourceUsesObjectStorage(resource))
	if useObjectURL {
		signedURL, err := s.providerResourceURL(resource, time.Time{})
		if err != nil {
			return fmt.Errorf("生成参考素材地址失败：%w", err)
		}
		media.URL = signedURL
		media.DataURL = ""
		media.MimeType = firstNonEmpty(media.MimeType, resource.MimeType)
		media.Bytes = resource.Size
		media.Width = resource.Width
		media.Height = resource.Height
		media.DurationMs = resource.DurationMs
		return nil
	}
	// Agent 看图以归属校验后的资源文件为准，不能让附带的内嵌内容替换真实图片。
	if !policy.imageOnly && !policy.forceBase64 && strings.HasPrefix(strings.TrimSpace(media.DataURL), "data:") {
		return nil
	}
	runtimePolicy, err := s.RuntimePolicy()
	if err != nil {
		return err
	}
	resourceLimit := megabytes(runtimePolicy.Resource.ResourceUploadMB)
	if policy.imageOnly {
		// 看图的模型上限在压缩之后才核：读取口径只受解码内存硬顶约束，
		// 否则超过模型上限的原图会在读完之前就被截断，压缩根本没机会执行。
		resourceLimit = min(resourceLimit, textModelImageCompressionMaxInput)
	} else {
		resourceLimit = min(resourceLimit, maxInlineBase64ReferenceBytes)
		if policy.maxBytes > 0 {
			resourceLimit = min(resourceLimit, policy.maxBytes)
		}
	}
	if resource.Size > resourceLimit {
		return fmt.Errorf("任务参考资源超过读取上限 %d 字节", resourceLimit)
	}
	knownSize := resource.Size
	if knownSize <= 0 || knownSize > resourceLimit {
		knownSize = resourceLimit
	}
	budget := min(max(knownSize, int64(64<<10))*5, providerBufferBudgetMax)
	if err := providerBufferBudget.Acquire(ctx, budget); err != nil {
		return err
	}
	defer providerBufferBudget.Release(budget)
	stream, err := s.openResourceRangeContext(ctx, resource.UserID, resource, "")
	if err != nil {
		return fmt.Errorf("读取任务参考资源失败：%w", err)
	}
	body := stream.Body
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, resourceLimit+1))
	if err != nil {
		return err
	}
	if int64(len(data)) > resourceLimit {
		return fmt.Errorf("任务参考资源超过读取上限 %d 字节", resourceLimit)
	}
	if policy.imageOnly && len(data) == 0 {
		return errors.New("看图资源内容为空")
	}
	mimeType := normalizedMediaMimeType(firstNonEmpty(media.MimeType, resource.MimeType), data)
	width, height := resource.Width, resource.Height
	if policy.imageOnly {
		// 按渠道模型声明的单张图片上限决定：没超就不压缩，超了才压回上限以内。
		compressed := compressImageForTextModel(data, mimeType, policy.maxBytes)
		if compressed.Compressed {
			data, mimeType = compressed.Data, compressed.MIME
			width, height = compressed.Width, compressed.Height
		}
		// 压缩够不到模型上限（认不出的编码、或上限小到无法达到）时仍按原有口径拒绝。
		if policy.maxBytes > 0 && int64(len(data)) > policy.maxBytes {
			return errors.New("参考图片文件超过当前模型大小限制")
		}
	}
	media.DataURL = dataURL(mimeType, data)
	if policy.imageOnly || policy.forceBase64 {
		media.URL = ""
	}
	media.MimeType = mimeType
	media.Bytes = int64(len(data))
	media.Width = width
	media.Height = height
	media.DurationMs = resource.DurationMs
	return nil
}

func resourceUsesObjectStorage(resource *model.Resource) bool {
	if resource == nil {
		return false
	}
	provider := strings.ToLower(strings.TrimSpace(resource.Provider))
	return provider != "" && provider != "local"
}

func normalizedMediaMimeType(declared string, data []byte) string {
	declared = strings.TrimSpace(strings.Split(declared, ";")[0])
	if declared != "" && declared != "application/octet-stream" {
		return declared
	}
	detected := strings.TrimSpace(strings.Split(http.DetectContentType(data), ";")[0])
	return defaultString(detected, "application/octet-stream")
}
