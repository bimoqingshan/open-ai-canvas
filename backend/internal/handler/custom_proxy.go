package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"yingce/backend/internal/service"

	"github.com/gin-gonic/gin"
)

const maxCustomRelayErrorResponseBytes int64 = 64 << 10

var customRelayClient = service.CustomRelayHTTPClient

func RegisterCustomRelayRoutes(r *gin.RouterGroup, svc *service.Service) {
	r.Any("/ai/custom", func(c *gin.Context) {
		user, err := currentUser(c, svc)
		if err != nil {
			failService(c, err)
			return
		}
		if err := svc.RequireFeature(service.FeatureCustomChannels); err != nil {
			failService(c, err)
			return
		}
		policy, available := loadRuntimePolicy(c, svc)
		if !available || !enforceRateLimit(c, "custom-relay:"+user.ID, policy.Request.CustomRelayPerMinute, time.Minute) {
			return
		}
		ttl := time.Duration(policy.Request.CustomRelayTimeoutMinutes+1) * time.Minute
		release, acquired, err := svc.AcquireCustomRelaySlot(c.Request.Context(), user.ID, policy.Request.CustomRelayConcurrency, ttl)
		if err != nil {
			fail(c, http.StatusServiceUnavailable, errors.New("自定义渠道并发协调服务不可用"))
			return
		}
		if !acquired {
			fail(c, http.StatusTooManyRequests, errors.New("自定义渠道并发请求过多，请等待已有请求完成"))
			return
		}
		defer release()
		proxyCustomRelayRequestWithService(c, policy.Request, svc)
	})
}

func proxyCustomRelayRequest(c *gin.Context, policy service.RuntimeRequestPolicy) {
	proxyCustomRelayRequestWithService(c, policy, nil)
}

func proxyCustomRelayRequestWithService(c *gin.Context, policy service.RuntimeRequestPolicy, svc *service.Service) {
	target, err := service.ValidateCustomRelayURL(c.GetHeader("X-Canvas-Upstream-URL"))
	if err != nil {
		failService(c, err)
		return
	}
	apiFormat := strings.ToLower(strings.TrimSpace(c.GetHeader("X-Canvas-Upstream-Format")))
	if apiFormat == "" {
		apiFormat = "openai"
	}
	if err := authorizeCustomRelay(c.Request.Method, target, apiFormat, c.GetHeader("Content-Type")); err != nil {
		fail(c, http.StatusForbidden, err)
		return
	}
	apiKey, err := customRelayAPIKey(c.GetHeader("Authorization"))
	if err != nil {
		fail(c, http.StatusUnauthorized, err)
		return
	}
	headers, err := service.DecodeRelayOutboundHeaders(c.GetHeader(service.CustomRelayHeadersHeader))
	if err != nil {
		failService(c, err)
		return
	}
	requestLimit := policy.CustomRelayRequestMB << 20
	if c.Request.ContentLength > requestLimit {
		fail(c, http.StatusRequestEntityTooLarge, errors.New("自定义渠道请求超过配置上限"))
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, requestLimit)
	body, releaseReqBody, err := readRelayPayloadWithBudget(c.Request.Body, c.Request.ContentLength, requestLimit, nil)
	if err != nil {
		if errors.Is(err, errRelayMemoryBudgetExhausted) {
			fail(c, http.StatusServiceUnavailable, errors.New("中继服务内存繁忙，请稍后重试"))
			return
		}
		var maxBytesError *http.MaxBytesError
		if errors.Is(err, errRelayPayloadTooLarge) || errors.As(err, &maxBytesError) {
			fail(c, http.StatusRequestEntityTooLarge, errors.New("自定义渠道请求超过配置上限"))
			return
		}
		fail(c, http.StatusBadRequest, errors.New("读取自定义渠道请求失败"))
		return
	}
	defer releaseReqBody()
	if c.Request.Method == http.MethodGet && len(body) != 0 {
		fail(c, http.StatusBadRequest, errors.New("模型列表请求不允许携带请求体"))
		return
	}
	upstreamReq, err := http.NewRequestWithContext(c.Request.Context(), c.Request.Method, target.String(), bytes.NewReader(body))
	if err != nil {
		fail(c, http.StatusBadRequest, errors.New("构造自定义渠道请求失败"))
		return
	}
	if contentType := c.GetHeader("Content-Type"); contentType != "" {
		upstreamReq.Header.Set("Content-Type", contentType)
	}
	if strings.Contains(strings.ToLower(c.GetHeader("Accept")), "text/event-stream") {
		upstreamReq.Header.Set("Accept", "text/event-stream")
	} else {
		upstreamReq.Header.Set("Accept", "application/json")
	}
	service.ApplyOutboundHeaders(upstreamReq, headers)
	service.ApplyDefaultOutboundHeaders(upstreamReq)
	if apiFormat == "gemini" {
		upstreamReq.Header.Set("x-goog-api-key", apiKey)
		if strings.HasSuffix(target.Path, "/v1beta/interactions") {
			upstreamReq.Header.Set("Api-Revision", "2026-05-20")
		}
	} else if apiFormat == "claude" {
		upstreamReq.Header.Set("x-api-key", apiKey)
		upstreamReq.Header.Set("anthropic-version", "2023-06-01")
	} else {
		upstreamReq.Header.Set("Authorization", "Bearer "+apiKey)
	}

	resp, err := customRelayClient(time.Duration(policy.CustomRelayTimeoutMinutes) * time.Minute).Do(upstreamReq)
	if err != nil {
		fail(c, http.StatusBadGateway, errors.New(userFacingRelayError(svc, errors.New("自定义渠道上游连接失败"))))
		return
	}
	defer resp.Body.Close()
	allowBinary := customVideoContentPath.MatchString(target.EscapedPath()) || strings.HasSuffix(target.Path, "/audio/speech")
	writeCustomRelayResponse(c, svc, resp, apiKey, policy.CustomRelayResponseMB<<20, allowBinary)
}

