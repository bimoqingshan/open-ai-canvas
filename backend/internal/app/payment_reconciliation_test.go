package app

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"yingce/backend/internal/model"
	"yingce/backend/internal/payment"
	"yingce/backend/internal/repository"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestPaymentReconciliationBillItemsPreserveExternalIDsAndQuarantineConflicts(t *testing.T) {
	longNumber := strings.Repeat("0", 80)
	ready := payment.BillRecord{MerchantOrderNo: longNumber, ProviderTradeNo: "trade-1", AmountFen: 100, Currency: "CNY"}
	items := paymentReconciliationBillItems(&model.PaymentReconciliationRun{ID: "run", ProviderID: PaymentProviderAlipay}, []payment.BillRecord{
		ready, ready,
		{MerchantOrderNo: "two", ProviderTradeNo: "trade-2", AmountFen: 100, Currency: "CNY"},
		{MerchantOrderNo: "two", ProviderTradeNo: "trade-3", AmountFen: 100, Currency: "CNY"},
		{MerchantOrderNo: "bad", ProviderTradeNo: "trade-4", InvalidReason: "原账单金额无效"},
	}, nil)
	if len(items) != 4 || items[0].Result != model.PaymentReconciliationUnchecked || items[0].MerchantOrderNo != longNumber {
		t.Fatalf("expected intact external order number and deduplicated record: %+v", items)
	}
	for _, item := range items[1:] {
		if item.Result != model.PaymentReconciliationInvalidBillRecord || item.Detail == "" {
			t.Fatalf("invalid bill record was not retained: %+v", item)
		}
	}
}

func TestPaymentReconciliationResumesAndCreditsOnce(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "reconciliation.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	if err := db.AutoMigrate(&model.PaymentOrder{}, &model.PaymentProviderConfig{}, &model.PaymentReconciliationRun{},
		&model.PaymentReconciliationItem{}, &model.CreditAccount{}, &model.CreditLedgerEntry{}, &model.ReferralBinding{}, &model.ReferralCommission{}, &model.AdminAuditEvent{}); err != nil {
		t.Fatal(err)
	}
	for i, kind := range []string{"order", "bill"} {
		config := model.PaymentProviderConfig{ID: kind, ProviderID: PaymentProviderAlipay, PluginID: PaymentPluginAlipayPage,
			Version: int64(i + 1), ConfigCipher: `{"fixture":"` + kind + `"}`}
		if err := db.Create(&config).Error; err != nil {
			t.Fatal(err)
		}
	}
	order := model.PaymentOrder{ID: "payment", UserID: "member", MerchantOrderNo: "merchant", ProviderID: PaymentProviderAlipay,
		PluginID: PaymentPluginAlipayPage, ProviderConfigID: "order", ProviderConfigVersion: 1, Status: model.PaymentOrderPending,
		AmountFen: 100, Currency: "CNY", ChargeAmountFen: 100, ChargeCurrency: "CNY", CreditsMicrocredits: 1_000_000}
	if err := db.Create(&order).Error; err != nil {
		t.Fatal(err)
	}
	day := time.Now().In(paymentBillLocation).AddDate(0, 0, -2)
	date := day.Format(time.DateOnly)
	provider := &reconciliationTestProvider{t: t, result: payment.Result{MerchantOrderNo: order.MerchantOrderNo, Paid: true,
		ProviderTradeNo: "trade", AmountFen: 100, Currency: "CNY", ProviderStatus: "TRADE_SUCCESS", PaidAt: day}}
	registry, err := payment.NewRegistry(provider)
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{repo: repository.New(db), dataDir: t.TempDir()}
	s.paymentRegistry.Store(registry)
	ctx := context.Background()
	first, err := s.runPaymentReconciliation(ctx, nil, order.ProviderID, date)
	if err == nil || first == nil || first.Status != model.PaymentReconciliationFailed || first.BillImportedAt == nil || first.ErrorItems != 2 {
		t.Fatalf("first attempt: %+v, %v", first, err)
	}
	if err := db.Model(first).Update("updated_at", time.Now().Add(-31*time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	resumed, err := s.runPaymentReconciliation(ctx, nil, order.ProviderID, date)
	if err != nil || resumed.Status != model.PaymentReconciliationCompleted || resumed.RecoveredItems != 1 || resumed.ErrorItems != 2 ||
		provider.downloads != 1 || provider.queries != 2 {
		t.Fatalf("resumed attempt: %+v, downloads=%d, queries=%d, err=%v", resumed, provider.downloads, provider.queries, err)
	}
	admin := &model.User{ID: "admin", Role: model.UserRoleAdmin}
	rerun, err := s.RunPaymentReconciliation(ctx, admin, RunPaymentReconciliationRequest{ProviderID: order.ProviderID, BillDate: date})
	if err != nil || rerun.Status != model.PaymentReconciliationCompleted || rerun.MatchItems != 1 || rerun.RecoveredItems != 0 ||
		provider.downloads != 2 || provider.queries != 2 {
		t.Fatalf("manual rerun: %+v, downloads=%d, queries=%d, err=%v", rerun, provider.downloads, provider.queries, err)
	}
	if _, err := s.applyPaymentResult(order.ProviderID, provider.result); err != nil {
		t.Fatal(err)
	}
	var ledger []model.CreditLedgerEntry
	if err := db.Where("payment_order_id = ?", order.ID).Find(&ledger).Error; err != nil || len(ledger) != 1 ||
		ledger[0].AvailableDeltaMicrocredits != order.CreditsMicrocredits {
		t.Fatalf("ledger after retries: %+v, %v", ledger, err)
	}
	provider.noBill = true
	missing, err := s.runPaymentReconciliation(ctx, nil, order.ProviderID, day.AddDate(0, 0, -1).Format(time.DateOnly))
	if err == nil || missing == nil || missing.Status != model.PaymentReconciliationFailed || missing.BillImportedAt != nil || missing.Error != "TRADE_BILL_NOT_FOUND" {
		t.Fatalf("missing bill treated as complete: %+v, %v", missing, err)
	}
}

func TestReconcileCreditedOrderReferral(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		testReconcileCreditedOrderReferral(t, newSQLiteTestDB(t))
	})
	t.Run("postgres", func(t *testing.T) {
		_, db := newProjectNameConflictPostgresService(t)
		conn, err := db.DB()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		testReconcileCreditedOrderReferral(t, db)
	})
}

