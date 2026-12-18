package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"math"
	"mime"
	"mime/multipart"
	"strconv"
	"strings"
	"time"

	_ "golang.org/x/image/webp"

	"yingce/backend/internal/imagebilling"
	"yingce/backend/internal/model"
	"yingce/backend/internal/protocol"
)

func imageBillingReservation(intent ModelRequestIntent) (int64, int64, error) {
	if intent.Capability != "image" || intent.Inputs["mask"] > 0 {
		return 0, 0, BadAuthRequest("图片用量计费需要图片请求，暂不支持蒙版输入计费")
	}
	inputs := int64(intent.Inputs["image"])
	outputs := int64(1)
	if value, exists := intent.Options["count"]; exists {
		count, err := strconv.ParseInt(fmt.Sprint(value), 10, 64)
		if err != nil || count < 1 {
			return 0, 0, BadAuthRequest("图片输出张数无效")
		}
		outputs = count
	}
	if intent.Operation == ImageOperationLayeredGeneration {
		if value, exists := intent.Options[ImageOptionLayerCount]; exists {
			count, err := strconv.ParseInt(fmt.Sprint(value), 10, 64)
			if err != nil || count < 3 || count > 6 {
				return 0, 0, BadAuthRequest("分层生成图层数须为 3 到 6")
			}
			outputs = count
		} else {
			return 0, 0, BadAuthRequest("分层生成缺少图层数")
		}
		if value, exists := intent.Options["count"]; exists {
			count, err := strconv.ParseInt(fmt.Sprint(value), 10, 64)
			if err != nil || count != 1 {
				return 0, 0, BadAuthRequest("分层生成一次只能生成一组图层")
			}
		}
	}
	layers := parseBool(fmt.Sprint(intent.Options["layerDecomposition"]), false)
	if layers && intent.Operation != ImageOperationLayeredGeneration {
		if inputs != 1 {
			return 0, 0, BadAuthRequest("图层拆分必须输入一张图片")
		}
		outputs = 30
		if value, exists := intent.Options["maxImages"]; exists {
			count, err := strconv.ParseInt(fmt.Sprint(value), 10, 64)
			if err != nil || count < 2 || count > 100 {
				return 0, 0, BadAuthRequest("图层拆分最多输出张数须为 2 到 100")
			}
			outputs = count
		}
	}
	if inputs < 0 || inputs > 128 || outputs < 1 || outputs > 128 {
		return 0, 0, BadAuthRequest("图片用量超出计费范围")
	}
	return inputs, outputs, nil
}

func imagePricingSnapshot(p *model.ImagePricing, pricing groupPricing) (*model.ImagePricing, error) {
	return imagebilling.MapPrices(p, pricing.convertPrice)
}

func recordProtocolImageUsage(ctx context.Context, input canvasGenerationInput, request protocol.GenerationRequest, result *protocol.Result) error {
	if input.Mode != "image" || result == nil {
		return nil
	}
	metadata, _ := ctx.Value(providerAnalyticsKey{}).(providerAnalyticsContext)
	if metadata.Service == nil || metadata.BillingOrderID == "" {
		return nil
	}
	order, err := metadata.Service.repo.BillingOrder(metadata.BillingOrderID)
	if err != nil {
		return err
	}
	if order.BillingMode != imagebilling.Mode && order.CostBillingMode != imagebilling.Mode {
		return nil
	}
	usage := &model.ImageBillingUsage{InputImages: int64(len(request.Images)), Source: "provider_and_request"}
	needsPixels := func(pricing *model.ImagePricing) bool {
		return pricing != nil && !(len(pricing.OutputTiers) == 1 && pricing.OutputTiers[0].MaxPixels == 0)
	}
	measurePixels := needsPixels(order.ImagePricing) || order.CostPricing.Configured && needsPixels(order.CostPricing.ImagePricing)
	if value, exists := result.Usage["input_images"]; exists {
		count, parseErr := strconv.ParseInt(fmt.Sprint(value), 10, 64)
		if parseErr != nil || count != usage.InputImages {
			return errors.New("上游输入图片用量与实际请求不一致，需核对费用")
		}
		usage.InputImages, usage.Source = count, "provider"
	}
	if value, exists := result.Usage["generated_images"]; exists {
		count, parseErr := strconv.ParseInt(fmt.Sprint(value), 10, 64)
		if parseErr != nil || count != int64(len(result.Images)) {
			return errors.New("上游输出图片用量与成功图片清单不一致，需核对费用")
		}
	}
	for index := range result.Images {
		reference := &result.Images[index]
		output := model.ImageOutputUsage{Index: index}
		if size, ok := reference.Metadata["size"].(string); ok {
			width, height, found := strings.Cut(strings.ToLower(strings.TrimSpace(size)), "x")
			var widthErr, heightErr error
			output.Width, widthErr = strconv.ParseInt(width, 10, 64)
			output.Height, heightErr = strconv.ParseInt(height, 10, 64)
			if !found || widthErr != nil || heightErr != nil {
				return errors.New("上游图片尺寸格式无效，需核对费用")
			}
		}
		if measurePixels && (output.Width == 0 || output.Height == 0) {
			data, mime, downloadErr := protocolMediaBytes(ctx, input.Config, *reference)
			if downloadErr != nil {
				return downloadErr
			}
			config, _, decodeErr := image.DecodeConfig(bytes.NewReader(data))
			if decodeErr != nil {
				return fmt.Errorf("读取图片计费尺寸失败：%w", decodeErr)
			}
			output.Width, output.Height = int64(config.Width), int64(config.Height)
			reference.DataURL, reference.URL = dataURL(mime, data), ""
			usage.Source = "provider_and_media"
		}
		usage.Outputs = append(usage.Outputs, output)
	}
	return metadata.Service.repo.RecordImageBillingUsage(order.ID, usage)
}

