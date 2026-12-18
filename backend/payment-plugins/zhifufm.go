package paymentplugins

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	defaultZhiFuFMGateway = "https://api-5a0zvlcbi80.zhifu.fm.it88168.com/api"
	zhifuFMStartOrderPath = "/startOrder"
	zhifuFMQRLifetime     = 10 * time.Minute
)

type ZhiFuFMProvider struct {
	client *http.Client
	now    func() time.Time
}

func NewZhiFuFMProvider(client *http.Client) *ZhiFuFMProvider {
	if client == nil {
		client = http.DefaultClient
	}
	return &ZhiFuFMProvider{client: client, now: time.Now}
}

func (p *ZhiFuFMProvider) Descriptor() Descriptor {
	return Descriptor{
		ID: ProviderZhiFuFM, PluginID: PluginZhiFuFM, PluginVersion: "1.0.0",
		Name: "支付FM", Icon: "assets/icon.svg", CheckoutMode: "redirect",
		IdentityFields:      []string{"merchantNum"},
		NotificationSuccess: NotificationResponse{Status: 200, ContentType: "text/plain; charset=utf-8", Body: "success"},
		NotificationFailure: NotificationResponse{Status: 400, ContentType: "text/plain; charset=utf-8", Body: "fail"},
	}
}

func (p *ZhiFuFMProvider) ValidateConfig(config Config) error {
	if strings.TrimSpace(config["merchantNum"]) == "" {
		return errors.New("支付FM配置缺少商户号 merchantNum")
	}
	if strings.TrimSpace(config["secretKey"]) == "" {
		return errors.New("支付FM配置缺少接入密钥 secretKey")
	}
	mode := zhifuFMCheckoutMode(config)
	if mode != "qr_code" && mode != "redirect" {
		return errors.New("支付FM checkoutMode 必须是 qr_code 或 redirect")
	}
	gateway := zhifuFMGateway(config)
	if _, err := url.Parse(gateway); err != nil || (!strings.HasPrefix(gateway, "http://") && !strings.HasPrefix(gateway, "https://")) {
		return fmt.Errorf("支付FM网关地址无效: %s", gateway)
	}
	return nil
}

type zhifuFMStartOrderResponse struct {
	Success   bool   `json:"success"`
	Code      int    `json:"code"`
	Msg       string `json:"msg"`
	Timestamp int64  `json:"timestamp"`
	Data      struct {
		ID     string `json:"id"`
		PayURL string `json:"payUrl"`
	} `json:"data"`
}

