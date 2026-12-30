package paymentplugins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"testing"
)

type orderReply []byte

func (body orderReply) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body))}, nil
}

func checkOrderAmountError(t *testing.T, result Result, err error, code string) {
	t.Helper()
	var providerErr *ProviderError
	if !errors.As(err, &providerErr) || providerErr.Code != code || result.Paid || result.Closed {
		t.Fatalf("expected %s without a terminal result, got %+v, %v", code, result, err)
	}
}

func TestAlipayOrderAmount(t *testing.T) {
	merchantKey, _ := testRSAKeyPair(t)
	alipayKey, publicKey := testRSAKeyPair(t)
	config := testAlipayConfig(merchantKey, publicKey)
	provider := func(status, amount string) *AlipayProvider {
		data := map[string]string{"code": "10000", "trade_no": "tx", "out_trade_no": "order"}
		if status != "" {
			data["trade_status"] = status
		}
		if amount != "" {
			data["total_amount"] = amount
		}
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		sign, err := rsaSHA256Sign(alipayKey, raw)
		if err != nil {
			t.Fatal(err)
		}
		reply, err := json.Marshal(map[string]any{"alipay_trade_query_response": data, "alipay_trade_close_response": data, "sign": sign})
		if err != nil {
			t.Fatal(err)
		}
		return NewAlipayProvider(&http.Client{Transport: orderReply(reply)})
	}
	ctx := context.Background()
	query := QueryRequest{MerchantOrderNo: "order"}
	for _, tc := range [][2]string{{"TRADE_SUCCESS", ""}, {"TRADE_FINISHED", "0"}, {"TRADE_SUCCESS", "1.001"}, {"TRADE_CLOSED", "abc"}, {"TRADE_CLOSED", ""}} {
		result, err := provider(tc[0], tc[1]).QueryOrder(ctx, config, query)
		checkOrderAmountError(t, result, err, "alipay_amount_invalid")
	}
	paid, err := provider("TRADE_FINISHED", "12.34").QueryOrder(ctx, config, query)
	if err != nil || !paid.Paid || paid.AmountFen != 1234 {
		t.Fatalf("paid: %+v, %v", paid, err)
	}
	pending, err := provider("WAIT_BUYER_PAY", "").QueryOrder(ctx, config, query)
	if err != nil || pending.Paid || pending.Closed || pending.AmountFen != 0 {
		t.Fatalf("pending: %+v, %v", pending, err)
	}
	for _, status := range []string{"", "TRADE_CLOSED"} {
		closed, err := provider(status, "").CloseOrder(ctx, config, CloseRequest{MerchantOrderNo: "order"})
		if err != nil || !closed.Closed || closed.Paid || closed.ProviderTradeNo != "tx" || closed.MerchantOrderNo != "order" {
			t.Fatalf("close receipt: %+v, %v", closed, err)
		}
	}
}

func TestXunHuPayOrderAmount(t *testing.T) {
	config := testXunHuPayConfig()
	provider := func(status, amount string) *XunHuPayProvider {
		data := map[string]string{"status": status, "out_trade_order": "order", "total_fee": amount}
		reply, err := json.Marshal(map[string]any{"errcode": 0, "data": data})
		if err != nil {
			t.Fatal(err)
		}
		return NewXunHuPayProvider(&http.Client{Transport: orderReply(reply)})
	}
	ctx := context.Background()
	query := QueryRequest{MerchantOrderNo: "order"}
	closeRequest := CloseRequest{MerchantOrderNo: "order"}
	for _, tc := range [][2]string{{"OD", ""}, {"OD", "0"}, {"OD", "1.001"}, {"CD", "abc"}, {"CD", ""}} {
		p := provider(tc[0], tc[1])
		result, err := p.QueryOrder(ctx, config, query)
		checkOrderAmountError(t, result, err, "xunhupay_amount_invalid")
		result, err = p.CloseOrder(ctx, config, closeRequest)
		checkOrderAmountError(t, result, err, "xunhupay_amount_invalid")
	}
	paid, err := provider("OD", "12.34").CloseOrder(ctx, config, closeRequest)
	if err != nil || !paid.Paid || paid.Closed || paid.AmountFen != 1234 {
		t.Fatalf("paid: %+v, %v", paid, err)
	}
	closed, err := provider("WP", "").CloseOrder(ctx, config, closeRequest)
	if err != nil || !closed.Closed || closed.Paid || closed.ProviderStatus != "CD" {
		t.Fatalf("close: %+v, %v", closed, err)
	}
}
