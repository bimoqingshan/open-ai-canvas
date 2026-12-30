package app

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"yingce/backend/internal/model"
	"yingce/backend/internal/payment"
	"yingce/backend/internal/repository"
)

type paymentQueryProvider struct {
	payment.Provider
	result payment.Result
	err    error
}

func (*paymentQueryProvider) Descriptor() payment.Descriptor {
	return payment.Descriptor{ID: "test", PluginID: "test"}
}

func (p *paymentQueryProvider) QueryOrder(context.Context, payment.Config, payment.QueryRequest) (payment.Result, error) {
	return p.result, p.err
}

func paymentQueryWriteFailureFixture(t *testing.T, provider *paymentQueryProvider) (*gorm.DB, *Service, *model.PaymentOrder) {
	t.Helper()
	db, svc := openPaymentWorkerTestDB(t)
	registry, err := payment.NewRegistry(provider)
	if err != nil {
		t.Fatal(err)
	}
	svc.paymentRegistry.Store(registry)
	config := model.PaymentProviderConfig{ID: "config", ProviderID: "test", PluginID: "test", Version: 1, ConfigCipher: "{}"}
	order := &model.PaymentOrder{
		ID: "order", UserID: "buyer", MerchantOrderNo: "merchant", ProviderID: "test", PluginID: "test",
		ProviderConfigID: config.ID, ProviderConfigVersion: 1, Status: model.PaymentOrderPending,
		ChargeAmountFen: 100, ChargeCurrency: "CNY", AmountFen: 100, Currency: "CNY", CreditsMicrocredits: CreditScale,
		ProductID: "product", StockReserved: true, ExpiresAt: time.Now().Add(time.Hour),
	}
	for _, row := range []any{&config, &model.TopupProduct{ID: order.ProductID, StockRemaining: 3}, order} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	// 仅阻止查单时间写入，保留入账和关单事务的正常写入能力。
	if err := db.Exec("CREATE TRIGGER fail_query BEFORE UPDATE OF last_queried_at ON payment_orders BEGIN SELECT RAISE(ABORT, 'private write detail'); END").Error; err != nil {
		t.Fatal(err)
	}
	return db, svc, order
}

func TestPaymentQueryWriteFailurePreservesErrorAndBackoff(t *testing.T) {
	upstream := &payment.ProviderError{Code: "query_timeout", Message: "private gateway message", Cause: errors.New("private network URL")}
	for _, tc := range []struct {
		name       string
		queryErr   error
		httpStatus int
		status     string
	}{
		{"not-found", payment.ErrOrderNotFound, http.StatusInternalServerError, "NOT_FOUND"},
		{"unsupported", &payment.ProviderError{Code: "query_unsupported"}, http.StatusInternalServerError, "UNSUPPORTED"},
		{"pending", nil, http.StatusInternalServerError, "PENDING"},
		{"provider-error", upstream, http.StatusBadGateway, "QUERY_ERROR"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := &paymentQueryProvider{err: tc.queryErr, result: payment.Result{MerchantOrderNo: "merchant", ProviderStatus: "PENDING"}}
			db, svc, order := paymentQueryWriteFailureFixture(t, provider)
			logs := capturePaymentWorkerLogs(t)
			_, err := svc.QueryPaymentOrder(context.Background(), &model.User{ID: order.UserID}, order.ID)
			var appErr *AppError
			if !errors.As(err, &appErr) || appErr.Status != tc.httpStatus || strings.Contains(err.Error(), "private") {
				t.Fatalf("unexpected query error: %v", err)
			}
			if tc.queryErr == upstream && !errors.Is(err, upstream) {
				t.Fatal("record failure replaced the original provider error")
			}
			saved, err := svc.repo.PaymentOrder(order.ID)
			if err != nil || saved.LastQueriedAt != nil || saved.ProviderStatus != "" || saved.Status != model.PaymentOrderPending {
				t.Fatalf("failed write changed the payment order: %+v, %v", saved, err)
			}
			if err := db.Exec("DROP TRIGGER fail_query").Error; err != nil {
				t.Fatal(err)
			}
			svc.queryPendingPaymentOrders(context.Background())
			saved, err = svc.repo.PaymentOrder(order.ID)
			if err != nil || saved.LastQueriedAt == nil || saved.ProviderStatus != tc.status {
				t.Fatalf("query did not recover: %+v, %v", saved, err)
			}
			if due, err := svc.repo.PaymentOrdersNeedingQuery(time.Now().Add(-30*time.Second), 32); err != nil || len(due) != 0 {
				t.Fatalf("query backoff not applied: %v, %v", due, err)
			}
			output := logs.String()
			if !strings.Contains(output, "payment order query write failed: order_id=order provider=test") || strings.Contains(output, "private") {
				t.Fatalf("unexpected write diagnostic: %s", output)
			}
			if tc.queryErr == upstream && !strings.Contains(output, "reason=query_timeout") {
				t.Fatalf("provider error code missing: %s", output)
			}
		})
	}
}