func parsePositiveImageCount(raw any) (int64, error) {
	switch v := raw.(type) {
	case int:
		if v < 1 || v > 128 {
			return 0, errors.New("invalid image count")
		}
		return int64(v), nil
	case int64:
		if v < 1 || v > 128 {
			return 0, errors.New("invalid image count")
		}
		return v, nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || v != math.Trunc(v) || v < 1 || v > 128 {
			return 0, errors.New("invalid image count")
		}
		return int64(v), nil
	case json.Number:
		return parsePositiveImageCount(v.String())
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return 1, nil
		}
		parsed, err := strconv.ParseInt(trimmed, 10, 64)
		if err != nil {
			f, fErr := strconv.ParseFloat(trimmed, 64)
			if fErr != nil || math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) {
				return 0, errors.New("invalid image count")
			}
			parsed = int64(f)
		}
		if parsed < 1 || parsed > 128 {
			return 0, errors.New("invalid image count")
		}
		return parsed, nil
	default:
		return parsePositiveImageCount(fmt.Sprint(raw))
	}
}

func multipartBoundaryForProxyBody(contentType string, body []byte) (string, bool, error) {
	if strings.TrimSpace(contentType) != "" {
		mediaType, params, err := mime.ParseMediaType(contentType)
		if err != nil {
			if strings.Contains(strings.ToLower(contentType), "multipart/") {
				return "", true, err
			}
			return "", false, nil
		}
		if strings.HasPrefix(mediaType, "multipart/") {
			boundary := strings.TrimSpace(params["boundary"])
			if boundary == "" {
				return "", true, errors.New("missing multipart boundary")
			}
			return boundary, true, nil
		}
		return "", false, nil
	}
	trimmed := bytes.TrimSpace(body)
	if bytes.HasPrefix(trimmed, []byte("--")) {
		if idx := bytes.IndexAny(trimmed, "\r\n"); idx > 2 {
			candidate := strings.TrimSpace(string(trimmed[2:idx]))
			if candidate != "" && !strings.HasSuffix(candidate, "--") {
				return candidate, true, nil
			}
		}
	}
	return "", false, nil
}

func imageProxyIntent(body []byte) (ModelRequestIntent, error) {
	return imageProxyIntentWithContentType("", body)
}

