package app

// Provider 出站 HTTP、multipart 与媒体字节读取。

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/sync/semaphore"
	"io"
	"log"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"yingce/backend/internal/model"
	"yingce/backend/internal/platform"
)

func postGeminiJSON(ctx context.Context, config providerConfig, path string, body interface{}, target interface{}) error {
	data, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("序列化上游请求失败：%w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, geminiVeoURL(config.BaseURL, path), bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("x-goog-api-key", config.APIKey)
	req.Header.Set("Content-Type", "application/json")
	ApplyOutboundHeaders(req, config.Headers)
	return doJSON(req, target)
}

func deleteGeminiCachedContent(ctx context.Context, config providerConfig, resourceName string) error {
	if err := validateGeminiCachedContentName(resourceName); err != nil {
		return err
	}
	suffix := strings.TrimPrefix(strings.TrimSpace(resourceName), "cachedContents/")
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, geminiVeoURL(config.BaseURL, "/cachedContents/"+suffix), nil)
	if err != nil {
		return err
	}
	req.Header.Set("x-goog-api-key", config.APIKey)
	ApplyOutboundHeaders(req, config.Headers)
	_, _, err = doBinary(req)
	if err == nil {
		return nil
	}
	var httpErr providerHTTPError
	if errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusNotFound {
		return nil
	}
	return err
}

func getGeminiJSON(ctx context.Context, config providerConfig, path string, target interface{}) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, geminiVeoURL(config.BaseURL, path), nil)
	if err != nil {
		return err
	}
	req.Header.Set("x-goog-api-key", config.APIKey)
	ApplyOutboundHeaders(req, config.Headers)
	return doJSON(req, target)
}

func getGeminiBinary(ctx context.Context, config providerConfig, rawURL string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("x-goog-api-key", config.APIKey)
	ApplyOutboundHeaders(req, config.Headers)
	return doBinary(req)
}

func geminiVeoURL(baseURL string, path string) string {
	return apiURLWithDefaultPrefix(baseURL, path, "/v1beta")
}

func postStreamingBinary(ctx context.Context, config providerConfig, path string, body interface{}, onChunk func(string, []byte) error) ([]byte, string, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, "", fmt.Errorf("序列化上游请求失败：%w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL(config.BaseURL, path), bytes.NewReader(data))
	if err != nil {
		return nil, "", err
	}
	applyProviderAuth(req, config)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	ApplyOutboundHeaders(req, config.Headers)
	return doBinaryWithConsumer(req, onChunk)
}

func postJSON(ctx context.Context, config providerConfig, path string, body interface{}, target interface{}) error {
	data, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("序列化上游请求失败：%w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL(config.BaseURL, path), bytes.NewReader(data))
	if err != nil {
		return err
	}
	applyProviderAuth(req, config)
	req.Header.Set("Content-Type", "application/json")
	ApplyOutboundHeaders(req, config.Headers)
	return doJSON(req, target)
}

func applyProviderAuth(req *http.Request, config providerConfig) {
	if config.APIFormat == "claude" {
		req.Header.Set("x-api-key", config.APIKey)
		req.Header.Set("anthropic-version", "2023-06-01")
		return
	}
	if config.APIFormat == "gemini" {
		req.Header.Set("x-goog-api-key", config.APIKey)
		return
	}
	req.Header.Set("Authorization", "Bearer "+config.APIKey)
}

func postForm(ctx context.Context, config providerConfig, path string, contentType string, body io.Reader, target interface{}) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL(config.BaseURL, path), body)
	if err != nil {
		return err
	}
	if sized, ok := body.(interface{ Size() int64 }); ok {
		if n := sized.Size(); n >= 0 {
			req.ContentLength = n
		}
	}
	req.Header.Set("Authorization", "Bearer "+config.APIKey)
	req.Header.Set("Content-Type", contentType)
	ApplyOutboundHeaders(req, config.Headers)
	return doJSON(req, target)
}

func getJSON(ctx context.Context, config providerConfig, path string, target interface{}) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL(config.BaseURL, path), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+config.APIKey)
	ApplyOutboundHeaders(req, config.Headers)
	return doJSON(req, target)
}

func postBinary(ctx context.Context, config providerConfig, path string, body interface{}) ([]byte, string, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, "", fmt.Errorf("序列化上游请求失败：%w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL(config.BaseURL, path), bytes.NewReader(data))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Authorization", "Bearer "+config.APIKey)
	req.Header.Set("Content-Type", "application/json")
	ApplyOutboundHeaders(req, config.Headers)
	return doBinary(req)
}

func getBinary(ctx context.Context, config providerConfig, path string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL(config.BaseURL, path), nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Authorization", "Bearer "+config.APIKey)
	ApplyOutboundHeaders(req, config.Headers)
	return doBinary(req)
}

func getExternalBinary(ctx context.Context, rawURL string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", err
	}
	return doBinary(req)
}

// getUserMediaBinary 专用于抓取用户侧提供的公开参考媒体 URL：
// 剥离渠道代理与渠道 ID，强制执行严格的 ValidateUserMediaURL 与 UserMediaHTTPClient 边界，
// 绝不附带任何系统渠道 API Key 或管理员请求头。
func getUserMediaBinary(ctx context.Context, rawURL string) ([]byte, string, error) {
	userCtx := withStrictUserRelay(withProviderRequestKind(ctx, "download"))
	userCtx = context.WithValue(userCtx, providerProxyURLKey{}, "")
	if metadata, ok := userCtx.Value(providerAnalyticsKey{}).(providerAnalyticsContext); ok {
		metadata.ChannelID = ""
		metadata.ProxyURL = ""
		metadata.RequestKind = "download"
		userCtx = context.WithValue(userCtx, providerAnalyticsKey{}, metadata)
	}
	return getExternalBinary(userCtx, rawURL)
}