func TestPaymentQueryWriteFailureKeepsConfirmedOutcome(t *testing.T) {
	for _, paid := range []bool{true, false} {
		t.Run(map[bool]string{true: "paid", false: "closed"}[paid], func(t *testing.T) {
			result := payment.Result{MerchantOrderNo: "merchant", Paid: paid, Closed: !paid, ProviderStatus: "CLOSED"}
			wantStatus, wantStock := model.PaymentOrderClosed, 4
			if paid {
				result.ProviderStatus, result.ProviderTradeNo = "PAID", "trade"
				result.AmountFen, result.Currency = 100, "CNY"
				wantStatus, wantStock = model.PaymentOrderCredited, 3
			}
			db, svc, order := paymentQueryWriteFailureFixture(t, &paymentQueryProvider{result: result})
			if err := db.AutoMigrate(&model.CreditAccount{}, &model.CreditLedgerEntry{}, &model.ReferralBinding{}); err != nil {
				t.Fatal(err)
			}
			logs := capturePaymentWorkerLogs(t)
			for range 2 {
				if err := svc.queryPaymentOrder(context.Background(), order); err != nil {
					t.Fatal(err)
				}
			}
			saved, err := svc.repo.PaymentOrder(order.ID)
			if err != nil || saved.Status != wantStatus || saved.ProviderStatus != result.ProviderStatus || saved.LastQueriedAt != nil || saved.StockReserved {
				t.Fatalf("wrong terminal order: %+v, %v", saved, err)
			}
			product, err := svc.repo.TopupProduct(order.ProductID)
			if err != nil || int(product.StockRemaining) != wantStock {
				t.Fatalf("stock after repeated query: %+v, %v", product, err)
			}
			if paid {
				assertModelCount(t, db, &model.CreditLedgerEntry{}, "payment_order_id = ?", 1, order.ID)
				account, err := svc.repo.CreditAccount(order.UserID)
				if err != nil || account.AvailableMicrocredits != order.CreditsMicrocredits {
					t.Fatalf("credited balance: %+v, %v", account, err)
				}
			}
			if output := logs.String(); !strings.Contains(output, "payment order query write failed") || strings.Contains(output, "private") {
				t.Fatalf("missing or unsafe diagnostic: %s", output)
			}
		})
	}
}

func TestPaymentQueryMismatchDoesNotRecordEvidence(t *testing.T) {
	provider := &paymentQueryProvider{result: payment.Result{MerchantOrderNo: "other", Closed: true}}
	_, svc, order := paymentQueryWriteFailureFixture(t, provider)
	logs := capturePaymentWorkerLogs(t)
	if err := svc.queryPaymentOrder(context.Background(), order); !errors.Is(err, repository.ErrPaymentEvidenceMismatch) {
		t.Fatalf("mismatch result: %v", err)
	}
	svc.queryPendingPaymentOrders(context.Background())
	if output := logs.String(); strings.Contains(output, "query write failed") || !strings.Contains(output, "reason=EVIDENCE_MISMATCH") {
		t.Fatalf("unexpected mismatch diagnostic: %s", output)
	}
}

func TestPaymentQueryWorkerRejectsUnsafeDiagnosticCode(t *testing.T) {
	provider := &paymentQueryProvider{err: &payment.ProviderError{Code: "bad?token=private\nextra", Message: "private gateway response"}}
	_, svc, _ := paymentQueryWriteFailureFixture(t, provider)
	logs := capturePaymentWorkerLogs(t)
	svc.queryPendingPaymentOrders(context.Background())
	output := logs.String()
	if !strings.Contains(output, "reason=PROVIDER_ERROR") || strings.Contains(output, "private") || strings.Contains(output, "extra") {
		t.Fatalf("unsafe payment diagnostic: %s", output)
	}
}
