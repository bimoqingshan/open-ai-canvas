// Package feishu contains the server-side boundary for a Feishu/Lark feedback
// connector. It deliberately has no dependency on app or the database so the
// HTTP callback can be tested and composed with the existing feedback service.
package feishuintegration

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	maxCallbackBytes         = 1 << 20
	maxFeedbackRunes         = 10000
	maxCallbackTimestampSkew = 5 * time.Minute
	callbackReplayTTL        = 10 * time.Minute
	callbackReplayMaxEntries = 4096
)

var (
	callbackNow   = time.Now
	callbackNonce = struct {
		mu      sync.Mutex
		entries map[string]time.Time
	}{
		entries: make(map[string]time.Time),
	}
)

// Config contains the credentials required by a Feishu app. Secrets should be
// loaded by the app layer from encrypted settings; this package never persists
// or logs them.
type Config struct {
	AppID             string
	AppSecret         string
	VerificationToken string
	EncryptKey        string
	BaseURL           string
}

// IncomingFeedback is the normalized subset of a Feishu message used by the
// feedback domain. EventID is the durable deduplication key.
type IncomingFeedback struct {
	EventID       string
	TenantKey     string
	MessageID     string
	ChatID        string
	SenderOpenID  string
	SenderName    string
	MessageType   string
	Text          string
	FeedbackType  string
	CreatedAtUnix int64
}

type CallbackResult struct {
	Challenge string
	Feedback  *IncomingFeedback
}

// decryptFeishuCallback 按飞书事件订阅规范使用 SHA256(EncryptKey) 作为 AES-256-CBC 密钥解密事件体。
func decryptFeishuCallback(encrypted, encryptKey string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(encrypted)
	if err != nil {
		return nil, errors.New("密文 Base64 解码失败")
	}
	if len(raw) < aes.BlockSize*2 || len(raw)%aes.BlockSize != 0 {
		return nil, errors.New("密文长度无效")
	}
	key := sha256.Sum256([]byte(encryptKey))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	iv := raw[:aes.BlockSize]
	plain := make([]byte, len(raw)-aes.BlockSize)
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plain, raw[aes.BlockSize:])
	pad := int(plain[len(plain)-1])
	if pad <= 0 || pad > aes.BlockSize || pad > len(plain) {
		return nil, errors.New("密文填充无效")
	}
	for i := len(plain) - pad; i < len(plain); i++ {
		if int(plain[i]) != pad {
			return nil, errors.New("密文填充校验失败")
		}
	}
	return plain[:len(plain)-pad], nil
}

// DeduplicationKey is the value the repository should put under a unique
// constraint before creating a feedback row. TenantKey is included because a
// self-hosted deployment may receive callbacks from more than one Feishu app.
func DeduplicationKey(feedback IncomingFeedback) string {
	if tenant := strings.TrimSpace(feedback.TenantKey); tenant != "" {
		return tenant + ":" + strings.TrimSpace(feedback.EventID)
	}
	return strings.TrimSpace(feedback.EventID)
}

type callbackEnvelope struct {
	Challenge string         `json:"challenge"`
	Encrypt   string         `json:"encrypt"`
	Token     string         `json:"token"`
	Type      string         `json:"type"`
	Header    callbackHeader `json:"header"`
	Event     callbackEvent  `json:"event"`
}

type callbackHeader struct {
	EventID   string `json:"event_id"`
	EventType string `json:"event_type"`
	TenantKey string `json:"tenant_key"`
	Token     string `json:"token"`
}

type callbackEvent struct {
	Sender  callbackSender  `json:"sender"`
	Message callbackMessage `json:"message"`
}

type callbackSender struct {
	SenderID callbackSenderID `json:"sender_id"`
}

type callbackSenderID struct {
	OpenID  string `json:"open_id"`
	UserID  string `json:"user_id"`
	UnionID string `json:"union_id"`
}

type callbackMessage struct {
	MessageID   string `json:"message_id"`
	ChatID      string `json:"chat_id"`
	MessageType string `json:"message_type"`
	Content     string `json:"content"`
	CreateTime  string `json:"create_time"`
}

