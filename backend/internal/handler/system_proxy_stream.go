package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"yingce/backend/internal/service"

	"github.com/gin-gonic/gin"
)

var (
	errSystemProxyResponseTooLarge = errors.New("系统渠道流式响应超过配置上限")
	errSystemProxyDraining         = errors.New("服务正在重启，系统渠道事件流已结束")
)

func isSystemProxyEventStream(resp *http.Response) bool {
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	return err == nil && strings.EqualFold(mediaType, "text/event-stream")
}

func safeSystemProxyContentType(raw string, body []byte) string {
	mediaType, params, err := mime.ParseMediaType(raw)
	if err != nil {
		if len(body) > 0 && json.Valid(body) {
			return "application/json; charset=utf-8"
		}
		return "text/plain; charset=utf-8"
	}
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	if mt == "text/event-stream" ||
		mt == "application/json" ||
		strings.HasSuffix(mt, "+json") ||
		mt == "text/plain" ||
		mt == "application/octet-stream" ||
		mt == "application/pdf" ||
		strings.HasPrefix(mt, "video/") ||
		strings.HasPrefix(mt, "audio/") ||
		(strings.HasPrefix(mt, "image/") && !strings.Contains(mt, "svg") && !strings.Contains(mt, "html") && !strings.Contains(mt, "xml")) {
		if formatted := mime.FormatMediaType(mt, params); formatted != "" {
			return formatted
		}
		return mt
	}
	if len(body) > 0 && json.Valid(body) {
		return "application/json; charset=utf-8"
	}
	return "text/plain; charset=utf-8"
}

func isSafeSystemProxyBinaryType(mediaType string) bool {
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	if strings.Contains(mt, "svg") || strings.Contains(mt, "html") || strings.Contains(mt, "xml") {
		return false
	}
	return strings.HasPrefix(mt, "video/") || strings.HasPrefix(mt, "image/") || strings.HasPrefix(mt, "audio/") || mt == "application/octet-stream"
}

func copySystemProxyResponseHeaders(c *gin.Context, resp *http.Response) {
	if value := resp.Header.Get("Content-Type"); value != "" {
		c.Header("Content-Type", safeSystemProxyContentType(value, nil))
	}
	for _, key := range []string{"Cache-Control", "Content-Disposition"} {
		if value := resp.Header.Get(key); value != "" {
			c.Header(key, value)
		}
	}
	c.Header("X-Content-Type-Options", "nosniff")
}

func streamSystemProxyResponse(c *gin.Context, resp *http.Response, responseLimit int64) ([]byte, error) {
	return streamSystemProxyResponseWithService(c, nil, resp, responseLimit, true)
}

func streamSystemProxyResponseWithService(c *gin.Context, svc *service.Service, resp *http.Response, responseLimit int64, captureFullBody bool) ([]byte, error) {
	body, release, err := streamSystemProxyResponseWithBudget(c, svc, resp, responseLimit, captureFullBody, globalRelayMemoryBudget)
	if release != nil {
		release()
	}
	return body, err
}