func getProviderExternalBinary(ctx context.Context, config providerConfig, rawURL string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", err
	}
	if sameProviderOrigin(config.BaseURL, rawURL) {
		applyProviderAuth(req, config)
		ApplyOutboundHeaders(req, config.Headers)
	}
	return doBinary(req)
}

func getBinaryToFile(ctx context.Context, config providerConfig, path string) (string, int64, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL(config.BaseURL, path), nil)
	if err != nil {
		return "", 0, "", err
	}
	req.Header.Set("Authorization", "Bearer "+config.APIKey)
	ApplyOutboundHeaders(req, config.Headers)
	return doBinaryToTempFile(req)
}

func getExternalBinaryToFile(ctx context.Context, rawURL string) (string, int64, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", 0, "", err
	}
	return doBinaryToTempFile(req)
}

func getProviderExternalBinaryToFile(ctx context.Context, config providerConfig, rawURL string) (string, int64, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", 0, "", err
	}
	if sameProviderOrigin(config.BaseURL, rawURL) {
		applyProviderAuth(req, config)
		ApplyOutboundHeaders(req, config.Headers)
	}
	return doBinaryToTempFile(req)
}

func sameProviderOrigin(baseURL string, rawURL string) bool {
	base, baseErr := url.Parse(strings.TrimSpace(baseURL))
	target, targetErr := url.Parse(strings.TrimSpace(rawURL))
	if baseErr != nil || targetErr != nil || base.Scheme == "" || base.Host == "" || target.Scheme == "" || target.Host == "" {
		return false
	}
	return strings.EqualFold(base.Scheme, target.Scheme) && strings.EqualFold(base.Host, target.Host)
}

type strictUserRelayKey struct{}

func withStrictUserRelay(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, strictUserRelayKey{}, true)
}

func strictUserRelayFromContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	strict, _ := ctx.Value(strictUserRelayKey{}).(bool)
	return strict
}

func providerRequestClient(timeout time.Duration, proxyURL, requestKind string, strictUserRelay bool) *http.Client {
	if strictUserRelay && strings.TrimSpace(proxyURL) == "" {
		if requestKind == "download" {
			client := UserMediaHTTPClient(timeout)
			validateRedirect := client.CheckRedirect
			client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
				if next.URL.Scheme != "https" {
					return errors.New("结果下载仅允许 HTTPS 重定向")
				}
				if !sameProviderOrigin(via[0].URL.String(), next.URL.String()) {
					next.Header = make(http.Header)
					ApplyDefaultOutboundHeaders(next)
				}
				return validateRedirect(next, via)
			}
			return client
		}
		return CustomRelayHTTPClient(timeout)
	}
	client := OutboundHTTPClientWithProxy(timeout, proxyURL)
	validateRedirect := client.CheckRedirect
	if requestKind == "download" && validateRedirect != nil {
		client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
			if next.URL.Scheme != "https" {
				return errors.New("结果下载仅允许 HTTPS 重定向")
			}
			if !sameProviderOrigin(via[0].URL.String(), next.URL.String()) {
				next.Header = make(http.Header)
				ApplyDefaultOutboundHeaders(next)
			}
			return validateRedirect(next, via)
		}
	}
	return client
}

func doJSON(req *http.Request, target interface{}) error {
	data, mimeType, err := doBinary(req)
	if err != nil {
		return err
	}
	if !strings.Contains(mimeType, "json") && !json.Valid(data) {
		return providerResponseDecodeError{Err: fmt.Errorf("接口返回非 JSON 内容：%s", mimeType)}
	}
	if err := json.Unmarshal(data, target); err != nil {
		return providerResponseDecodeError{Err: err}
	}
	if payload, ok := target.(*imageResponse); ok {
		if payload.Error != nil && payload.Error.Message != "" {
			return errors.New(providerPayloadErrorMessage(payload.Error.Message))
		}
		if payload.Code != nil && *payload.Code != 0 {
			return errors.New(providerPayloadErrorMessage(payload.Msg))
		}
	}
	if payload, ok := target.(*map[string]interface{}); ok {
		if _, rawMessage, failed := providerPayloadBusinessFailure(*payload); failed {
			return providerPayloadError{raw: rawMessage, message: providerPayloadErrorMessage(rawMessage)}
		}
		if errValue, ok := (*payload)["error"].(map[string]interface{}); ok && stringField(errValue, "message") != "" {
			rawMessage := stringField(errValue, "message")
			return providerPayloadError{raw: rawMessage, message: providerPayloadErrorMessage(rawMessage)}
		}
	}
	return nil
}

type providerProxyURLKey struct{}

func doBinary(req *http.Request) ([]byte, string, error) {
	return doBinaryWithConsumer(req, nil)
}

// doBinaryWithConsumer 是 Provider 出站响应的统一安全边界。JSON、SSE 和媒体下载最终都在这里执行
// 渠道并发/熔断、SSRF、超时、响应大小、HTTP 状态和审计检查；onChunk 仅观察已读取的流片段，
// 不会绕过完整响应的大小上限或错误判定。
func providerRequestTimeoutForContext(ctx context.Context, requestKind string) time.Duration {
	requestTimeout := providerHTTPTimeout
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining > 0 {
			requestTimeout = remaining
		}
	}
	switch requestKind {
	case "poll", "cancel-query", "receipt", "cancel":
		return min(requestTimeout, 60*time.Second)
	case "create":
		return min(requestTimeout, 15*time.Minute)
	default:
		return requestTimeout
	}
}

// 仅限制需要完整解码的响应和内联参考图。大文件下载走 doBinaryToTempFile。
const providerBufferedResponseLimit int64 = 64 << 20
const providerBufferBudgetMax int64 = 256 << 20
const providerSSEAuditBudget int64 = 2 << 20
const providerChunkedInitialReserve int64 = 256 << 10
const providerChunkedReserveStep int64 = 1 << 20
const providerChunkedAcquireTimeout = 2 * time.Second