func writeCustomRelayResponse(c *gin.Context, svc *service.Service, resp *http.Response, apiKey string, responseLimit int64, allowBinary bool) {
	c.Header("Cache-Control", "no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		writeCustomRelayError(c, svc, resp, apiKey, mediaType)
		return
	}
	if mediaType == "text/event-stream" {
		if svc != nil && svc.IsDraining() {
			fail(c, http.StatusServiceUnavailable, errors.New("服务正在重启，请稍后重试"))
			return
		}
		defer clearStreamWriteDeadline(c.Writer)
		c.Header("Content-Type", "text/event-stream; charset=utf-8")
		c.Header("X-Accel-Buffering", "no")
		c.Status(resp.StatusCode)
		setStreamWriteDeadline(c.Writer, defaultStreamWriteTimeout)
		c.Writer.WriteHeaderNow()
		if svc != nil {
			done := make(chan struct{})
			drainCh := svc.DrainSignal()
			go func() {
				select {
				case <-done:
				case <-drainCh:
					_ = resp.Body.Close()
				}
			}()
			defer close(done)
		}
		copyCustomRelayStream(c, resp.Body, apiKey, responseLimit)
		return
	}
	if allowBinary && (strings.HasPrefix(mediaType, "video/") || strings.HasPrefix(mediaType, "audio/") || mediaType == "application/octet-stream") {
		if resp.ContentLength > responseLimit {
			fail(c, http.StatusBadGateway, errors.New(userFacingRelayError(svc, errors.New("自定义渠道上游返回了过大的媒体文件"))))
			return
		}
		defer clearStreamWriteDeadline(c.Writer)
		c.Header("Content-Type", mediaType)
		c.Status(resp.StatusCode)
		if svc != nil {
			done := make(chan struct{})
			drainCh := svc.DrainSignal()
			go func() {
				select {
				case <-done:
				case <-drainCh:
					_ = resp.Body.Close()
				}
			}()
			defer close(done)
		}
		written, copyErr := io.Copy(relayResponseWriter{c.Writer}, io.LimitReader(resp.Body, responseLimit))
		if copyErr != nil {
			panic(http.ErrAbortHandler)
		}
		if written == responseLimit {
			var extra [1]byte
			if n, probeErr := resp.Body.Read(extra[:]); n > 0 || (probeErr != nil && !errors.Is(probeErr, io.EOF)) {
				panic(http.ErrAbortHandler)
			}
		}
		return
	}
	if mediaType != "application/json" && !strings.HasSuffix(mediaType, "+json") {
		fail(c, http.StatusBadGateway, errors.New(userFacingRelayError(svc, errors.New("自定义渠道上游返回了不支持的内容类型"))))
		return
	}
	limit := responseLimit
	body, releaseRespBody, err := readRelayPayloadWithBudget(resp.Body, resp.ContentLength, limit, nil)
	if err != nil {
		if errors.Is(err, errRelayMemoryBudgetExhausted) {
			fail(c, http.StatusServiceUnavailable, errors.New("中继服务内存繁忙，请稍后重试"))
			return
		}
		fail(c, http.StatusBadGateway, errors.New(userFacingRelayError(svc, errors.New("自定义渠道上游返回无效或过大的 JSON"))))
		return
	}
	defer releaseRespBody()
	if !json.Valid(body) {
		fail(c, http.StatusBadGateway, errors.New(userFacingRelayError(svc, errors.New("自定义渠道上游返回无效或过大的 JSON"))))
		return
	}
	body = redactRelaySecret(body, apiKey)
	c.Data(resp.StatusCode, "application/json; charset=utf-8", body)
}

