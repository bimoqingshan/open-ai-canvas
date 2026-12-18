package main

import (
	"os"
	"time"

	"yingce/backend/internal/outbound"
	paymentplugins "yingce/backend/payment-plugins"
)

func main() {
	provider := paymentplugins.NewWeChatProvider(outbound.OutboundHTTPClient(25*time.Second), "https://api.mch.weixin.qq.com")
	if err := paymentplugins.RunRPC(provider, os.Stdin, os.Stdout); err != nil {
		os.Exit(1)
	}
}