var providerBufferBudget = semaphore.NewWeighted(providerBufferBudgetMax)

func doBinaryWithConsumer(req *http.Request, onChunk func(string, []byte) error) ([]byte, string, error) {
	startedAt := time.Now()
	var release func()
	var coordinator *platform.Coordinator
	var runtimeService *Service
	requestKind := providerRequestKindFromContext(req.Context())
	requestTimeout := providerRequestTimeoutForContext(req.Context(), requestKind)
	cacheManagementRequest := requestKind == "cache-create" || requestKind == "cache-delete"
	responseLimit := maxProviderResponseBytes
	channelID := ""
	channelProxyURL, _ := req.Context().Value(providerProxyURLKey{}).(string)
	if metadata, ok := req.Context().Value(providerAnalyticsKey{}).(providerAnalyticsContext); ok && metadata.Service != nil {
		runtimeService = metadata.Service
		coordinator = metadata.Service.coordinator
		channelID = metadata.ChannelID
		channelProxyURL = metadata.ProxyURL
		policy, err := metadata.Service.RuntimePolicy()
		if err != nil {
			err = fmt.Errorf("读取生成资源限制失败：%w", err)
			recordProviderRequest(req, startedAt, 0, nil, err)
			return nil, "", err
		}
		responseLimit = megabytes(policy.Resource.GeneratedFileMB)
		if !cacheManagementRequest && coordinator != nil {
			open, err := coordinator.CircuitOpen(req.Context(), channelID)
			if err != nil {
				err = fmt.Errorf("读取渠道熔断状态失败：%w", err)
				recordProviderRequest(req, startedAt, 0, nil, err)
				return nil, "", err
			}
			if open {
				err = providerCircuitOpenError{}
				recordProviderRequest(req, startedAt, 0, nil, err)
				return nil, "", err
			}
			slotID := channelID
			if slotID == "" {
				slotID = "custom:" + strings.ToLower(req.URL.Host)
			}
			var concurrencyLimit int
			release, concurrencyLimit, err = metadata.Service.AcquireChannelSlot(req.Context(), channelID, slotID, requestTimeout+time.Minute)
			metadata.ConcurrencyLimit = concurrencyLimit
			req = req.WithContext(context.WithValue(req.Context(), providerAnalyticsKey{}, metadata))
			if err != nil {
				recordProviderRequest(req, startedAt, 0, nil, err)
				return nil, "", err
			}
		}
		if release != nil {
			defer release()
		}
	}
	strictUserRelay := strictUserRelayFromContext(req.Context())
	if meta, hasAnalytics := req.Context().Value(providerAnalyticsKey{}).(providerAnalyticsContext); hasAnalytics && meta.Service != nil && channelID == "" && strings.TrimSpace(channelProxyURL) == "" {
		strictUserRelay = true
	}
	if strictUserRelay && strings.TrimSpace(channelProxyURL) == "" {
		if requestKind == "download" {
			if _, err := ValidateUserMediaURL(req.URL.String()); err != nil {
				recordProviderRequest(req, startedAt, 0, nil, err)
				return nil, "", err
			}
		} else if _, err := ValidateCustomRelayURL(req.URL.String()); err != nil {
			recordProviderRequest(req, startedAt, 0, nil, err)
			return nil, "", err
		}
	} else if _, err := ValidateOutboundURLWithProxy(req.URL.String(), channelProxyURL); err != nil {
		recordProviderRequest(req, startedAt, 0, nil, err)
		return nil, "", err
	}
	ApplyDefaultOutboundHeaders(req)
	client := providerRequestClient(requestTimeout, channelProxyURL, requestKind, strictUserRelay)
	resp, err := client.Do(req)
	if err != nil {
		err = providerConnectionError(err)
		if runtimeService != nil && !cacheManagementRequest && !errors.Is(err, context.Canceled) {
			cbCtx, cbCancel := context.WithTimeout(context.WithoutCancel(req.Context()), platform.CoordinationTimeout)
			_ = runtimeService.RecordChannelResult(cbCtx, channelID, true)
			cbCancel()
		}
		recordProviderRequest(req, startedAt, 0, nil, err)
		return nil, "", err
	}
	defer resp.Body.Close()
	if delay, ok := req.Context().Value(providerRetryAfterKey{}).(*time.Duration); ok {
		*delay = parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
	}
	if resp.ContentLength > responseLimit {
		err = fmt.Errorf("上游响应超过 %s 限制", formatStorageLimit(responseLimit))
		recordProviderRequest(req, startedAt, resp.StatusCode, nil, err)
		return nil, "", err
	}
	mimeType := resp.Header.Get("Content-Type")
	isEventStream := strings.Contains(strings.ToLower(mimeType), "event-stream")
	var sseCollector *SSEAuditCollector
	if onChunk != nil && isEventStream && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		sseCollector = NewSSEAuditCollector()
	}
	var budgetReserved int64
	var budgetMax int64
	responseLimit = min(responseLimit, providerBufferedResponseLimit)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errLimit := min(responseLimit, int64(256<<10))
		errBudget := min(2*errLimit, providerBufferBudgetMax)
		var data []byte
		if errBudget > 0 {
			if acqErr := providerBufferBudget.Acquire(req.Context(), errBudget); acqErr == nil {
				data, _ = io.ReadAll(io.LimitReader(resp.Body, errLimit))
				providerBufferBudget.Release(errBudget)
			}
		} else {
			data, _ = io.ReadAll(io.LimitReader(resp.Body, errLimit))
		}
		if runtimeService != nil && !cacheManagementRequest {
			cbCtx, cbCancel := context.WithTimeout(context.WithoutCancel(req.Context()), platform.CoordinationTimeout)
			_ = runtimeService.RecordChannelResult(cbCtx, channelID, resp.StatusCode >= 500)
			cbCancel()
		}
		httpErr := providerHTTPError{StatusCode: resp.StatusCode, Status: resp.Status, Body: string(data), RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())}
		recordProviderRequest(req, startedAt, resp.StatusCode, data, httpErr)
		return nil, "", httpErr
	}
	if sseCollector == nil {
		if resp.ContentLength > 0 && resp.ContentLength <= responseLimit {
			responseLimit = resp.ContentLength
		}
		budgetMax = min(2*responseLimit, providerBufferBudgetMax)
	} else {
		// SSE 流正文逐块交给 onChunk 消费，sseCollector 只保留有界审计帧，按常数级预算占位。
		budgetMax = min(responseLimit, providerSSEAuditBudget)
	}
	if resp.ContentLength > responseLimit {
		err = fmt.Errorf("上游响应超过内存解码上限 %s", formatStorageLimit(responseLimit))
		recordProviderRequest(req, startedAt, resp.StatusCode, nil, err)
		return nil, "", err
	}
	initialBudget := budgetMax
	if sseCollector == nil && resp.ContentLength <= 0 && initialBudget > providerChunkedInitialReserve {
		// 分块 JSON/控制响应常为数百字节至数 KB；按小额起留并随实际读取扩容，避免把全局并发锁死在 2 个。
		initialBudget = providerChunkedInitialReserve
	}
	if initialBudget > 0 {
		if err := providerBufferBudget.Acquire(req.Context(), initialBudget); err != nil {
			recordProviderRequest(req, startedAt, resp.StatusCode, nil, err)
			return nil, "", err
		}
		budgetReserved = initialBudget
		defer func() {
			if budgetReserved > 0 {
				providerBufferBudget.Release(budgetReserved)
			}
		}()
	}
	var buffered bytes.Buffer
	var totalBytes int64
	var streamErr error
	reader := io.LimitReader(resp.Body, responseLimit+1)
	chunk := make([]byte, 32<<10)
	auditBody := func() []byte {
		if sseCollector != nil {
			return sseCollector.AuditBody()
		}
		return buffered.Bytes()
	}
	for {
		readCount, readErr := reader.Read(chunk)
		if readCount > 0 {
			totalBytes += int64(readCount)
			if totalBytes > responseLimit {
				err = fmt.Errorf("上游响应超过 %s 限制", formatStorageLimit(responseLimit))
				recordProviderRequest(req, startedAt, resp.StatusCode, auditBody(), err)
				return nil, "", err
			}
			// 流式 SSE 且由 onChunk 实时消费时增量提取首帧、尾帧和 usage 元信息帧，
			// 避免长流堆积内存或因头部 4 MiB 截断丢失末尾计费用量。
			if sseCollector != nil {
				sseCollector.Feed(chunk[:readCount])
			} else {
				needed := min(2*(int64(buffered.Len())+int64(readCount)), budgetMax)
				if needed > budgetReserved {
					add := min(max(needed-budgetReserved, providerChunkedReserveStep), budgetMax-budgetReserved)
					if !providerBufferBudget.TryAcquire(add) {
						growCtx, cancelGrow := context.WithTimeout(req.Context(), providerChunkedAcquireTimeout)
						acquireErr := providerBufferBudget.Acquire(growCtx, add)
						cancelGrow()
						if acquireErr != nil {
							if errors.Is(acquireErr, context.DeadlineExceeded) && req.Context().Err() == nil {
								acquireErr = errors.New("上游响应缓冲繁忙，请稍后重试")
							}
							recordProviderRequest(req, startedAt, resp.StatusCode, auditBody(), acquireErr)
							return nil, "", acquireErr
						}
					}
					budgetReserved += add
				}
				_, _ = buffered.Write(chunk[:readCount])
			}
			if onChunk != nil && streamErr == nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
				streamErr = onChunk(mimeType, chunk[:readCount])
				if streamErr != nil {
					break
				}
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			readErr = providerConnectionError(readErr)
			if runtimeService != nil && !cacheManagementRequest && !errors.Is(readErr, context.Canceled) {
				cbCtx, cbCancel := context.WithTimeout(context.WithoutCancel(req.Context()), platform.CoordinationTimeout)
				_ = runtimeService.RecordChannelResult(cbCtx, channelID, true)
				cbCancel()
			}
			recordProviderRequest(req, startedAt, resp.StatusCode, auditBody(), readErr)
			return nil, "", readErr
		}
	}
	data := buffered.Bytes()
	if totalBytes > responseLimit {
		err = fmt.Errorf("上游响应超过 %s 限制", formatStorageLimit(responseLimit))
		recordProviderRequest(req, startedAt, resp.StatusCode, nil, err)
		return nil, "", err
	}
	if streamErr != nil {
		// Keep the real HTTP status and the final usage frame in the audit log.
		recordProviderRequest(req, startedAt, resp.StatusCode, auditBody(), streamErr)
		return nil, "", streamErr
	}
	recordProviderRequest(req, startedAt, resp.StatusCode, auditBody(), nil)
	if runtimeService != nil && !cacheManagementRequest {
		_ = runtimeService.RecordChannelResult(req.Context(), channelID, false)
	}
	return data, mimeType, nil
}

