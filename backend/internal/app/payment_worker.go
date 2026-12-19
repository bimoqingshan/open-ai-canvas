// 支付后台 worker：消费异步通知、关闭过期订单、补查待支付订单。
//
// 通知与补查走同一条 applyPaymentResult 幂等入账路径，重复通知不会重复加积分。

package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"time"

	"yingce/backend/internal/payment"
)

func (s *Service) startPaymentWorker(ctx context.Context) {
	s.runWorkerLoop(func(ctx context.Context) {
		s.drainPaymentNotifications(ctx)
		notificationTicker := time.NewTicker(15 * time.Second)
		defer notificationTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-notificationTicker.C:
				s.drainPaymentNotifications(ctx)
			}
		}
	})
	s.runWorkerLoop(func(ctx context.Context) {
		s.reconcileExpiredPaymentOrders(ctx)
		orderTicker := time.NewTicker(15 * time.Second)
		defer orderTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-orderTicker.C:
				s.reconcileExpiredPaymentOrders(ctx)
				s.queryPendingPaymentOrders(ctx)
			}
		}
	})
	s.runWorkerLoop(func(ctx context.Context) {
		s.maybeRunDailyPaymentReconciliation(ctx)
		reconciliationTicker := time.NewTicker(30 * time.Minute)
		defer reconciliationTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-reconciliationTicker.C:
				s.maybeRunDailyPaymentReconciliation(ctx)
			}
		}
	})
}

func (s *Service) acquirePaymentWorkerLease(ctx context.Context, scope string) (context.Context, func(), bool) {
	if s.coordinator == nil || !s.coordinator.HasRedis() {
		return ctx, func() {}, true
	}
	lease, acquired, err := s.coordinator.AcquireLease(ctx, scope, 1, 2*time.Minute)
	if err != nil || !acquired {
		return nil, nil, false
	}
	cycleCtx, cancelCycle := context.WithCancel(ctx)
	renewCtx, stopRenew := context.WithCancel(cycleCtx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(45 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-renewCtx.Done():
				return
			case <-ticker.C:
				if err := lease.Renew(renewCtx); err != nil {
					log.Printf("payment worker lease lost: scope=%s err=%v", scope, err)
					cancelCycle()
					return
				}
			}
		}
	}()
	return cycleCtx, func() {
		stopRenew()
		cancelCycle()
		<-done
		lease.Release()
	}, true
}

func (s *Service) drainPaymentNotifications(ctx context.Context) {
	cycleCtx, release, ok := s.acquirePaymentWorkerLease(ctx, "payment-worker:notifications")
	if !ok {
		return
	}
	defer release()
	items, err := s.repo.PendingPaymentNotifications(32)
	if err != nil {
		log.Printf("payment notification query failed: %v", err)
		return
	}
	for index := range items {
		if cycleCtx.Err() != nil {
			return
		}
		item := &items[index]
		if err := s.processPaymentNotification(item); err != nil {
			delay := time.Duration(math.Pow(2, math.Min(float64(item.Attempts), 8))) * 5 * time.Second
			_ = s.repo.RetryPaymentNotification(item.ID, safePaymentError(err), time.Now().Add(delay))
		}
	}
}

func (s *Service) reconcileExpiredPaymentOrders(ctx context.Context) {
	cycleCtx, release, ok := s.acquirePaymentWorkerLease(ctx, "payment-worker:expired-orders")
	if !ok {
		return
	}
	defer release()
	orders, err := s.repo.ClaimExpiredPaymentOrders(32)
	if err != nil {
		log.Printf("expired payment order claim failed: %v", err)
		return
	}
	for index := range orders {
		if cycleCtx.Err() != nil {
			return
		}
		order := &orders[index]
		operationContext, cancel := context.WithTimeout(cycleCtx, 45*time.Second)
		err := s.closePaymentOrder(operationContext, order)
		cancel()
		if err != nil {
			_ = s.repo.RestoreClosingPaymentOrder(order.ID, safePaymentError(err))
		}
	}
}

func (s *Service) queryPendingPaymentOrders(ctx context.Context) {
	cycleCtx, release, ok := s.acquirePaymentWorkerLease(ctx, "payment-worker:pending-orders")
	if !ok {
		return
	}
	defer release()
	orders, err := s.repo.PaymentOrdersNeedingQuery(time.Now().Add(-30*time.Second), 32)
	if err != nil {
		log.Printf("pending payment order query failed: %v", err)
		return
	}
	for index := range orders {
		if cycleCtx.Err() != nil {
			return
		}
		operationContext, cancel := context.WithTimeout(cycleCtx, 20*time.Second)
		err := s.queryPaymentOrder(operationContext, &orders[index])
		cancel()
		if err != nil {
			log.Printf("payment order compensation query failed: order=%s error_type=%T", orders[index].ID, err)
		}
	}
}

func safePaymentError(err error) string {
	if err == nil {
		return ""
	}
	var providerErr *payment.ProviderError
	if errors.As(err, &providerErr) && providerErr.Code != "" {
		return truncateRunes(providerErr.Code, 1000)
	}
	return truncateRunes(fmt.Sprintf("%T", err), 1000)
}