func streamSystemProxyResponseWithBudget(c *gin.Context, svc *service.Service, resp *http.Response, responseLimit int64, captureFullBody bool, budget *relayMemoryBudget, secrets ...string) ([]byte, func(), error) {
	if budget == nil {
		budget = globalRelayMemoryBudget
	}
	if svc != nil && svc.IsDraining() {
		return nil, func() {}, errSystemProxyDraining
	}
	defer clearStreamWriteDeadline(c.Writer)
	copySystemProxyResponseHeaders(c, resp)
	// 同时通知镜像内和可能存在的外层 Nginx，不得重新缓冲模型事件流。
	c.Header("Cache-Control", "no-cache, no-store, no-transform")
	c.Header("X-Accel-Buffering", "no")
	c.Status(resp.StatusCode)
	c.Writer.WriteHeaderNow()
	c.Writer.Flush()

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

	var captured bytes.Buffer
	var collector *service.SSEAuditCollector
	if !captureFullBody {
		collector = service.NewSSEAuditCollector()
	}
	var reserved int64
	release := func() {
		if reserved > 0 {
			budget.release(reserved)
			reserved = 0
		}
	}
	auditResult := func() []byte {
		if collector != nil {
			return collector.AuditBody()
		}
		return captured.Bytes()
	}
	redactor := newRelayMultiStreamRedactor(secrets)
	buffer := make([]byte, 32<<10)
	remaining := responseLimit
	for {
		if svc != nil && svc.IsDraining() {
			release()
			return auditResult(), func() {}, errSystemProxyDraining
		}
		readLimit := int64(len(buffer))
		if remaining < readLimit {
			readLimit = remaining + 1
		}
		if readLimit < 1 {
			readLimit = 1
		}
		read, readErr := resp.Body.Read(buffer[:int(readLimit)])
		if read > 0 {
			if int64(read) > remaining {
				release()
				return auditResult(), func() {}, errSystemProxyResponseTooLarge
			}
			chunk := redactor.Push(buffer[:read], false)
			if len(chunk) > 0 {
				if collector != nil {
					collector.Feed(chunk)
				} else {
					nextLen := int64(captured.Len() + len(chunk))
					if nextLen > relayLargeBufferThresholdBytes && nextLen > reserved {
						step := nextLen - reserved
						if step < relayReserveStepBytes {
							step = relayReserveStepBytes
						}
						if responseLimit >= 0 && reserved+step > responseLimit {
							step = responseLimit - reserved
						}
						if step > 0 {
							if !budget.reserve(step) {
								release()
								return nil, func() {}, errRelayMemoryBudgetExhausted
							}
							reserved += step
						}
					}
					_, _ = captured.Write(chunk)
				}
				setStreamWriteDeadline(c.Writer, defaultStreamWriteTimeout)
				if _, writeErr := c.Writer.Write(chunk); writeErr != nil {
					release()
					return auditResult(), func() {}, writeErr
				}
				c.Writer.Flush()
			}
			remaining -= int64(read)
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				if tail := redactor.Push(nil, true); len(tail) > 0 {
					if collector != nil {
						collector.Feed(tail)
					} else {
						_, _ = captured.Write(tail)
					}
					setStreamWriteDeadline(c.Writer, defaultStreamWriteTimeout)
					if _, writeErr := c.Writer.Write(tail); writeErr != nil {
						release()
						return auditResult(), func() {}, writeErr
					}
					c.Writer.Flush()
				}
				if collector == nil {
					actual := int64(captured.Len())
					if actual <= relayLargeBufferThresholdBytes {
						release()
					} else if reserved > actual {
						budget.release(reserved - actual)
						reserved = actual
					}
				}
				return auditResult(), release, nil
			}
			release()
			if svc != nil && svc.IsDraining() {
				return auditResult(), func() {}, errSystemProxyDraining
			}
			return auditResult(), func() {}, readErr
		}
	}
}

func streamSystemProxyBinaryWithService(c *gin.Context, svc *service.Service, resp *http.Response, responseLimit int64) error {
	if svc != nil && svc.IsDraining() {
		return errSystemProxyDraining
	}
	defer clearStreamWriteDeadline(c.Writer)
	copySystemProxyResponseHeaders(c, resp)
	c.Header("X-Accel-Buffering", "no")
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

	buffer := make([]byte, 32<<10)
	remaining := responseLimit
	for {
		if svc != nil && svc.IsDraining() {
			return errSystemProxyDraining
		}
		readLimit := int64(len(buffer))
		if remaining < readLimit {
			readLimit = remaining + 1
		}
		if readLimit < 1 {
			readLimit = 1
		}
		read, readErr := resp.Body.Read(buffer[:int(readLimit)])
		if read > 0 {
			if int64(read) > remaining {
				return errSystemProxyResponseTooLarge
			}
			setStreamWriteDeadline(c.Writer, defaultStreamWriteTimeout)
			if _, writeErr := c.Writer.Write(buffer[:read]); writeErr != nil {
				return writeErr
			}
			remaining -= int64(read)
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			if svc != nil && svc.IsDraining() {
				return errSystemProxyDraining
			}
			return readErr
		}
	}
}