// doBinaryToTempFile enforces the same outbound security, concurrency, circuit
// breaker, size limit and audit boundaries as doBinaryWithConsumer, while
// streaming large binary responses (e.g. generated videos) straight to a temp
// file on disk to avoid multi-hundred-MB heap buffering and Base64 spikes.
func doBinaryToTempFile(req *http.Request) (string, int64, string, error) {
	startedAt := time.Now()
	var release func()
	var coordinator *platform.Coordinator
	var runtimeService *Service
	requestKind := providerRequestKindFromContext(req.Context())
	requestTimeout := providerRequestTimeoutForContext(req.Context(), requestKind)
	cacheManagementRequest := requestKind == "cache-create" || requestKind == "cache-delete"
	responseLimit := maxProviderResponseBytes
	channelID := ""
	channelProxyURL, _ := req.Context().Value(providerProxyURLKey{}).(string)
	if metadata, ok := req.Context().Value(providerAnalyticsKey{}).(providerAnalyticsContext); ok && metadata.Service != nil {
		runtimeService = metadata.Service
		coordinator = metadata.Service.coordinator
		channelID = metadata.ChannelID
		channelProxyURL = metadata.ProxyURL
		policy, err := metadata.Service.RuntimePolicy()
		if err != nil {
			err = fmt.Errorf("读取生成资源限制失败：%w", err)
			recordProviderRequest(req, startedAt, 0, nil, err)
			return "", 0, "", err
		}
		responseLimit = megabytes(policy.Resource.GeneratedFileMB)
		if !cacheManagementRequest && coordinator != nil {
			open, err := coordinator.CircuitOpen(req.Context(), channelID)
			if err != nil {
				err = fmt.Errorf("读取渠道熔断状态失败：%w", err)
				recordProviderRequest(req, startedAt, 0, nil, err)
				return "", 0, "", err
			}
			if open {
				err = providerCircuitOpenError{}
				recordProviderRequest(req, startedAt, 0, nil, err)
				return "", 0, "", err
			}
			slotID := channelID
			if slotID == "" {
				slotID = "custom:" + strings.ToLower(req.URL.Host)
			}
			var concurrencyLimit int
			release, concurrencyLimit, err = metadata.Service.AcquireChannelSlot(req.Context(), channelID, slotID, requestTimeout+time.Minute)
			metadata.ConcurrencyLimit = concurrencyLimit
			req = req.WithContext(context.WithValue(req.Context(), providerAnalyticsKey{}, metadata))
			if err != nil {
				recordProviderRequest(req, startedAt, 0, nil, err)
				return "", 0, "", err
			}
		}
		if release != nil {
			defer release()
		}
	}
	strictUserRelay := strictUserRelayFromContext(req.Context())
	if meta, hasAnalytics := req.Context().Value(providerAnalyticsKey{}).(providerAnalyticsContext); hasAnalytics && meta.Service != nil && channelID == "" && strings.TrimSpace(channelProxyURL) == "" {
		strictUserRelay = true
	}
	if strictUserRelay && strings.TrimSpace(channelProxyURL) == "" {
		if requestKind == "download" {
			if _, err := ValidateUserMediaURL(req.URL.String()); err != nil {
				recordProviderRequest(req, startedAt, 0, nil, err)
				return "", 0, "", err
			}
		} else if _, err := ValidateCustomRelayURL(req.URL.String()); err != nil {
			recordProviderRequest(req, startedAt, 0, nil, err)
			return "", 0, "", err
		}
	} else if _, err := ValidateOutboundURLWithProxy(req.URL.String(), channelProxyURL); err != nil {
		recordProviderRequest(req, startedAt, 0, nil, err)
		return "", 0, "", err
	}
	ApplyDefaultOutboundHeaders(req)
	client := providerRequestClient(requestTimeout, channelProxyURL, requestKind, strictUserRelay)
	resp, err := client.Do(req)
	if err != nil {
		err = providerConnectionError(err)
		if runtimeService != nil && !cacheManagementRequest && !errors.Is(err, context.Canceled) {
			cbCtx, cbCancel := context.WithTimeout(context.WithoutCancel(req.Context()), platform.CoordinationTimeout)
			_ = runtimeService.RecordChannelResult(cbCtx, channelID, true)
			cbCancel()
		}
		recordProviderRequest(req, startedAt, 0, nil, err)
		return "", 0, "", err
	}
	defer resp.Body.Close()
	if delay, ok := req.Context().Value(providerRetryAfterKey{}).(*time.Duration); ok {
		*delay = parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
	}
	if resp.ContentLength > responseLimit {
		err = fmt.Errorf("上游响应超过 %s 限制", formatStorageLimit(responseLimit))
		recordProviderRequest(req, startedAt, resp.StatusCode, nil, err)
		return "", 0, "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, min(responseLimit, 256<<10)))
		if runtimeService != nil && !cacheManagementRequest {
			_ = runtimeService.RecordChannelResult(req.Context(), channelID, resp.StatusCode >= 500)
		}
		httpErr := providerHTTPError{StatusCode: resp.StatusCode, Status: resp.Status, Body: string(errBody), RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())}
		recordProviderRequest(req, startedAt, resp.StatusCode, errBody, httpErr)
		return "", 0, "", httpErr
	}
	var tmpFile *os.File
	var stageRes *mediaStagingReservation
	if runtimeService != nil && strings.TrimSpace(runtimeService.dataDir) != "" {
		budget := runtimeService.mediaStagingLimitBytes()
		reserve := resp.ContentLength
		if reserve <= 0 {
			reserve = min(responseLimit, mediaStagingChunkedInitialReserve)
		}
		var stageErr error
		tmpFile, stageRes, stageErr = createMediaStagingTempInDirWithReservation(runtimeService.mediaStagingDir(), "provider-media-*", reserve, budget)
		if stageErr != nil {
			err = stageErr
			recordProviderRequest(req, startedAt, resp.StatusCode, nil, err)
			return "", 0, "", err
		}
	} else {
		var stageErr error
		tmpFile, stageErr = os.CreateTemp("", "provider-media-*")
		if stageErr != nil {
			err = stageErr
			recordProviderRequest(req, startedAt, resp.StatusCode, nil, err)
			return "", 0, "", err
		}
	}
	tempPath := tmpFile.Name()
	var written int64
	cleanupTemp := true
	defer func() {
		_ = tmpFile.Close()
		if cleanupTemp {
			stageRes.release()
			_ = os.Remove(tempPath)
		} else {
			stageRes.handoffToBaseline(written)
		}
	}()
	var dst io.Writer = tmpFile
	if stageRes != nil {
		dst = &budgetedStagingWriter{file: tmpFile, res: stageRes}
	}
	var copyErr error
	written, copyErr = io.Copy(dst, io.LimitReader(resp.Body, responseLimit+1))
	if copyErr != nil {
		copyErr = providerConnectionError(copyErr)
		if runtimeService != nil && !cacheManagementRequest && !errors.Is(copyErr, context.Canceled) {
			cbCtx, cbCancel := context.WithTimeout(context.WithoutCancel(req.Context()), platform.CoordinationTimeout)
			_ = runtimeService.RecordChannelResult(cbCtx, channelID, true)
			cbCancel()
		}
		recordProviderRequest(req, startedAt, resp.StatusCode, nil, copyErr)
		return "", 0, "", copyErr
	}
	if written > responseLimit {
		err = fmt.Errorf("上游响应超过 %s 限制", formatStorageLimit(responseLimit))
		recordProviderRequest(req, startedAt, resp.StatusCode, nil, err)
		return "", 0, "", err
	}
	head := make([]byte, min(written, 512))
	if len(head) > 0 {
		if _, seekErr := tmpFile.Seek(0, io.SeekStart); seekErr == nil {
			_, _ = io.ReadFull(tmpFile, head)
		}
	}
	if err := tmpFile.Close(); err != nil {
		recordProviderRequest(req, startedAt, resp.StatusCode, nil, err)
		return "", 0, "", err
	}
	mimeType := normalizedMediaMimeType(resp.Header.Get("Content-Type"), head)
	recordProviderRequest(req, startedAt, resp.StatusCode, nil, nil)
	if runtimeService != nil && !cacheManagementRequest {
		_ = runtimeService.RecordChannelResult(req.Context(), channelID, false)
	}
	cleanupTemp = false
	return tempPath, written, mimeType, nil
}

