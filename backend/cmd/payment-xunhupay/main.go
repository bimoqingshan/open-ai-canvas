package main

import (
	"os"
	"time"

	"yingce/backend/internal/outbound"
	paymentplugins "yingce/backend/payment-plugins"
)

func main() {
	provider := paymentplugins.NewXunHuPayProvider(outbound.OutboundHTTPClient(25 * time.Second))
	if err := paymentplugins.RunRPC(provider, os.Stdin, os.Stdout); err != nil {
		os.Exit(1)
	}
}