// ParseCallback validates a Feishu callback and extracts text messages. A URL
// verification request returns Challenge and no Feedback. Non-text messages
// are acknowledged by returning an empty result, allowing the webhook to stay
// healthy while the product only promises text feedback in the first version.
func ParseCallback(body []byte, headers http.Header, cfg Config) (CallbackResult, error) {
	if len(body) == 0 || len(body) > maxCallbackBytes {
		return CallbackResult{}, errors.New("飞书回调正文为空或超过大小限制")
	}
	if strings.TrimSpace(cfg.VerificationToken) == "" {
		return CallbackResult{}, errors.New("飞书回调未配置 verification token")
	}
	if cfg.EncryptKey != "" {
		if !verifySignature(body, headers, cfg.EncryptKey) {
			return CallbackResult{}, errors.New("飞书回调签名无效")
		}
		if !recordCallbackSignature(headers, callbackNow()) {
			return CallbackResult{}, errors.New("飞书回调签名重放，已拒绝")
		}
	} else if rawTimestamp := strings.TrimSpace(headers.Get("X-Lark-Request-Timestamp")); rawTimestamp != "" {
		if !validateTimestampFreshness(rawTimestamp, callbackNow()) {
			return CallbackResult{}, errors.New("飞书回调时间戳无效或已过期")
		}
	}

	var envelope callbackEnvelope
	if err := json.Unmarshal(body, &envelope); err != nil {
		return CallbackResult{}, fmt.Errorf("飞书回调 JSON 无效：%w", err)
	}
	if encrypted := strings.TrimSpace(envelope.Encrypt); encrypted != "" {
		if strings.TrimSpace(cfg.EncryptKey) == "" {
			return CallbackResult{}, errors.New("收到飞书加密事件，但未配置 Encrypt Key")
		}
		plain, err := decryptFeishuCallback(encrypted, cfg.EncryptKey)
		if err != nil {
			return CallbackResult{}, fmt.Errorf("解密飞书加密事件失败：%w", err)
		}
		envelope = callbackEnvelope{}
		if err := json.Unmarshal(plain, &envelope); err != nil {
			return CallbackResult{}, fmt.Errorf("飞书解密后 JSON 无效：%w", err)
		}
	}
	token := strings.TrimSpace(envelope.Token)
	if token == "" {
		token = strings.TrimSpace(envelope.Header.Token)
	}
	if subtle.ConstantTimeCompare([]byte(token), []byte(strings.TrimSpace(cfg.VerificationToken))) != 1 {
		return CallbackResult{}, errors.New("飞书回调 token 无效")
	}
	if envelope.Type == "url_verification" || envelope.Challenge != "" {
		if strings.TrimSpace(envelope.Challenge) == "" {
			return CallbackResult{}, errors.New("飞书回调 challenge 为空")
		}
		return CallbackResult{Challenge: envelope.Challenge}, nil
	}

	message := envelope.Event.Message
	if message.MessageType != "text" {
		return CallbackResult{}, nil
	}
	text, err := messageText(message.Content)
	if err != nil {
		return CallbackResult{}, err
	}
	if text == "" {
		return CallbackResult{}, nil
	}
	eventID := strings.TrimSpace(envelope.Header.EventID)
	if eventID == "" {
		eventID = strings.TrimSpace(message.MessageID)
	}
	if eventID == "" || strings.TrimSpace(message.MessageID) == "" || strings.TrimSpace(message.ChatID) == "" {
		return CallbackResult{}, errors.New("飞书消息缺少可去重的事件、消息或会话 ID")
	}
	sender := envelope.Event.Sender.SenderID
	return CallbackResult{Feedback: &IncomingFeedback{
		EventID:       eventID,
		TenantKey:     firstNonEmpty(envelope.Header.TenantKey, senderTenantKey(envelope)),
		MessageID:     strings.TrimSpace(message.MessageID),
		ChatID:        strings.TrimSpace(message.ChatID),
		SenderOpenID:  firstNonEmpty(sender.OpenID, sender.UserID, sender.UnionID),
		MessageType:   message.MessageType,
		Text:          text,
		FeedbackType:  classifyFeedback(text),
		CreatedAtUnix: parseUnixSeconds(message.CreateTime),
	}}, nil
}