func testReconcileCreditedOrderReferral(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.AutoMigrate(&model.User{}, &model.SystemSetting{}, &model.ReferralBinding{}, &model.ReferralCommission{},
		&model.CreditAccount{}, &model.CreditLedgerEntry{}, &model.PaymentOrder{}, &model.PaymentProviderConfig{},
		&model.PaymentReconciliationRun{}, &model.PaymentReconciliationItem{}, &model.AdminAuditEvent{}); err != nil {
		t.Fatal(err)
	}
	day := time.Now().In(paymentBillLocation).AddDate(0, 0, -2)
	before := day.Add(-time.Hour)
	admin := &model.User{ID: "admin", Role: model.UserRoleAdmin}
	provider := &reconciliationTestProvider{t: t, result: payment.Result{MerchantOrderNo: "sale", ProviderTradeNo: "trade"}}
	registry, err := payment.NewRegistry(provider)
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{repo: repository.New(db), dataDir: t.TempDir()}
	s.paymentRegistry.Store(registry)
	setting := model.SystemSetting{Key: referralSettingKey, ValueJSON: `{"enabled":true,"mode":"all","commissionRateBasisPoints":1000}`, CreatedAt: before, UpdatedAt: before}
	order := model.PaymentOrder{ID: "o", UserID: "buyer", MerchantOrderNo: "sale", ProviderID: PaymentProviderAlipay,
		Status: model.PaymentOrderCredited, ProviderPaidAt: &day, CreditedAt: &day, ProviderTradeNo: &provider.result.ProviderTradeNo,
		ChargeAmountFen: 101, AmountFen: 100, ChargeCurrency: "CNY", CreditsMicrocredits: 1_000_000}
	for _, fixture := range []any{
		&setting, &order,
		&model.User{ID: "ref", Username: "ref", Status: model.UserStatusActive, CreatedAt: before, UpdatedAt: before},
		&model.ReferralBinding{InviteeUserID: "buyer", InviterUserID: "ref", CreatedAt: before},
		&model.PaymentProviderConfig{ID: "bill", ProviderID: PaymentProviderAlipay, PluginID: PaymentPluginAlipayPage, Version: 1, ConfigCipher: `{"fixture":"bill"}`},
	} {
		if err := db.Create(fixture).Error; err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	request := RunPaymentReconciliationRequest{ProviderID: order.ProviderID, BillDate: day.Format(time.DateOnly)}
	check := func(want model.PaymentReconciliationResult, resolved bool) *model.PaymentReconciliationRun {
		t.Helper()
		run, err := s.RunPaymentReconciliation(ctx, admin, request)
		if err != nil || run.Status != model.PaymentReconciliationCompleted {
			t.Fatalf("run=%+v err=%v", run, err)
		}
		page, err := s.AdminPaymentReconciliationItems(admin, run.ID, string(want), 1, 10)
		if err != nil || len(page.Items) != 1 || page.Items[0].PaymentOrderID != order.ID || page.Items[0].Resolved != resolved {
			t.Fatalf("want %s resolved=%t, got %+v err=%v", want, resolved, page, err)
		}
		return run
	}
	check(model.PaymentReconciliationAmountMismatch, false)
	if err := db.Model(&order).Update("charge_amount_fen", 100).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&setting).Update("updated_at", day.Add(time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	review := check(model.PaymentReconciliationReferralReview, false)
	csv, err := s.AdminPaymentReconciliationItemsCSV(ctx, admin, review.ID, "referral_review")
	if err != nil || !strings.Contains(string(csv), "返佣待复核") || !strings.Contains(string(csv), "入账时的推广规则") {
		t.Fatalf("review CSV=%s err=%v", csv, err)
	}
	if err := db.Model(&setting).Update("updated_at", before).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.User{}).Where("id = ?", "ref").Update("is_promoter", true).Error; err != nil {
		t.Fatal(err)
	}
	check(model.PaymentReconciliationReferralReview, false)
	assertModelCount(t, db, &model.ReferralCommission{}, "payment_order_id = ?", 0, order.ID)
	if err := db.Model(&model.User{}).Where("id = ?", "ref").Update("updated_at", before).Error; err != nil {
		t.Fatal(err)
	}
	if db.Dialector.Name() == "sqlite" {
		if err := db.Exec("CREATE TRIGGER stop_save BEFORE UPDATE ON payment_reconciliation_items WHEN NEW.result = 'recovered' BEGIN SELECT RAISE(ABORT, 'save failed'); END").Error; err != nil {
			t.Fatal(err)
		}
		if _, err := s.RunPaymentReconciliation(ctx, admin, request); err == nil {
			t.Fatal("expected failed item save")
		}
		assertModelCount(t, db, &model.ReferralCommission{}, "payment_order_id = ?", 0, order.ID)
		if err := db.Exec("DROP TRIGGER stop_save").Error; err != nil {
			t.Fatal(err)
		}
	}
	check(model.PaymentReconciliationRecovered, true)
	check(model.PaymentReconciliationMatched, true)
	assertModelCount(t, db, &model.ReferralCommission{}, "payment_order_id = ?", 1, order.ID)
	assertModelCount(t, db, &model.CreditLedgerEntry{}, "payment_order_id = ? AND type = ?", 1, order.ID, model.CreditLedgerReferral)
	var account model.CreditAccount
	if err := db.First(&account, "user_id = ?", "ref").Error; err != nil || account.AvailableMicrocredits != 100_000 || provider.queries != 0 {
		t.Fatalf("account=%+v err=%v queries=%d", account, err, provider.queries)
	}
}

type reconciliationTestProvider struct {
	payment.Provider
	t         *testing.T
	result    payment.Result
	downloads int
	queries   int
	noBill    bool
}

func (p *reconciliationTestProvider) Descriptor() payment.Descriptor {
	return payment.Descriptor{ID: PaymentProviderAlipay, PluginID: PaymentPluginAlipayPage}
}

func (p *reconciliationTestProvider) ValidateConfig(payment.Config) error { return nil }

func (p *reconciliationTestProvider) DownloadTradeBill(_ context.Context, config payment.Config, _ time.Time) ([]payment.BillRecord, error) {
	p.downloads++
	if config["fixture"] != "bill" {
		p.t.Fatalf("bill downloaded with the wrong config: %v", config)
	}
	if p.noBill {
		return nil, payment.ErrTradeBillNotFound
	}
	return []payment.BillRecord{
		{MerchantOrderNo: p.result.MerchantOrderNo, ProviderTradeNo: p.result.ProviderTradeNo, AmountFen: 100, Currency: "CNY"},
		{MerchantOrderNo: strings.Repeat("x", 96), ProviderTradeNo: "external", AmountFen: 100, Currency: "CNY"},
		{MerchantOrderNo: "bad", ProviderTradeNo: "bad", InvalidReason: "金额无效"},
	}, nil
}

func (p *reconciliationTestProvider) QueryOrder(_ context.Context, config payment.Config, req payment.QueryRequest) (payment.Result, error) {
	p.queries++
	if config["fixture"] != "order" || req.MerchantOrderNo != p.result.MerchantOrderNo {
		p.t.Fatalf("queried with the wrong order config: %v, %s", config, req.MerchantOrderNo)
	}
	if p.queries == 1 {
		return payment.Result{}, &payment.ProviderError{Code: "temporary", Temporary: true}
	}
	return p.result, nil
}

type failingBillProvider struct {
	payment.Provider
	downloads int
}

func (p *failingBillProvider) Descriptor() payment.Descriptor {
	return payment.Descriptor{ID: "bill-provider", PluginID: "bill-plugin"}
}

func (*failingBillProvider) ValidateConfig(payment.Config) error { return nil }

func (p *failingBillProvider) DownloadTradeBill(context.Context, payment.Config, time.Time) ([]payment.BillRecord, error) {
	p.downloads++
	return nil, &payment.ProviderError{Code: "bill_download_failed", Message: "账单下载未完成", Cause: errors.New("https://provider.invalid/?key=test-merchant-value")}
}

func TestDailyPaymentReconciliationAlertsOnceWithoutStoppingRetries(t *testing.T) {
	db, svc := openPaymentWorkerTestDB(t)
	if err := db.AutoMigrate(&model.PaymentReconciliationRun{}, &model.PaymentReconciliationItem{}, &model.AdminAuditEvent{}, &model.SystemSetting{}); err != nil {
		t.Fatal(err)
	}
	provider := &failingBillProvider{}
	registry, err := payment.NewRegistry(provider)
	if err != nil {
		t.Fatal(err)
	}
	svc.paymentRegistry.Store(registry)
	desc := provider.Descriptor()
	config := model.PaymentProviderConfig{ID: "cfg", ProviderID: desc.ID, PluginID: desc.PluginID, Version: 1, Enabled: true, ConfigCipher: `{"fixture":"bill"}`}
	if err := db.Create(&config).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	yesterday := time.Now().In(paymentBillLocation).AddDate(0, 0, -1)
	date := yesterday.Format(time.DateOnly)
	svc.runDailyPaymentReconciliation(ctx, desc.ID, date)
	var first model.PaymentReconciliationRun
	if err := db.First(&first, "provider_id = ? AND bill_date = ?", desc.ID, date).Error; err != nil || first.Status != model.PaymentReconciliationFailed {
		t.Fatalf("first reconciliation status = %q, error = %v", first.Status, err)
	}
	if err := db.Model(&first).Update("updated_at", time.Now().Add(-31*time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	svc.runDailyPaymentReconciliation(ctx, desc.ID, date)
	if provider.downloads != 2 {
		t.Fatalf("bill downloads = %d, want two attempts", provider.downloads)
	}
	var alerts []model.AdminAuditEvent
	if err := db.Where("action = ?", "payment.reconciliation.alert").Find(&alerts).Error; err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 1 || alerts[0].TargetID != desc.ID+":"+date || alerts[0].ActorUserID != "system" {
		t.Fatalf("expected one system alert per provider and date, got %+v", alerts)
	}
	var metadata map[string]string
	if err := json.Unmarshal([]byte(alerts[0].MetadataJSON), &metadata); err != nil {
		t.Fatal(err)
	}
	if metadata["runId"] != first.ID || metadata["reason"] != "bill_download_failed" || strings.Contains(alerts[0].MetadataJSON, "test-merchant-value") {
		t.Fatalf("unexpected reconciliation alert metadata: %v", metadata)
	}
	svc.runDailyPaymentReconciliation(ctx, desc.ID, yesterday.AddDate(0, 0, -1).Format(time.DateOnly))
	svc.runDailyPaymentReconciliation(ctx, "missing-provider", date)
	var count int64
	if err := db.Model(&model.AdminAuditEvent{}).Where("action = ?", "payment.reconciliation.alert").Count(&count).Error; err != nil || count != 3 {
		t.Fatalf("different bills and providers must alert independently: count=%d err=%v", count, err)
	}
}

func TestPaymentReconciliationDatesIncludeYesterdayFailedAndMissingBills(t *testing.T) {
	now := time.Date(2026, 12, 10, 11, 0, 0, 0, paymentBillLocation)
	start := time.Date(2026, 12, 5, 0, 0, 0, 0, paymentBillLocation)
	yesterday := start.AddDate(0, 0, 4)
	dates := paymentReconciliationDates(start, yesterday, now.Add(-30*time.Minute), []model.PaymentReconciliationRun{
		{BillDate: "2026-12-05", Status: model.PaymentReconciliationCompleted},
		{BillDate: "2026-12-06", Status: model.PaymentReconciliationFailed, CreatedAt: now.Add(-48 * time.Hour), UpdatedAt: now.Add(-time.Hour)},
		{BillDate: "2026-12-07", Status: model.PaymentReconciliationRunning, UpdatedAt: now.Add(-10 * time.Minute)},
	})
	if want := []string{"2026-12-09", "2026-12-06", "2026-12-08"}; !slices.Equal(dates, want) {
		t.Fatalf("dates = %v, want %v", dates, want)
	}
}

func TestPaymentReconciliationCommitsOrderBeforeReferralCommissionOnSQLite(t *testing.T) {
	testPaymentReferralRetryWithoutCallback(t, true)
}

func TestQueryPaymentOrderRetriesReferralWithoutCallback(t *testing.T) {
	testPaymentReferralRetryWithoutCallback(t, false)
}

func testPaymentReferralRetryWithoutCallback(t *testing.T, reconciliation bool) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "reconciliation_referral.db")
	db, err := gorm.Open(sqlite.Open(dbPath+"?_journal_mode=WAL&_busy_timeout=5000&_txlock=immediate"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	if err := db.AutoMigrate(&model.User{}, &model.PaymentOrder{}, &model.PaymentProviderConfig{}, &model.PaymentReconciliationRun{},
		&model.PaymentReconciliationItem{}, &model.CreditAccount{}, &model.CreditLedgerEntry{}, &model.ReferralBinding{}, &model.AdminAuditEvent{},
		&model.SystemSetting{}, &model.PaymentNotification{}, &model.ReferralCommission{}); err != nil {
		t.Fatal(err)
	}
	saveReferralTestSetting(t, db, ReferralSetting{Enabled: true, Mode: ReferralModeAll, CommissionRateBasisPoints: 1_000})
	if err := db.Exec("CREATE TRIGGER fail_commission BEFORE INSERT ON referral_commissions BEGIN SELECT RAISE(ABORT, 'commission unavailable'); END").Error; err != nil {
		t.Fatal(err)
	}
	for i, kind := range []string{"order", "bill"} {
		config := model.PaymentProviderConfig{ID: kind, ProviderID: PaymentProviderAlipay, PluginID: PaymentPluginAlipayPage,
			Version: int64(i + 1), ConfigCipher: `{"fixture":"` + kind + `"}`}
		if err := db.Create(&config).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, u := range []model.User{
		{ID: "inviter", Username: "inviter", Role: model.UserRoleUser, Status: model.UserStatusActive},
		{ID: "buyer", Username: "buyer", Role: model.UserRoleUser, Status: model.UserStatusActive},
	} {
		if err := db.Create(&u).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&model.ReferralBinding{InviteeUserID: "buyer", InviterUserID: "inviter", Code: "INV1"}).Error; err != nil {
		t.Fatal(err)
	}
	order := model.PaymentOrder{ID: "pay-ref", UserID: "buyer", MerchantOrderNo: "merchant-ref", ProviderID: PaymentProviderAlipay,
		PluginID: PaymentPluginAlipayPage, ProviderConfigID: "order", ProviderConfigVersion: 1, Status: model.PaymentOrderPending,
		AmountFen: 100, Currency: "CNY", ChargeAmountFen: 100, ChargeCurrency: "CNY", CreditsMicrocredits: 1_000_000}
	if err := db.Create(&order).Error; err != nil {
		t.Fatal(err)
	}
	day := time.Now().In(paymentBillLocation).AddDate(0, 0, -2)
	date := day.Format(time.DateOnly)
	provider := &reconciliationTestProvider{t: t, queries: 1, result: payment.Result{MerchantOrderNo: order.MerchantOrderNo, Paid: true,
		ProviderTradeNo: "trade-ref", AmountFen: 100, Currency: "CNY", ProviderStatus: "TRADE_SUCCESS", PaidAt: day}}
	registry, err := payment.NewRegistry(provider)
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{repo: repository.New(db), dataDir: t.TempDir()}
	s.paymentRegistry.Store(registry)
	if reconciliation {
		run, err := s.runPaymentReconciliation(context.Background(), nil, order.ProviderID, date)
		if err != nil || run.Status != model.PaymentReconciliationCompleted || run.RecoveredItems != 1 {
			t.Fatalf("reconciliation with referral failed: run=%+v err=%v", run, err)
		}
	} else {
		for range 2 {
			if err := s.queryPaymentOrder(context.Background(), &order); err != nil {
				t.Fatalf("query should keep credited result: %v", err)
			}
		}
	}
	var buyerAccount model.CreditAccount
	if err := db.First(&buyerAccount, "user_id = ?", "buyer").Error; err != nil || buyerAccount.AvailableMicrocredits != 1_000_000 {
		t.Fatalf("buyer credit = %+v err=%v", buyerAccount, err)
	}
	assertModelCount(t, db, &model.PaymentNotification{}, "payment_order_id = ?", 1, order.ID)
	var job model.PaymentNotification
	if err := db.First(&job, "payment_order_id = ?", order.ID).Error; err != nil {
		t.Fatal(err)
	}
	if job.Status != model.PaymentNotificationReferralRetry || job.Attempts != 1 || job.ProviderID != "" || job.ProviderConfigID != "" ||
		job.PayloadCipher != "" || job.PayloadDigest != "" || job.NormalizedJSON != "" || job.ProviderEventID != "referral:"+order.ID {
		t.Fatalf("unexpected internal retry: status=%s attempts=%d", job.Status, job.Attempts)
	}

	// 新进程只读取已入账订单，不依赖渠道配置、支付凭据或原服务内存。
	worker := &Service{repo: repository.New(db)}
	runRetry := func() {
		t.Helper()
		if err := db.Model(&job).Update("next_attempt_at", time.Now().Add(-time.Second)).Error; err != nil {
			t.Fatal(err)
		}
		if items, err := worker.repo.PendingPaymentNotifications(32); err != nil || len(items) != 0 {
			t.Fatalf("internal retry entered verified notification queue: %d items, %v", len(items), err)
		}
		worker.drainPaymentNotifications(context.Background())
		if err := db.First(&job, "id = ?", job.ID).Error; err != nil {
			t.Fatal(err)
		}
	}
	runRetry()
	if job.Status != model.PaymentNotificationReferralRetry || job.Attempts != 2 || job.ProcessedAt != nil {
		t.Fatalf("failed retry: status=%s attempts=%d", job.Status, job.Attempts)
	}
	if err := db.Exec("DROP TRIGGER fail_commission").Error; err != nil {
		t.Fatal(err)
	}
	runRetry()
	if job.Status != model.PaymentNotificationProcessed || job.ProcessedAt == nil || job.LastError != "" {
		t.Fatalf("completed retry: status=%s processed=%v", job.Status, job.ProcessedAt)
	}
	assertModelCount(t, db, &model.ReferralCommission{}, "payment_order_id = ?", 1, order.ID)
	assertModelCount(t, db, &model.CreditLedgerEntry{}, "payment_order_id = ? AND type = ?", 1, order.ID, model.CreditLedgerPaymentTopup)
	assertModelCount(t, db, &model.CreditLedgerEntry{}, "payment_order_id = ? AND type = ?", 1, order.ID, model.CreditLedgerReferral)
	inviter, err := worker.repo.CreditAccount("inviter")
	if err != nil || inviter.GiftAvailableMicrocredits != 100_000 || inviter.AvailableMicrocredits != 100_000 {
		t.Fatalf("commission after retry: %+v err=%v", inviter, err)
	}
}