type providerRetryAfterKey struct{}

func withProviderRetryAfter(ctx context.Context, delay *time.Duration) context.Context {
	return context.WithValue(ctx, providerRetryAfterKey{}, delay)
}

func providerRequestKindFromContext(ctx context.Context) string {
	metadata, _ := ctx.Value(providerAnalyticsKey{}).(providerAnalyticsContext)
	return strings.TrimSpace(metadata.RequestKind)
}

func providerConnectionError(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("模型服务连接提前关闭，未收到完整结果；请先核对中转站任务和扣费记录，再决定是否重试：%w", err)
	}
	return err
}

const maxParsedRetryAfter = 10 * time.Minute

func parseRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	var delay time.Duration
	if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
		delay = time.Duration(seconds) * time.Second
	} else if at, err := http.ParseTime(value); err == nil && at.After(now) {
		delay = at.Sub(now)
	}
	if delay > maxParsedRetryAfter {
		return maxParsedRetryAfter
	}
	return delay
}

func providerPollingDeadline(ctx context.Context) time.Time {
	if deadline, ok := ctx.Deadline(); ok {
		return deadline
	}
	return time.Now().Add(videoPollTimeout)
}

func recordProviderRequest(req *http.Request, startedAt time.Time, statusCode int, responseBody []byte, requestErr error) {
	metadata, ok := req.Context().Value(providerAnalyticsKey{}).(providerAnalyticsContext)
	if !ok || metadata.Service == nil {
		return
	}
	status := model.ApiCallStatusSucceeded
	errorCode := ""
	requestKind := providerRequestKind(req.Method, req.URL.Path)
	if metadata.RequestKind != "" {
		requestKind = metadata.RequestKind
	}
	// 二进制媒体下载不进入 JSON/SSE 业务错误检测与用量日志解析，避免几十/上百 MB 媒体引发 CPU/内存抖动。
	logResponseBody := responseBody
	if requestKind == "download" || len(logResponseBody) > maxProviderPayloadDecodeBytes || looksLikeBinaryMediaPayload(logResponseBody) {
		logResponseBody = nil
	}
	errorText := ""
	if requestErr != nil || statusCode < 200 || statusCode >= 300 {
		status = model.ApiCallStatusFailed
		errorCode, errorText = providerRequestErrorDetails(requestErr)
	} else if metadata.VoiceCreation != nil && (requestKind == "create" || requestKind == "upload") {
		if _, err := metadata.VoiceCreation.DecodeResponse(responseBody); err != nil {
			status, errorCode, errorText = model.ApiCallStatusFailed, "voice_response", err.Error()
		}
	} else if businessCode, businessMessage, failed := providerResponseBusinessFailure(logResponseBody); failed {
		status = model.ApiCallStatusFailed
		errorCode = businessCode
		errorText = businessMessage
	}
	if status == model.ApiCallStatusSucceeded && (requestKind == "create" || requestKind == "poll") && (metadata.Capability == "image" || metadata.Capability == "video") {
		metadata.Service.syncProviderTaskProgress(metadata.TaskID, logResponseBody)
	}
	apiFormat := "openai"
	if req.Header.Get("x-goog-api-key") != "" {
		apiFormat = "gemini"
	}
	callLog := model.ApiCallLog{
		APICallProtocol: metadata.Protocol,
		UserID:          metadata.UserID, TraceID: metadata.TraceID, RequestID: metadata.RequestID, ChannelID: metadata.ChannelID, TaskID: metadata.TaskID, BillingOrderID: metadata.BillingOrderID,
		Source: "backend-task", Capability: metadata.Capability, Operation: metadata.Operation,
		RequestKind: requestKind, Billable: providerRequestIsBillable(req.Method, requestKind),
		APIFormat: apiFormat, Method: req.Method, Path: req.URL.Path, Model: metadata.Model,
		Status: status, StatusCode: statusCode, DurationMs: time.Since(startedAt).Milliseconds(),
		ErrorCode: errorCode, Error: errorText, ConcurrencyLimit: metadata.ConcurrencyLimit, UpstreamURL: req.URL.Scheme + "://" + req.URL.Host + req.URL.Path,
		ProviderRequestID: metadata.ProviderRequestID, RequestContentType: req.Header.Get("Content-Type"),
	}
	if !metadata.PrivateVoice {
		callLog.RequestBody = requestPayloadForLog(req)
		callLog.ResponseBody = SanitizeAPICallPayload(logResponseBody, "")
	}
	if requestKind == "create" && !metadata.PrivateVoice {
		callLog.GenerationContentJSON = metadata.GenerationContentJSON
	}
	channelSlotFailure := false
	if code, message := ChannelSlotFailureDetails(requestErr); code != "" {
		channelSlotFailure = true
		callLog.ErrorCode = code
		callLog.Error = message
	}
	if requestKind == "create" && metadata.Capability == "video" {
		callLog.VideoSeconds = metadata.VideoSeconds
		if callLog.VideoSeconds <= 0 {
			if strings.Contains(strings.ToLower(metadata.Model), "seedance") || strings.Contains(req.URL.Path, "/contents/generations/tasks") {
				callLog.VideoSeconds = 5
			} else {
				callLog.VideoSeconds = 6
			}
		}
	}
	metadata.Service.EnrichAPICallLog(&callLog, logResponseBody)
	if metadata.ProtocolReceipt != nil && (requestKind == "create" || requestKind == "poll") {
		if requestKind == "create" {
			callLog.ProviderRequestID = ""
		}
		if requestErr == nil && statusCode >= 200 && statusCode < 300 {
			if receipt, err := metadata.ProtocolReceipt.decode(responseBody); err == nil {
				callLog.ProviderStatus = firstNonEmpty(callLog.ProviderStatus, string(receipt.Status))
				if requestKind == "create" {
					callLog.ProviderRequestID = receipt.TaskID
				}
			}
		}
	}
	callLog.Error = withUserVisibleLogError(requestErr, callLog.Error)
	if metadata.PrivateVoice && status == model.ApiCallStatusFailed {
		callLog.Error = "私有音色请求失败"
	}
	if err := metadata.Service.logAPICallWithLeaseOwner(callLog, metadata.LeaseOwner); err != nil {
		if !channelSlotFailure && metadata.Billing != nil {
			if uncertainErr := metadata.Billing.MarkBillingUncertain(metadata.BillingOrderID, "上游调用日志写入失败，费用状态待核对"); uncertainErr != nil {
				// 这里无法把日志落库错误返回给已完成的 HTTP 请求，只能把计费边界失败写入进程日志，交给待核对审计继续处理。
				log.Printf("provider billing uncertainty update failed: task_id=%s billing_order_id=%s error=%v", metadata.TaskID, metadata.BillingOrderID, uncertainErr)
			}
		}
	}
}