func imageProxyIntentWithContentType(contentType string, body []byte) (ModelRequestIntent, error) {
	boundary, isMultipart, err := multipartBoundaryForProxyBody(contentType, body)
	if err != nil {
		return ModelRequestIntent{}, err
	}
	if isMultipart {
		reader := multipart.NewReader(bytes.NewReader(body), boundary)
		partCount := 0
		inputs := 0
		masks := 0
		options := map[string]any{}
		var maxCount int64
		for {
			part, partErr := reader.NextPart()
			if errors.Is(partErr, io.EOF) {
				if partCount == 0 && len(bytes.TrimSpace(body)) > 0 {
					return ModelRequestIntent{}, errors.New("empty multipart body")
				}
				break
			}
			if partErr != nil {
				return ModelRequestIntent{}, partErr
			}
			partCount++
			name := strings.TrimSpace(part.FormName())
			switch {
			case name == "image" || name == "image[]" || strings.HasPrefix(name, "image["):
				inputs++
			case name == "mask":
				masks++
			case name == "n" || name == "count":
				raw, _ := io.ReadAll(io.LimitReader(part, 64))
				if val := strings.TrimSpace(string(raw)); val != "" {
					if n, parseErr := strconv.ParseInt(val, 10, 64); parseErr == nil && n > maxCount {
						maxCount = n
						options["count"] = val
					} else if _, has := options["count"]; !has {
						options["count"] = val
					}
				}
			case name == "size":
				raw, _ := io.ReadAll(io.LimitReader(part, 64))
				if val := strings.TrimSpace(string(raw)); val != "" {
					options["size"] = val
				}
			case name == "quality":
				raw, _ := io.ReadAll(io.LimitReader(part, 64))
				if val := strings.TrimSpace(string(raw)); val != "" {
					options["quality"] = val
				}
			case name == "resolution" || name == "imageResolution" || name == "image_resolution":
				raw, _ := io.ReadAll(io.LimitReader(part, 64))
				if val := strings.TrimSpace(string(raw)); val != "" {
					options["resolution"] = val
					options["imageResolution"] = val
				}
			case name == "aspect_ratio" || name == "aspectRatio":
				raw, _ := io.ReadAll(io.LimitReader(part, 64))
				if val := strings.TrimSpace(string(raw)); val != "" {
					options["aspectRatio"] = val
					options["aspect_ratio"] = val
				}
			}
			_ = part.Close()
		}
		if _, hasSize := options["size"]; !hasSize {
			if ratio, ok := options["aspectRatio"].(string); ok && ratio != "" {
				options["size"] = ratio
			}
		}
		inputMap := map[string]int{"image": inputs}
		if masks > 0 {
			inputMap["mask"] = masks
		}
		operation := "text_to_image"
		if inputs > 0 {
			operation = "image_to_image"
		}
		return ModelRequestIntent{Capability: "image", Operation: operation, Inputs: inputMap, Options: options}, nil
	}

	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return ModelRequestIntent{}, err
	}
	inputs := 0
	switch value := payload["image"].(type) {
	case string:
		if strings.TrimSpace(value) != "" {
			inputs = 1
		}
	case []any:
		inputs = len(value)
	}
	if inputs == 0 {
		if images, ok := payload["images"].([]any); ok {
			inputs = len(images)
		}
	}
	if contents, ok := payload["contents"].([]any); ok {
		for _, item := range contents {
			contentMap, _ := item.(map[string]any)
			parts, _ := contentMap["parts"].([]any)
			for _, part := range parts {
				partMap, _ := part.(map[string]any)
				if partMap == nil {
					continue
				}
				if partMap["inlineData"] != nil || partMap["inline_data"] != nil || partMap["fileData"] != nil || partMap["file_data"] != nil {
					inputs++
				}
			}
		}
	}
	masks := 0
	if mask, ok := payload["mask"].(string); ok && strings.TrimSpace(mask) != "" {
		masks = 1
	}
	options := map[string]any{}
	var maxCount int64
	for _, key := range []string{"n", "count", "candidateCount", "candidate_count"} {
		if value, ok := payload[key]; ok && value != nil {
			if n, err := strconv.ParseInt(strings.TrimSpace(fmt.Sprint(value)), 10, 64); err == nil && n > maxCount {
				maxCount = n
			} else if _, has := options["count"]; !has {
				options["count"] = value
			}
		}
	}
	if maxCount > 0 {
		options["count"] = maxCount
	}
	if value := strings.TrimSpace(stringValue(payload["size"])); value != "" {
		options["size"] = value
	}
	if value := strings.TrimSpace(stringValue(payload["quality"])); value != "" {
		options["quality"] = value
	}
	for _, key := range []string{"resolution", "imageResolution", "image_resolution"} {
		if value := strings.TrimSpace(stringValue(payload[key])); value != "" {
			options["resolution"] = value
			options["imageResolution"] = value
			break
		}
	}
	for _, key := range []string{"aspectRatio", "aspect_ratio"} {
		if value := strings.TrimSpace(stringValue(payload[key])); value != "" {
			options["aspectRatio"] = value
			options["aspect_ratio"] = value
			break
		}
	}
	for _, cfgKey := range []string{"generationConfig", "generation_config"} {
		genCfg, ok := payload[cfgKey].(map[string]any)
		if !ok {
			continue
		}
		for _, countKey := range []string{"candidateCount", "candidate_count"} {
			if value, ok := genCfg[countKey]; ok && value != nil {
				if n, err := strconv.ParseInt(strings.TrimSpace(fmt.Sprint(value)), 10, 64); err == nil && n > maxCount {
					maxCount = n
					options["count"] = maxCount
				} else if _, hasCount := options["count"]; !hasCount {
					options["count"] = value
				}
			}
		}
		for _, imgCfgKey := range []string{"imageConfig", "image_config"} {
			imgCfg, ok := genCfg[imgCfgKey].(map[string]any)
			if !ok {
				continue
			}
			for _, key := range []string{"imageSize", "image_size"} {
				if value := strings.TrimSpace(stringValue(imgCfg[key])); value != "" {
					if _, hasRes := options["resolution"]; !hasRes {
						options["resolution"] = value
						options["imageResolution"] = value
					}
					if _, hasQuality := options["quality"]; !hasQuality {
						options["quality"] = value
					}
					break
				}
			}
			for _, key := range []string{"aspectRatio", "aspect_ratio"} {
				if value := strings.TrimSpace(stringValue(imgCfg[key])); value != "" {
					if _, hasRatio := options["aspectRatio"]; !hasRatio {
						options["aspectRatio"] = value
						options["aspect_ratio"] = value
					}
					break
				}
			}
		}
	}
	if _, hasSize := options["size"]; !hasSize {
		if ratio, ok := options["aspectRatio"].(string); ok && ratio != "" {
			options["size"] = ratio
		}
	}
	options["layerDecomposition"] = payload["layer_decomposition"]
	if layerOptions, ok := payload["layer_decomposition_options"].(map[string]any); ok {
		if value, exists := layerOptions["max_images"]; exists {
			options["maxImages"] = value
		}
	}
	inputMap := map[string]int{"image": inputs}
	if masks > 0 {
		inputMap["mask"] = masks
	}
	operation := "text_to_image"
	if inputs > 0 {
		operation = "image_to_image"
	}
	return ModelRequestIntent{Capability: "image", Operation: operation, Inputs: inputMap, Options: options}, nil
}