func verifySignature(body []byte, headers http.Header, encryptKey string) bool {
	timestamp := strings.TrimSpace(headers.Get("X-Lark-Request-Timestamp"))
	nonce := strings.TrimSpace(headers.Get("X-Lark-Request-Nonce"))
	provided := strings.TrimSpace(headers.Get("X-Lark-Signature"))
	if timestamp == "" || nonce == "" || provided == "" {
		return false
	}
	if !validateTimestampFreshness(timestamp, callbackNow()) {
		return false
	}
	h := sha256.New()
	_, _ = h.Write([]byte(timestamp))
	_, _ = h.Write([]byte(nonce))
	_, _ = h.Write([]byte(encryptKey))
	_, _ = h.Write(body)
	computed := hex.EncodeToString(h.Sum(nil))
	return hmac.Equal([]byte(strings.ToLower(provided)), []byte(computed))
}

func recordCallbackSignature(headers http.Header, now time.Time) bool {
	timestamp := strings.TrimSpace(headers.Get("X-Lark-Request-Timestamp"))
	nonce := strings.TrimSpace(headers.Get("X-Lark-Request-Nonce"))
	sig := strings.ToLower(strings.TrimSpace(headers.Get("X-Lark-Signature")))
	key := timestamp + "\x00" + nonce + "\x00" + sig

	callbackNonce.mu.Lock()
	defer callbackNonce.mu.Unlock()
	if exp, exists := callbackNonce.entries[key]; exists && now.Before(exp) {
		return false
	}
	if len(callbackNonce.entries) >= callbackReplayMaxEntries {
		for k, exp := range callbackNonce.entries {
			if !now.Before(exp) {
				delete(callbackNonce.entries, k)
			}
		}
		// Never wipe the entire replay map at once; evict only the oldest expiring entries
		// so recently observed valid callbacks remain protected against immediate replay.
		if len(callbackNonce.entries) >= callbackReplayMaxEntries {
			evictTarget := callbackReplayMaxEntries / 10
			if evictTarget < 1 {
				evictTarget = 1
			}
			for i := 0; i < evictTarget && len(callbackNonce.entries) > 0; i++ {
				var oldestKey string
				var oldestExp time.Time
				for k, exp := range callbackNonce.entries {
					if oldestKey == "" || exp.Before(oldestExp) {
						oldestKey = k
						oldestExp = exp
					}
				}
				if oldestKey != "" {
					delete(callbackNonce.entries, oldestKey)
				}
			}
		}
	}
	callbackNonce.entries[key] = now.Add(callbackReplayTTL)
	return true
}

func validateTimestampFreshness(raw string, now time.Time) bool {
	ts, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || ts <= 0 {
		return false
	}
	diff := now.Sub(time.Unix(ts, 0))
	if diff < 0 {
		diff = -diff
	}
	return diff <= maxCallbackTimestampSkew
}

func messageText(content string) (string, error) {
	var payload struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(content), &payload); err != nil {
		return "", errors.New("飞书文本消息内容无效")
	}
	text := strings.TrimSpace(payload.Text)
	if utf8.RuneCountInString(text) > maxFeedbackRunes {
		return "", errors.New("飞书反馈内容超过大小限制")
	}
	return text, nil
}

func classifyFeedback(text string) string {
	lower := strings.ToLower(strings.TrimSpace(text))
	for _, prefix := range []string{"bug", "问题", "缺陷", "故障", "报错"} {
		if strings.HasPrefix(lower, prefix) {
			return "bug"
		}
	}
	for _, prefix := range []string{"feature", "需求", "功能", "希望", "建议"} {
		if strings.HasPrefix(lower, prefix) {
			return "feature"
		}
	}
	return "other"
}

func parseUnixSeconds(value string) int64 {
	var unix int64
	if _, err := fmt.Sscan(strings.TrimSpace(value), &unix); err != nil || unix < 0 {
		return 0
	}
	if unix >= 1_000_000_000_000 {
		unix /= 1000
	}
	return unix
}

func senderTenantKey(envelope callbackEnvelope) string {
	// Feishu currently puts tenant_key in header. Keeping this helper makes the
	// parser tolerant of future event payloads without exposing raw JSON.
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// ChallengeJSON is the exact response shape expected by Feishu URL
// verification. It is kept here so handlers do not duplicate protocol logic.
func ChallengeJSON(challenge string) []byte {
	encoded, _ := json.Marshal(map[string]string{"challenge": challenge})
	return bytes.Clone(encoded)
}
