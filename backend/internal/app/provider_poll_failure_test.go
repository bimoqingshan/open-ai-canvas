package app

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"yingce/backend/internal/model"
)

func TestProviderPollFailureFiltersUpstreamDetails(t *testing.T) {
	allowLoopbackProviderTest(t)
	// 网关可用成功信封包裹失败终态，通用 HTTP 错误处理不会替轮询器过滤 data 内的故障。
	for _, tc := range []struct {
		name, mode, response, want string
	}{
		{"jimeng-sensitive", "image", `{"code":50401,"message":"tenant balance exhausted","request_id":"req-1"}`, "即梦接口返回错误 50401：未知错误（request_id: req-1）"},
		{"jimeng-normal", "image", `{"code":50402,"message":"尺寸不支持，详见 https://example.test/help"}`, "即梦接口返回错误 50402：尺寸不支持，详见 [链接已隐藏]"},
		{"seedance-sensitive", "video", `{"data":{"status":"failed","error":{"code":"Denied","message":"quota exhausted"}}}`, "Seedance 视频生成失败"},
		{"seedance-normal", "video", `{"data":{"status":"failed","error":{"code":"InvalidSize","message":"video size is invalid"}}}`, "InvalidSize：video size is invalid"},
		{"seedance-code-only", "video", `{"data":{"status":"failed","error":{"code":"SensitiveContentDetected"}}}`, "SensitiveContentDetected"},
		{"seedance-legacy-code", "video", `{"data":{"status":"failed","error_code":"4001"}}`, "4001"},
		{"audio-sensitive", "audio", `{"data":{"status":"failed","error":{"message":"authorization denied for tenant"}}}`, "异步音频生成失败（任务 original）：上游返回失败状态"},
		{"audio-normal", "audio", `{"data":{"status":"failed","message":"voice not found"}}`, "异步音频生成失败（任务 original）：voice not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Query().Get("Action") != jiMengResultAction && r.URL.Path != "/v1/videos/original" && r.URL.Path != "/v1/audio/tasks/original" {
					http.NotFound(w, r)
					return
				}
				_, _ = io.WriteString(w, tc.response)
			}))
			defer server.Close()
			ctx := context.WithValue(t.Context(), providerAnalyticsKey{}, providerAnalyticsContext{ProviderRequestID: "original"})
			input := canvasGenerationInput{Mode: tc.mode, Config: providerConfig{BaseURL: server.URL, APIKey: "test"}}
			var err error
			switch tc.mode {
			case "image":
				input.Config.InterfaceType = string(model.ChannelInterfaceVolcengineJiMengImage)
				input.Config.SecretKey = "test"
				_, err = runImageTask(ctx, input)
			case "video":
				input.Config.Model = "seedance-test"
				_, err = runVideoTaskForTest(ctx, input)
			case "audio":
				input.Config.InterfaceType = string(model.ChannelInterfaceAsyncAudio)
				_, err = runAudioTask(ctx, input)
			}
			if err == nil || err.Error() != tc.want {
				t.Fatalf("poll error = %v, want %q", err, tc.want)
			}
		})
	}
}
