package paymentplugins

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestZhiFuFMProviderCreateOrderAndVerifyNotification(t *testing.T) {
	merchantNum := "694771317639364608"
	secretKey := "f17bc85d99c1d2b4b4d81eaba1489c7e"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/startOrder" {
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		vals, _ := parseNotificationValues(body)
		if vals.Get("merchantNum") != merchantNum {
			t.Errorf("got merchantNum = %q, want %q", vals.Get("merchantNum"), merchantNum)
		}
		expectedSign := md5Hex(merchantNum + vals.Get("orderNo") + vals.Get("amount") + vals.Get("notifyUrl") + secretKey)
		if vals.Get("sign") != expectedSign {
			t.Errorf("got sign = %q, want %q", vals.Get("sign"), expectedSign)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{
			"success": true,
			"code": 200,
			"msg": "success",
			"timestamp": 1720000000000,
			"data": {
				"id": "ZFM202609180001",
				"payUrl": "https://page.zhifu.fm/pay?id=ZFM202609180001"
			}
		}`))
	}))
	defer server.Close()

	provider := NewZhiFuFMProvider(server.Client())
	config := Config{
		"merchantNum":  merchantNum,
		"secretKey":    secretKey,
		"gateway":      server.URL,
		"checkoutMode": "redirect",
	}

	checkout, err := provider.CreateOrder(context.Background(), config, CreateRequest{
		MerchantOrderNo: "TEST_ORDER_12345",
		Description:     "充值 1000 积分",
		AmountFen:       1000, // 10.00 元
		Currency:        "CNY",
		NotifyURL:       "https://my.domain/api/payments/notify",
		ExpiresAt:       time.Now().Add(10 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateOrder failed: %v", err)
	}
	if checkout.Mode != "redirect" || checkout.Value != "https://page.zhifu.fm/pay?id=ZFM202609180001" {
		t.Fatalf("unexpected checkout: %#v", checkout)
	}

	// 模拟异步通知回调
	// sign = md5(state + merchantNum + orderNo + amount + secretKey)
	state := "1"
	orderNo := "TEST_ORDER_12345"
	amount := "10.00"
	notifySign := md5Hex(state + merchantNum + orderNo + amount + secretKey)
	notifyForm := "merchantNum=" + merchantNum + "&orderNo=" + orderNo + "&amount=" + amount + "&state=" + state + "&platformOrderNo=ZFM202609180001&payTime=2026-09-18+12:00:00&sign=" + notifySign

	notification, err := provider.VerifyNotification(context.Background(), config, nil, []byte(notifyForm))
	if err != nil {
		t.Fatalf("VerifyNotification failed: %v", err)
	}
	if !notification.Paid || notification.AmountFen != 1000 || notification.MerchantOrderNo != "TEST_ORDER_12345" {
		t.Fatalf("unexpected notification: %#v", notification)
	}

	// state == "1" without platformOrderNo must be rejected.
	missingTradeNoForm := "merchantNum=" + merchantNum + "&orderNo=" + orderNo + "&amount=" + amount + "&state=" + state + "&sign=" + notifySign
	if _, err := provider.VerifyNotification(context.Background(), config, nil, []byte(missingTradeNoForm)); err == nil {
		t.Fatal("expected VerifyNotification to reject paid notification missing platformOrderNo")
	}

	// Non-paid state must be rejected rather than closing orders or polluting idempotency.
	unpaidSign := md5Hex("0" + merchantNum + orderNo + amount + secretKey)
	unpaidForm := "merchantNum=" + merchantNum + "&orderNo=" + orderNo + "&amount=" + amount + "&state=0&sign=" + unpaidSign
	if _, err := provider.VerifyNotification(context.Background(), config, nil, []byte(unpaidForm)); err == nil {
		t.Fatal("expected VerifyNotification to reject non-paid state")
	}

	// Duplicate query/form parameter must be rejected.
	dupForm := notifyForm + "&amount=1.00"
	if _, err := provider.VerifyNotification(context.Background(), config, nil, []byte(dupForm)); err == nil {
		t.Fatal("expected VerifyNotification to reject duplicate parameters")
	}

	// Zero/negative amount must be rejected.
	zeroSign := md5Hex(state + merchantNum + orderNo + "0.00" + secretKey)
	zeroForm := "merchantNum=" + merchantNum + "&orderNo=" + orderNo + "&amount=0.00&state=1&platformOrderNo=ZFM0&sign=" + zeroSign
	if _, err := provider.VerifyNotification(context.Background(), config, nil, []byte(zeroForm)); err == nil {
		t.Fatal("expected VerifyNotification to reject zero amount")
	}

	// QueryOrder must explicitly report zhifufm_query_unsupported.
	_, queryErr := provider.QueryOrder(context.Background(), config, QueryRequest{MerchantOrderNo: orderNo})
	var providerErr *ProviderError
	if !errors.As(queryErr, &providerErr) || providerErr.Code != "zhifufm_query_unsupported" {
		t.Fatalf("QueryOrder err = %v, want ProviderError zhifufm_query_unsupported", queryErr)
	}
}

func TestValidateCheckoutRedirectURLRejectsUnsafeTargets(t *testing.T) {
	for _, bad := range []string{"", "javascript:alert(1)", "data:text/html,hi", "https://user:pass@pay.example.com/ok", "https://pay.example.com/ok\r\nX-Injected: 1", "/relative"} {
		if _, err := validateCheckoutRedirectURL(bad); err == nil {
			t.Fatalf("validateCheckoutRedirectURL(%q) succeeded, want error", bad)
		}
	}
	got, err := validateCheckoutRedirectURL(" https://pay.example.com/checkout?id=1 ")
	if err != nil || got != "https://pay.example.com/checkout?id=1" {
		t.Fatalf("validateCheckoutRedirectURL valid = %q, %v", got, err)
	}
}
