package app

import (
	"encoding/json"
	"errors"

	"yingce/backend/internal/model"
)

// ChannelModelUsesTokenBilling 判断渠道模型是否存在启用的按 Token 计费档位，
// 避免摘要字段被其他作用域或已禁用档位覆盖后漏注 stream_options.include_usage。
func ChannelModelUsesTokenBilling(cm *model.ChannelModel) bool {
	if cm == nil {
		return false
	}
	if len(cm.PriceTiers) > 0 {
		for _, tier := range cm.PriceTiers {
			if tier.Enabled && tier.PriceConfigured && tier.BillingMode == "token" {
				return true
			}
		}
	}
	return cm.BillingMode == "token"
}

// EnsureChatCompletionStreamUsageRequest 为 Token 计费的流式 Chat Completions
// 请求开启最终 usage 块；非流式请求保持原样，避免改变普通接口合同。
func EnsureChatCompletionStreamUsageRequest(data []byte) ([]byte, error) {
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, err
	}
	stream, _ := payload["stream"].(bool)
	if !stream {
		return data, nil
	}
	if err := ensureChatCompletionStreamUsage(payload); err != nil {
		return nil, err
	}
	return json.Marshal(payload)
}

func ensureChatCompletionStreamUsage(payload map[string]any) error {
	options := map[string]any{}
	if value, exists := payload["stream_options"]; exists && value != nil {
		var ok bool
		options, ok = value.(map[string]any)
		if !ok {
			return errors.New("stream_options 必须是 JSON 对象")
		}
	}
	options["include_usage"] = true
	payload["stream_options"] = options
	return nil
}
