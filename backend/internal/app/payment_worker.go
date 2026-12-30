// 支付后台 worker：消费异步通知、关闭过期订单、补查待支付订单。
//
// 通知与补查共用幂等入账路径，独立的返佣补发任务仅读取已入账订单。

package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"time"

	"yingce/backend/internal/model"
	"yingce/backend/internal/payment"
	"yingce/backend/internal/repository"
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
	s.processPaymentInboxBatch(cycleCtx, items, s.processPaymentNotification)
	if cycleCtx.Err() != nil {
		return
	}
	// 返佣积压不占用渠道通知的批次名额。
	retries, err := s.repo.PendingReferralCommissionRetries(32)
	if err != nil {
		log.Printf("referral retry query failed: %s", safePaymentError(err))
		return
	}
	s.processPaymentInboxBatch(cycleCtx, retries, s.retryReferralCommission)
}

func (s *Service) processPaymentInboxBatch(ctx context.Context, items []model.PaymentNotification, process func(*model.PaymentNotification) error) {
	for index := range items {
		if ctx.Err() != nil {
			return
		}
		item := &items[index]
		if err := process(item); err != nil {
			s.schedulePaymentRetry(item, err)
		}
	}
}

func (s *Service) schedulePaymentRetry(item *model.PaymentNotification, cause error) {
	delay := time.Duration(math.Pow(2, math.Min(float64(item.Attempts), 8))) * 5 * time.Second
	reason := safePaymentError(cause)
	exhausted, err := s.repo.RetryPaymentNotification(item, reason, time.Now().Add(delay))
	if err != nil {
		log.Printf("payment retry scheduling failed: notification_id=%s provider=%s order_id=%s error_type=%T", item.ID, item.ProviderID, item.PaymentOrderID, err)
		return
	}
	if exhausted {
		queue := "notification"
		if item.Status == model.PaymentNotificationReferralRetry {
			queue = "referral"
		}
		log.Printf("payment notification retry limit reached: queue=%s notification_id=%s provider=%s order_id=%s attempts=%d reason=%s", queue, item.ID, item.ProviderID, item.PaymentOrderID, item.Attempts+1, reason)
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
			reason := safePaymentError(err)
			if restoreErr := s.repo.RestoreClosingPaymentOrder(order.ID, reason); restoreErr != nil {
				log.Printf("payment order restore closing failed: order_id=%s provider=%s close_reason=%s error_type=%T", order.ID, order.ProviderID, reason, restoreErr)
			}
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
		log.Printf("pending payment order query failed: error_type=%T", err)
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
			log.Printf("payment order compensation query failed: order=%s provider=%s error_type=%T reason=%s",
				sanitizeDiagnosticIdentifier(orders[index].ID), sanitizeDiagnosticIdentifier(orders[index].ProviderID), err, paymentQueryFailureReason(err))
		}
	}
}

func paymentQueryFailureReason(err error) string {
	// 渠道消息、底层网络错误和非规范错误码可能包含商户凭据。
	var providerErr *payment.ProviderError
	switch {
	case errors.As(err, &providerErr):
		if code := sanitizeDiagnosticIdentifier(providerErr.Code); code != "" {
			return code
		}
		return "PROVIDER_ERROR"
	case errors.Is(err, context.DeadlineExceeded):
		return "TIMEOUT"
	case errors.Is(err, context.Canceled):
		return "CANCELED"
	case errors.Is(err, errPaymentProviderUnavailable):
		return "PROVIDER_UNAVAILABLE"
	case errors.Is(err, repository.ErrPaymentEvidenceMismatch):
		return "EVIDENCE_MISMATCH"
	}
	return "QUERY_ERROR"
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