func providerRequestIsBillable(method, requestKind string) bool {
	if method != http.MethodPost {
		return false
	}
	switch requestKind {
	case "cancel", "cache-create", "cache-delete", "upload":
		return false
	default:
		return true
	}
}

func providerRequestErrorDetails(err error) (string, string) {
	if err == nil {
		return "", ""
	}
	if errors.Is(err, context.Canceled) {
		return "request_cancelled", "任务取消，中断上游请求"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "upstream_timeout", "等待上游响应超时"
	}
	return "", safeProviderLogError(err)
}

// withUserVisibleLogError 把画布上实际展示的失败原因写进请求日志，同时保留原始诊断。
// 语音合成权限/音色不匹配和网络异常都会被前端改写成固定中文；只存上游原文时，后台按用户看到的文案检索不到。
func withUserVisibleLogError(requestErr error, stored string) string {
	stored = strings.TrimSpace(stored)
	visible := userVisibleFailureLabel(requestErr, stored)
	if visible == "" || strings.Contains(stored, visible) {
		return truncateRunes(stored, 2_000)
	}
	if stored == "" {
		return visible
	}
	return truncateRunes(visible+" "+stored, 2_000)
}

func userVisibleFailureLabel(requestErr error, stored string) string {
	texts := make([]string, 0, 3)
	if requestErr != nil {
		texts = append(texts, taskFailureMessage(requestErr), requestErr.Error())
	}
	if stored != "" {
		texts = append(texts, stored)
	}
	network, unavailable := false, false
	for _, text := range texts {
		if speechResourceDeniedUserMessage(text) != "" {
			return volcengineSpeechResourceDeniedMessage
		}
		switch userFacingTaskError(text) {
		case taskErrorNetworkMessage:
			network = true
		case taskErrorUnavailableMessage:
			unavailable = true
		}
	}
	if network {
		return taskErrorNetworkMessage
	}
	if unavailable {
		return taskErrorUnavailableMessage
	}
	return ""
}