func writeCustomRelayError(c *gin.Context, svc *service.Service, resp *http.Response, apiKey string, mediaType string) {
	body, err := readLimitedRelayBody(resp.Body, maxCustomRelayErrorResponseBytes)
	if err != nil {
		fail(c, http.StatusBadGateway, errors.New(userFacingRelayError(svc, errors.New("自定义渠道上游请求失败"))))
		return
	}
	body = redactRelaySecret(body, apiKey)
	rawMessage := strings.TrimSpace(string(body))
	if intercepted := interceptedRelayText(svc, rawMessage); intercepted != rawMessage {
		fail(c, resp.StatusCode, errors.New(intercepted))
		return
	}
	if (mediaType == "application/json" || strings.HasSuffix(mediaType, "+json")) && json.Valid(body) {
		c.Data(resp.StatusCode, "application/json; charset=utf-8", body)
		return
	}
	snippet := strings.TrimSpace(string(body))
	if len(snippet) > 200 {
		snippet = snippet[:200] + "..."
	}
	fail(c, resp.StatusCode, errors.New(userFacingRelayError(svc, fmt.Errorf("自定义渠道上游请求失败（%s）%s", resp.Status, snippet))))
}

func userFacingRelayError(svc *service.Service, err error) string {
	if svc == nil {
		return err.Error()
	}
	return svc.UserFacingErrorMessage(err)
}

func interceptedRelayText(svc *service.Service, raw string) string {
	if svc == nil {
		return raw
	}
	return svc.InterceptResponseText(raw)
}

type relayResponseWriter struct{ w http.ResponseWriter }

func (t relayResponseWriter) Write(p []byte) (int, error) {
	setStreamWriteDeadline(t.w, defaultStreamWriteTimeout)
	return t.w.Write(p)
}