func (p *ZhiFuFMProvider) CreateOrder(ctx context.Context, config Config, request CreateRequest) (Checkout, error) {
	if err := p.ValidateConfig(config); err != nil {
		return Checkout{}, err
	}
	if request.AmountFen <= 0 || request.Currency != "CNY" || request.MerchantOrderNo == "" || request.NotifyURL == "" {
		return Checkout{}, errors.New("支付FM下单参数无效")
	}

	merchantNum := strings.TrimSpace(config["merchantNum"])
	secretKey := strings.TrimSpace(config["secretKey"])
	amountYuan := fmt.Sprintf("%.2f", float64(request.AmountFen)/100.0)

	// sign = md5(商户号 + 商户订单号 + 支付金额 + 异步通知地址 + 接入密钥)
	signRaw := merchantNum + request.MerchantOrderNo + amountYuan + request.NotifyURL + secretKey
	sign := md5Hex(signRaw)

	payType := strings.TrimSpace(config["payType"])
	if payType == "" {
		payType = "alipay"
	}

	form := url.Values{}
	form.Set("merchantNum", merchantNum)
	form.Set("orderNo", request.MerchantOrderNo)
	form.Set("amount", amountYuan)
	form.Set("notifyUrl", request.NotifyURL)
	form.Set("payType", payType)
	form.Set("sign", sign)
	form.Set("returnType", "json")
	form.Set("apiMode", "post_form")
	if request.ReturnURL != "" {
		form.Set("returnUrl", request.ReturnURL)
	}
	if request.Description != "" {
		form.Set("subject", request.Description)
	}

	gateway := zhifuFMGateway(config)
	endpoint := strings.TrimSuffix(gateway, "/") + zhifuFMStartOrderPath

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return Checkout{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := p.client.Do(req)
	if err != nil {
		return Checkout{}, &ProviderError{Code: "zhifufm_transport_error", Message: "支付FM网络请求失败", Temporary: true, Cause: err}
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return Checkout{}, &ProviderError{Code: "zhifufm_response_read_error", Message: "读取支付FM响应失败", Temporary: true, Cause: err}
	}

	var res zhifuFMStartOrderResponse
	if err := json.Unmarshal(body, &res); err != nil {
		snippet := string(body)
		if len(snippet) > 256 {
			snippet = snippet[:256] + "..."
		}
		return Checkout{}, &ProviderError{Code: "zhifufm_response_parse_error", Message: fmt.Sprintf("解析支付FM响应失败 (HTTP %d): %s", resp.StatusCode, snippet), Temporary: true, Cause: err}
	}

	if !res.Success || res.Code != 200 || res.Data.PayURL == "" {
		msg := res.Msg
		if msg == "" {
			msg = fmt.Sprintf("创建订单失败(code=%d)", res.Code)
		}
		return Checkout{}, &ProviderError{Code: "zhifufm_order_create_failed", Message: fmt.Sprintf("支付FM创建订单失败: %s", msg)}
	}

	validatedURL, err := validateCheckoutRedirectURL(res.Data.PayURL)
	if err != nil {
		return Checkout{}, &ProviderError{Code: "zhifufm_invalid_pay_url", Message: err.Error()}
	}

	mode := zhifuFMCheckoutMode(config)
	expiresAt := request.ExpiresAt
	if expiresAt.IsZero() {
		expiresAt = p.now().Add(zhifuFMQRLifetime)
	}

	return Checkout{
		Mode:      mode,
		Value:     validatedURL,
		ExpiresAt: expiresAt,
	}, nil
}

func validateCheckoutRedirectURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, "\r\n\x00") {
		return "", errors.New("支付网关返回了无效的跳转地址")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Hostname() == "" || parsed.User != nil {
		return "", errors.New("支付网关返回了无效的跳转地址")
	}
	return trimmed, nil
}

func (p *ZhiFuFMProvider) QueryOrder(ctx context.Context, config Config, request QueryRequest) (Result, error) {
	return Result{
		MerchantOrderNo: request.MerchantOrderNo,
		ProviderStatus:  "UNSUPPORTED",
		Currency:        "CNY",
	}, &ProviderError{Code: "zhifufm_query_unsupported", Message: "支付FM未提供远端查单接口，请等待支付异步通知"}
}

func (p *ZhiFuFMProvider) CloseOrder(ctx context.Context, config Config, request CloseRequest) (Result, error) {
	return Result{
		MerchantOrderNo: request.MerchantOrderNo,
		Closed:          false,
		ProviderStatus:  "UNSUPPORTED",
		Currency:        "CNY",
	}, &ProviderError{Code: "zhifufm_close_unsupported", Message: "支付FM未提供远端关单接口，订单将在过期后自动关闭"}
}