// RedactURLError 脱敏 *url.Error 中的查询参数，防止 Query 鉴权渠道的 API Key 明文落盘到错误日志。
func RedactURLError(err error) string {
	if err == nil {
		return ""
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr != nil {
		cleaned := *urlErr
		if parsed, parseErr := url.Parse(urlErr.URL); parseErr == nil && parsed.RawQuery != "" {
			parsed.RawQuery = "REDACTED"
			cleaned.URL = parsed.String()
		}
		return truncateRunes(cleaned.Error(), 500)
	}
	return truncateRunes(err.Error(), 500)
}

func safeProviderLogError(err error) string {
	var httpErr providerHTTPError
	if errors.As(err, &httpErr) {
		return fmt.Sprintf("上游 HTTP %d", httpErr.StatusCode)
	}
	return RedactURLError(err)
}

func providerRequestKind(method string, path string) string {
	if method == http.MethodGet {
		if strings.HasSuffix(strings.TrimRight(path, "/"), "/content") || strings.Contains(path, "/download") {
			return "download"
		}
		return "poll"
	}
	if strings.Contains(path, "repair") {
		return "repair"
	}
	return "create"
}

func apiURL(baseURL string, path string) string {
	return apiURLWithDefaultPrefix(baseURL, path, "/v1")
}

// ChannelAPIURL 是 Provider 请求拼接 URL 的唯一公共入口。
// 渠道地址可配置为 host、host/、host/v1 或 host/v1/；调用方应传协议路径，避免重复硬编码版本前缀。
func ChannelAPIURL(baseURL string, path string) string {
	return apiURL(baseURL, path)
}

// ChannelAPIURLForProtocol 把协议默认版本收敛在传输边界：Gemini 默认 v1beta，
// OpenAI 兼容协议默认 v1；baseURL 或 path 中显式出现的版本始终优先。
func ChannelAPIURLForProtocol(baseURL string, path string, interfaceType model.ChannelInterfaceType) string {
	if interfaceType == model.ChannelInterfaceAgnesVideo && strings.HasPrefix(strings.TrimSpace(path), "/agnesapi") {
		base, err := url.Parse(strings.TrimSpace(baseURL))
		requestPath, pathErr := url.Parse(strings.TrimSpace(path))
		if err == nil && pathErr == nil && base.Scheme != "" && base.Host != "" && strings.HasPrefix(requestPath.Path, "/") {
			base.Path = requestPath.Path
			base.RawPath = requestPath.RawPath
			base.RawQuery = requestPath.RawQuery
			base.Fragment = ""
			return base.String()
		}
	}
	defaultPrefix := "/v1"
	if interfaceType == model.ChannelInterfaceGeminiVeo || interfaceType == model.ChannelInterfaceGeminiImage {
		defaultPrefix = "/v1beta"
	}
	return apiURLWithDefaultPrefix(baseURL, path, defaultPrefix)
}

var channelAPIPrefixes = []string{"/api/plan/v3", "/api/v3", "/api/v1", "/v1beta", "/v1", "/v2", "/v3"}

func apiURLWithDefaultPrefix(baseURL string, path string, defaultPrefix string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	requestPath := strings.TrimSpace(path)
	if requestPath == "" {
		return base
	}
	if !strings.HasPrefix(requestPath, "/") {
		requestPath = "/" + requestPath
	}

	requestPrefix := requestAPIPathPrefix(requestPath)
	basePrefix := baseAPIPathPrefix(base)
	if requestPrefix != "" {
		if basePrefix == requestPrefix {
			return base + strings.TrimPrefix(requestPath, requestPrefix)
		}
		// 请求路径显式版本优先于 baseURL 残留版本，例如 base=/v1、path=/v2/... 时必须切到 /v2。
		return strings.TrimSuffix(base, basePrefix) + requestPath
	}
	if basePrefix != "" {
		return base + requestPath
	}
	return base + defaultPrefix + requestPath
}

func requestAPIPathPrefix(value string) string {
	lower := strings.ToLower(value)
	for _, prefix := range channelAPIPrefixes {
		if lower == prefix || strings.HasPrefix(lower, prefix+"/") || strings.HasPrefix(lower, prefix+"?") || strings.HasPrefix(lower, prefix+"#") {
			return prefix
		}
	}
	return ""
}

func baseAPIPathPrefix(value string) string {
	lower := strings.ToLower(strings.TrimRight(value, "/"))
	for _, prefix := range channelAPIPrefixes {
		if lower == prefix || strings.HasSuffix(lower, prefix) {
			return prefix
		}
	}
	return ""
}

func writeField(writer *multipart.Writer, key string, value string) {
	_ = writer.WriteField(key, value)
}

func writeMediaPart(writer *multipart.Writer, field string, media providerMedia) error {
	raw, mimeType, err := mediaBytes(media)
	if err != nil {
		return err
	}
	filename := providerMediaFilename(media, mimeType)
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": field, "filename": filename}))
	header.Set("Content-Type", mimeType)
	part, err := writer.CreatePart(header)
	if err != nil {
		return err
	}
	_, err = part.Write(raw)
	return err
}

func providerMediaFilename(media providerMedia, mimeType string) string {
	base := strings.TrimSpace(media.ID)
	if base == "" {
		base = "reference"
	}
	var builder strings.Builder
	for _, char := range base {
		if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9') || char == '-' || char == '_' {
			builder.WriteRune(char)
			if builder.Len() >= 64 {
				break
			}
		}
	}
	base = builder.String()
	if base == "" {
		base = "reference"
	}
	extensions, _ := mime.ExtensionsByType(strings.TrimSpace(strings.Split(mimeType, ";")[0]))
	extension := ".bin"
	if len(extensions) > 0 {
		extension = extensions[0]
	}
	return "reference-" + base + extension
}

func mediaBytes(media providerMedia) ([]byte, string, error) {
	value := media.DataURL
	if value == "" {
		value = media.URL
	}
	if !strings.HasPrefix(value, "data:") {
		return nil, "", errors.New("后端任务队列需要 data URL 形式的本地参考素材")
	}
	header, encoded, ok := strings.Cut(value, ",")
	if !ok {
		return nil, "", errors.New("data URL 格式错误")
	}
	mimeType := strings.TrimPrefix(strings.Split(strings.TrimPrefix(header, "data:"), ";")[0], " ")
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, "", err
	}
	return raw, normalizedMediaMimeType(defaultString(mimeType, media.Type), raw), nil
}