func copyCustomRelayStream(c *gin.Context, source io.Reader, apiKey string, maxBytes int64) {
	defer clearStreamWriteDeadline(c.Writer)
	writer := relayResponseWriter{c.Writer}
	redactor := newRelayStreamRedactor(apiKey)
	buffer := make([]byte, 32<<10)
	var written int64
	var upstreamErr error
	for written < maxBytes {
		chunkCap := len(buffer)
		if remaining := maxBytes - written; int64(chunkCap) > remaining {
			chunkCap = int(remaining)
		}
		read, err := source.Read(buffer[:chunkCap])
		if read > 0 {
			chunk := redactor.Push(buffer[:read], false)
			if len(chunk) > 0 {
				if _, writeErr := writer.Write(chunk); writeErr != nil {
					return
				}
				c.Writer.Flush()
			}
			written += int64(read)
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				upstreamErr = err
			}
			break
		}
	}
	if upstreamErr != nil {
		panic(http.ErrAbortHandler)
	}
	if written == maxBytes {
		var extra [1]byte
		if n, probeErr := source.Read(extra[:]); n > 0 || (probeErr != nil && !errors.Is(probeErr, io.EOF)) {
			panic(http.ErrAbortHandler)
		}
	}
	if tail := redactor.Push(nil, true); len(tail) > 0 {
		if _, writeErr := writer.Write(tail); writeErr != nil {
			return
		}
		c.Writer.Flush()
	}
}

func readLimitedRelayBody(body io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("response body is too large")
	}
	return data, nil
}

func customRelayAPIKey(value string) (string, error) {
	scheme, apiKey, found := strings.Cut(strings.TrimSpace(value), " ")
	apiKey = strings.TrimSpace(apiKey)
	if !found || !strings.EqualFold(scheme, "Bearer") || apiKey == "" || len(apiKey) > 512 || strings.ContainsAny(apiKey, "\r\n") {
		return "", errors.New("自定义渠道 API Key 无效")
	}
	return apiKey, nil
}

func redactRelaySecret(body []byte, apiKey string) []byte {
	return redactRelaySecrets(body, []string{apiKey})
}

func normalizeRelaySecrets(secrets []string) [][]byte {
	if len(secrets) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(secrets))
	out := make([][]byte, 0, len(secrets))
	for _, raw := range secrets {
		s := strings.TrimSpace(raw)
		if len(s) < 6 {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, []byte(s))
	}
	// Replace longer secrets before shorter substrings (e.g. "Bearer tok" before "tok").
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && len(out[j]) > len(out[j-1]); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func redactRelaySecrets(body []byte, secrets []string) []byte {
	items := normalizeRelaySecrets(secrets)
	if len(items) == 0 || len(body) == 0 {
		return body
	}
	redacted := body
	for _, secret := range items {
		redacted = bytes.ReplaceAll(redacted, secret, []byte("[REDACTED]"))
	}
	return redacted
}

type relayStreamRedactor struct {
	secrets [][]byte
	pending []byte
}

func newRelayStreamRedactor(secret string) *relayStreamRedactor {
	if strings.TrimSpace(secret) == "" {
		return &relayStreamRedactor{}
	}
	return &relayStreamRedactor{secrets: [][]byte{[]byte(secret)}}
}

func newRelayMultiStreamRedactor(secrets []string) *relayStreamRedactor {
	return &relayStreamRedactor{secrets: normalizeRelaySecrets(secrets)}
}

func (r *relayStreamRedactor) Push(chunk []byte, final bool) []byte {
	r.pending = append(r.pending, chunk...)
	if len(r.secrets) == 0 {
		result := append([]byte(nil), r.pending...)
		r.pending = r.pending[:0]
		return result
	}
	for _, secret := range r.secrets {
		r.pending = bytes.ReplaceAll(r.pending, secret, []byte("[REDACTED]"))
	}
	if final {
		result := append([]byte(nil), r.pending...)
		r.pending = r.pending[:0]
		return result
	}
	keep := 0
	for _, secret := range r.secrets {
		if k := relaySecretPrefixSuffixLength(r.pending, secret); k > keep {
			keep = k
		}
	}
	cut := len(r.pending) - keep
	result := append([]byte(nil), r.pending[:cut]...)
	r.pending = append(r.pending[:0], r.pending[cut:]...)
	return result
}

func relaySecretPrefixSuffixLength(data []byte, secret []byte) int {
	limit := len(secret) - 1
	if len(data) < limit {
		limit = len(data)
	}
	for length := limit; length > 0; length-- {
		if bytes.Equal(data[len(data)-length:], secret[:length]) {
			return length
		}
	}
	return 0
}