func (p *ZhiFuFMProvider) VerifyNotification(_ context.Context, config Config, headers http.Header, rawBody []byte) (Notification, error) {
	if err := p.ValidateConfig(config); err != nil {
		return Notification{}, err
	}

	params, err := parseNotificationValues(rawBody)
	if err != nil {
		return Notification{}, err
	}
	values := make(map[string]string, len(params))
	for key, items := range params {
		if len(items) != 1 {
			return Notification{}, errors.New("支付FM异步通知存在重复参数")
		}
		values[key] = items[0]
	}

	merchantNum := strings.TrimSpace(values["merchantNum"])
	orderNo := strings.TrimSpace(values["orderNo"])
	amountStr := strings.TrimSpace(values["amount"])
	state := strings.TrimSpace(values["state"])
	platformOrderNo := strings.TrimSpace(values["platformOrderNo"])
	sign := strings.TrimSpace(values["sign"])

	if merchantNum != strings.TrimSpace(config["merchantNum"]) {
		return Notification{}, errors.New("支付FM异步通知商户号不匹配")
	}
	if orderNo == "" || amountStr == "" {
		return Notification{}, errors.New("支付FM异步通知缺少订单号或金额")
	}

	// 验签: sign = md5(state + merchantNum + orderNo + amount + secretKey)
	expectedSign := md5Hex(state + merchantNum + orderNo + amountStr + strings.TrimSpace(config["secretKey"]))
	if subtle.ConstantTimeCompare([]byte(strings.ToLower(sign)), []byte(strings.ToLower(expectedSign))) != 1 {
		return Notification{}, errors.New("支付FM异步通知签名不匹配")
	}

	// 仅信任已参与签名的 amount 字段，避免未签名的 actualPayAmount 被篡改。
	amountFen, err := parseYuanToFen(amountStr)
	if err != nil || amountFen <= 0 {
		return Notification{}, fmt.Errorf("支付FM异步通知金额无效: %s", amountStr)
	}

	if state != "1" {
		return Notification{}, errors.New("支付FM异步通知不是支付成功状态")
	}
	if platformOrderNo == "" {
		return Notification{}, errors.New("支付FM异步通知缺少平台订单号")
	}
	paidAt := time.Now()
	if payTimeStr := strings.TrimSpace(values["payTime"]); payTimeStr != "" {
		if t, err := time.ParseInLocation("2006-01-02 15:04:05", payTimeStr, time.Local); err == nil {
			paidAt = t
		}
	}

	// EventID 仅由已签名字段（orderNo + state + amount）构成，防止重放篡改未签名的 platformOrderNo 导致通知表无限膨胀。
	eventID := orderNo + ":" + state + ":" + amountStr

	return Notification{
		EventID: eventID,
		Result: Result{
			MerchantOrderNo: orderNo,
			ProviderTradeNo: platformOrderNo,
			ProviderStatus:  state,
			AmountFen:       amountFen,
			Currency:        "CNY",
			Paid:            true,
			Closed:          false,
			PaidAt:          paidAt,
		},
	}, nil
}

func (p *ZhiFuFMProvider) DownloadTradeBill(context.Context, Config, time.Time) ([]BillRecord, error) {
	return nil, fmt.Errorf("%w: 支付FM未提供交易账单下载接口", ErrTradeBillNotFound)
}

func zhifuFMGateway(config Config) string {
	g := strings.TrimSpace(config["gateway"])
	if g == "" {
		return defaultZhiFuFMGateway
	}
	return strings.TrimSuffix(g, "/")
}

func zhifuFMCheckoutMode(config Config) string {
	mode := strings.TrimSpace(config["checkoutMode"])
	if mode == "qr_code" {
		return "qr_code"
	}
	return "redirect"
}

func md5Hex(s string) string {
	h := md5.Sum([]byte(s))
	return hex.EncodeToString(h[:])
}

func parseNotificationValues(rawBody []byte) (url.Values, error) {
	trimmed := bytes.TrimSpace(rawBody)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		var jsonMap map[string]any
		if err := json.Unmarshal(trimmed, &jsonMap); err == nil {
			vals := url.Values{}
			for k, v := range jsonMap {
				switch val := v.(type) {
				case string:
					vals.Set(k, val)
				case float64:
					vals.Set(k, strconv.FormatFloat(val, 'f', -1, 64))
				case int64:
					vals.Set(k, strconv.FormatInt(val, 10))
				default:
					vals.Set(k, fmt.Sprint(v))
				}
			}
			return vals, nil
		}
	}
	if strings.Contains(string(trimmed), "=") {
		return url.ParseQuery(string(trimmed))
	}
	return nil, errors.New("无法解析支付通知内容")
}