func videoProxyIntentWithContentType(contentType string, body []byte, fallbackSeconds int64) (ModelRequestIntent, error) {
	options := map[string]any{}
	inputs := map[string]int{}
	if fallbackSeconds > 0 {
		options["videoSeconds"] = fallbackSeconds
	}
	if len(body) == 0 {
		return ModelRequestIntent{Capability: "video", Operation: "text_to_video", Inputs: inputs, Options: options}, nil
	}
	boundary, isMultipart, err := multipartBoundaryForProxyBody(contentType, body)
	if err != nil {
		return ModelRequestIntent{}, err
	}
	if isMultipart {
		reader := multipart.NewReader(bytes.NewReader(body), boundary)
		partCount := 0
		maxVideoSeconds := fallbackSeconds
		for {
			part, partErr := reader.NextPart()
			if errors.Is(partErr, io.EOF) {
				if partCount == 0 && len(bytes.TrimSpace(body)) > 0 {
					return ModelRequestIntent{}, errors.New("empty multipart body")
				}
				break
			}
			if partErr != nil {
				return ModelRequestIntent{}, partErr
			}
			partCount++
			name := strings.TrimSpace(part.FormName())
			switch name {
			case "image", "image[]", "input_reference", "first_frame_image", "last_frame_image", "first_frame", "last_frame":
				inputs["image"]++
			case "video", "video[]", "reference_video", "source_video":
				inputs["video"]++
			case "resolution", "vquality", "quality", "size":
				raw, _ := io.ReadAll(io.LimitReader(part, 64))
				if val := strings.TrimSpace(string(raw)); val != "" {
					if _, exists := options["vquality"]; !exists || name == "resolution" || name == "vquality" {
						options["vquality"] = val
					}
				}
			case "seconds", "duration":
				raw, _ := io.ReadAll(io.LimitReader(part, 32))
				if sec := parsePositiveProxySeconds(string(raw)); sec > maxVideoSeconds {
					maxVideoSeconds = sec
					options["videoSeconds"] = sec
				}
			case "generate_audio", "generateAudio", "with_audio", "withAudio", "audio":
				raw, _ := io.ReadAll(io.LimitReader(part, 32))
				if lower := strings.ToLower(strings.TrimSpace(string(raw))); lower == "true" || lower == "false" {
					if lower == "true" || options["videoGenerateAudio"] == nil {
						options["videoGenerateAudio"] = lower
					}
				}
			}
			_ = part.Close()
		}
	} else {
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			return ModelRequestIntent{}, err
		}
		countMedia := func(v any) int {
			switch typed := v.(type) {
			case string:
				if strings.TrimSpace(typed) != "" {
					return 1
				}
			case []any:
				return len(typed)
			}
			return 0
		}
		for _, key := range []string{"image", "image_url", "images", "input_reference", "first_frame_image", "last_frame_image", "first_frame", "last_frame", "reference_images"} {
			inputs["image"] += countMedia(payload[key])
		}
		for _, key := range []string{"video", "video_url", "reference_video", "reference_videos", "source_video"} {
			inputs["video"] += countMedia(payload[key])
		}
		if contentList, ok := payload["content"].([]any); ok {
			for _, item := range contentList {
				entry, _ := item.(map[string]any)
				kind := strings.ToLower(strings.TrimSpace(stringValue(entry["type"])))
				switch kind {
				case "image_url", "image":
					inputs["image"]++
				case "video_url", "video":
					inputs["video"]++
				}
			}
		}
		for _, key := range []string{"resolution", "vquality", "quality", "size"} {
			if val := strings.TrimSpace(stringValue(payload[key])); val != "" {
				options["vquality"] = val
				break
			}
		}
		var maxVideoSeconds int64
		for _, key := range []string{"seconds", "duration"} {
			if raw, exists := payload[key]; exists && raw != nil {
				if sec := parsePositiveProxySeconds(fmt.Sprint(raw)); sec > maxVideoSeconds {
					maxVideoSeconds = sec
				}
			}
		}
		if maxVideoSeconds > 0 {
			options["videoSeconds"] = maxVideoSeconds
		}
		for _, key := range []string{"generate_audio", "generateAudio", "with_audio", "withAudio", "audio"} {
			if raw, exists := payload[key]; exists && raw != nil {
				switch v := raw.(type) {
				case bool:
					if v || options["videoGenerateAudio"] == nil {
						options["videoGenerateAudio"] = strconv.FormatBool(v)
					}
				case string:
					if lower := strings.ToLower(strings.TrimSpace(v)); lower == "true" || lower == "false" {
						if lower == "true" || options["videoGenerateAudio"] == nil {
							options["videoGenerateAudio"] = lower
						}
					}
				}
			}
		}
	}
	operation := "text_to_video"
	if inputs["video"] > 0 {
		operation = "video_to_video"
	} else if inputs["image"] > 0 {
		operation = "image_to_video"
	}
	return ModelRequestIntent{Capability: "video", Operation: operation, Inputs: inputs, Options: options}, nil
}

func parsePositiveProxySeconds(raw string) int64 {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0
	}
	if v, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
		if v > 0 {
			return v
		}
		return 0
	}
	if f, err := strconv.ParseFloat(trimmed, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f > 0 && f <= 86400 {
		return int64(math.Ceil(f))
	}
	return 0
}

func (s *Service) RecordProxyImageBillingUsage(log model.ApiCallLog, responseBody []byte) error {
	if log.BillingOrderID == "" || log.Capability != "image" || log.Status != model.ApiCallStatusSucceeded {
		return nil
	}
	order, err := s.repo.BillingOrder(log.BillingOrderID)
	if err != nil {
		return err
	}
	if order.BillingMode != imagebilling.Mode && order.CostBillingMode != imagebilling.Mode {
		return nil
	}
	type proxyImagePayload struct {
		Data []struct {
			URL    string `json:"url"`
			Base64 string `json:"b64_json"`
			Size   string `json:"size"`
			Format string `json:"output_format"`
		} `json:"data"`
		Candidates []struct {
			Content struct {
				Parts []struct {
					Thought    bool `json:"thought"`
					InlineData *struct {
						MimeType string `json:"mimeType"`
						Data     string `json:"data"`
					} `json:"inlineData"`
					InlineDataSnake *struct {
						MimeType string `json:"mime_type"`
						Data     string `json:"data"`
					} `json:"inline_data"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
		Usage              map[string]any `json:"usage"`
		UsageMetadata      map[string]any `json:"usageMetadata"`
		UsageMetadataSnake map[string]any `json:"usage_metadata"`
	}
	var payloads []proxyImagePayload
	trimmedBody := bytes.TrimSpace(responseBody)
	if len(trimmedBody) == 0 {
		return errors.New("empty proxy image response")
	}
	switch {
	case trimmedBody[0] == '[':
		if err := json.Unmarshal(trimmedBody, &payloads); err != nil {
			return err
		}
	case bytes.Contains(trimmedBody, []byte("data:")) && trimmedBody[0] != '{':
		// 兼容 Gemini :streamGenerateContent SSE 响应流，逐帧提取最终图片与最新 usageMetadata。
		for _, rawLine := range bytes.Split(trimmedBody, []byte("\n")) {
			line := bytes.TrimSpace(rawLine)
			if !bytes.HasPrefix(line, []byte("data:")) {
				continue
			}
			chunk := bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:")))
			if len(chunk) == 0 || bytes.Equal(chunk, []byte("[DONE]")) {
				continue
			}
			var frame proxyImagePayload
			if err := json.Unmarshal(chunk, &frame); err != nil {
				return err
			}
			payloads = append(payloads, frame)
		}
		if len(payloads) == 0 {
			return errors.New("empty proxy image SSE response")
		}
	default:
		var single proxyImagePayload
		if err := json.Unmarshal(trimmedBody, &single); err != nil {
			return err
		}
		payloads = []proxyImagePayload{single}
	}
	var usage map[string]any
	result := &protocol.Result{}
	for _, payload := range payloads {
		if len(payload.Usage) > 0 {
			usage = payload.Usage
		} else if len(payload.UsageMetadata) > 0 {
			usage = payload.UsageMetadata
		} else if len(payload.UsageMetadataSnake) > 0 {
			usage = payload.UsageMetadataSnake
		}
		for _, item := range payload.Data {
			if item.URL == "" && item.Base64 == "" {
				continue
			}
			metadata := map[string]any{}
			if item.Size != "" {
				metadata["size"] = item.Size
			}
			inline := item.Base64
			if inline != "" && !strings.HasPrefix(inline, "data:") {
				format := "png"
				if item.Format == "jpeg" {
					format = "jpeg"
				}
				inline = "data:image/" + format + ";base64," + inline
			}
			result.Images = append(result.Images, protocol.MediaReference{URL: item.URL, DataURL: inline, Metadata: metadata})
		}
		for _, cand := range payload.Candidates {
			for _, part := range cand.Content.Parts {
				// 跳过 Gemini 思考过程中的中间 thought 图片，只对最终输出图片计费。
				if part.Thought {
					continue
				}
				var mimeType, rawData string
				if part.InlineData != nil && part.InlineData.Data != "" {
					mimeType, rawData = part.InlineData.MimeType, part.InlineData.Data
				} else if part.InlineDataSnake != nil && part.InlineDataSnake.Data != "" {
					mimeType, rawData = part.InlineDataSnake.MimeType, part.InlineDataSnake.Data
				}
				if rawData == "" {
					continue
				}
				mimeType = strings.TrimSpace(mimeType)
				if mimeType == "" {
					mimeType = "image/png"
				} else if !strings.HasPrefix(strings.ToLower(mimeType), "image/") {
					continue
				}
				inline := rawData
				if !strings.HasPrefix(inline, "data:") {
					inline = "data:" + mimeType + ";base64," + inline
				}
				result.Images = append(result.Images, protocol.MediaReference{DataURL: inline, Metadata: map[string]any{}})
			}
		}
	}
	result.Usage = usage
	var cfg providerConfig
	if order.ChannelID != "" {
		if ch, chErr := s.SystemChannel(order.ChannelID); chErr == nil && ch != nil {
			cfg.ChannelID = ch.ID
			cfg.BaseURL = ch.BaseURL
			cfg.APIKey = ch.APIKey
			cfg.SecretKey = ch.SecretKey
			if hdrs, hdrErr := ParseOutboundHeadersJSON(ch.HeadersJSON); hdrErr == nil {
				cfg.Headers = hdrs
			}
			if transport, tErr := s.channelMediaTransport(ch.ID); tErr == nil && transport != nil {
				cfg.mediaTransport = *transport
			}
		}
	}
	baseCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ctx := context.WithValue(baseCtx, providerAnalyticsKey{}, providerAnalyticsContext{Service: s, BillingOrderID: order.ID})
	return recordProtocolImageUsage(ctx, canvasGenerationInput{Mode: "image", Config: cfg}, protocol.GenerationRequest{Images: make([]protocol.MediaReference, order.ImageInputImages)}, result)
}
