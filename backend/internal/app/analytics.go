package app

import (
	"context"
	"log"
	"sort"
	"strings"
	"time"

	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

type AnalyticsQuery struct {
	From       string
	To         string
	UserID     string
	Model      string
	ChannelID  string
	Capability string
}

type AnalyticsOverview struct {
	From     time.Time             `json:"from"`
	To       time.Time             `json:"to"`
	KPI      AnalyticsKPI          `json:"kpi"`
	Trend    []AnalyticsTrendPoint `json:"trend"`
	Models   []AnalyticsModelRow   `json:"models"`
	Users    []AnalyticsUserRow    `json:"users"`
	Failures []AnalyticsFailureRow `json:"failures"`
}

type AnalyticsKPI struct {
	ActiveUsers              int              `json:"activeUsers"`
	DAU                      int              `json:"dau"`
	WAU                      int              `json:"wau"`
	MAU                      int              `json:"mau"`
	GenerationTasks          int              `json:"generationTasks"`
	UpstreamRequests         int              `json:"upstreamRequests"`
	SuccessRate              float64          `json:"successRate"`
	P95DurationMs            int64            `json:"p95DurationMs"`
	CurrentQueuedTasks       int64            `json:"currentQueuedTasks"`
	Finance                  AnalyticsFinance `json:"finance"`
	TotalBalanceMicrocredits int64            `json:"totalBalanceMicrocredits"`
}

// 成功率在分母为 0 时为 null：没有请求或任务的日子不能画成 0%。
type AnalyticsTrendPoint struct {
	Day                  string   `json:"day"`
	Tasks                int      `json:"tasks"`
	Requests             int      `json:"requests"`
	ActiveUsers          int      `json:"activeUsers"`
	RequestSuccessRate   *float64 `json:"requestSuccessRate"`
	ConsumedMicrocredits int64    `json:"consumedMicrocredits"`
}

type AnalyticsModelRow struct {
	Model              string           `json:"model"`
	Capability         string           `json:"capability"`
	Tasks              int              `json:"tasks"`
	Requests           int              `json:"requests"`
	UniqueUsers        int              `json:"uniqueUsers"`
	TaskSuccessRate    *float64         `json:"taskSuccessRate"`
	RequestSuccessRate *float64         `json:"requestSuccessRate"`
	P50DurationMs      int64            `json:"p50DurationMs"`
	P95DurationMs      int64            `json:"p95DurationMs"`
	InputTokens        int64            `json:"inputTokens"`
	OutputTokens       int64            `json:"outputTokens"`
	CachedTokens       int64            `json:"cachedTokens"`
	UsageAvailable     bool             `json:"usageAvailable"`
	MediaCount         int              `json:"mediaCount"`
	VideoSeconds       int              `json:"videoSeconds"`
	Finance            AnalyticsFinance `json:"finance"`
}

type AnalyticsUserRow struct {
	UserID        string `json:"userId"`
	Name          string `json:"name"`
	ActiveDays    int    `json:"activeDays"`
	Tasks         int    `json:"tasks"`
	AgentMessages int    `json:"agentMessages"`
	CanvasDays    int    `json:"canvasDays"`
	Assets        int    `json:"assets"`
	Resources     int    `json:"resources"`
	CommonModel   string `json:"commonModel"`
}

type AnalyticsFailureRow struct {
	Type       string    `json:"type"`
	Model      string    `json:"model"`
	Count      int       `json:"count"`
	LastError  string    `json:"lastError"`
	LastSeenAt time.Time `json:"lastSeenAt"`
}

type APICallLogQuery struct {
	AnalyticsQuery
	RecordType string
	Keyword    string
	Status     string
	IDs        []string
	Page       int
	Limit      int
}

type APICallLogPage struct {
	Logs  []model.ApiCallLog `json:"logs"`
	Total int64              `json:"total"`
	Page  int                `json:"page"`
	Limit int                `json:"pageSize"`
}

type ModelPricingRequest struct {
	ChannelID              string `json:"channelId"`
	Model                  string `json:"model"`
	Capability             string `json:"capability"`
	Currency               string `json:"currency"`
	InputPerMillionMicros  int64  `json:"inputPerMillionMicros"`
	OutputPerMillionMicros int64  `json:"outputPerMillionMicros"`
	CachedPerMillionMicros int64  `json:"cachedPerMillionMicros"`
	PerRequestMicros       int64  `json:"perRequestMicros"`
	PerMediaMicros         int64  `json:"perMediaMicros"`
	PerVideoSecondMicros   int64  `json:"perVideoSecondMicros"`
}

const (
	analyticsScanBatchSize   = 2000
	analyticsDurationCap     = 50_000
	analyticsBillingChunkLen = 500
)

// boundedDurationSampler keeps exact samples up to analyticsDurationCap and
// switches to deterministic reservoir sampling beyond that bound so multi-month
// analytics never allocate unbounded duration slices.
type boundedDurationSampler struct {
	samples []int64
	seen    uint64
	state   uint64
}

func (b *boundedDurationSampler) add(ms int64) {
	b.seen++
	if len(b.samples) < analyticsDurationCap {
		b.samples = append(b.samples, ms)
		return
	}
	if b.state == 0 {
		b.state = 0x9e3779b97f4a7c15
	}
	// xorshift64*
	x := b.state
	x ^= x >> 12
	x ^= x << 25
	x ^= x >> 27
	b.state = x
	idx := (x * 2685821657736338717) % b.seen
	if idx < uint64(len(b.samples)) {
		b.samples[idx] = ms
	}
}

func (s *Service) AdminAnalytics(actor *model.User, query AnalyticsQuery) (*AnalyticsOverview, error) {
	return s.AdminAnalyticsContext(context.Background(), actor, query)
}

func (s *Service) AdminAnalyticsContext(ctx context.Context, actor *model.User, query AnalyticsQuery) (*AnalyticsOverview, error) {
	if err := s.RequireAdmin(actor); err != nil {
		return nil, err
	}
	filter := normalizeAnalyticsFilter(query)
	s.initReadCaches()
	key := analyticsCacheKey{
		fromUnix:   filter.From.Unix(),
		toUnix:     filter.To.Unix(),
		userID:     filter.UserID,
		model:      filter.Model,
		channelID:  filter.ChannelID,
		capability: filter.Capability,
	}
	return s.analyticsReadCache.Get(ctx, key, func(loadCtx context.Context) (*AnalyticsOverview, int, error) {
		overview, err := s.computeAdminAnalytics(loadCtx, filter)
		if err != nil {
			return nil, 0, err
		}
		approxBytes := 4096 + len(overview.Trend)*160 + len(overview.Models)*192 + len(overview.Users)*192 + len(overview.Failures)*160
		return overview, approxBytes, nil
	})
}

type analyticsFinanceLogKey struct {
	orderID   string
	userID    string
	channelID string
}

func lookupAnalyticsFinanceLog[T any](billable map[analyticsFinanceLogKey]T, order model.BillingOrder) (T, bool) {
	if value, exists := billable[analyticsFinanceLogKey{orderID: order.ID, userID: order.UserID, channelID: order.ChannelID}]; exists {
		return value, true
	}
	if teamID := strings.TrimSpace(order.TeamID); teamID != "" {
		if value, exists := billable[analyticsFinanceLogKey{orderID: order.ID, userID: model.TeamContentKey(teamID), channelID: order.ChannelID}]; exists {
			return value, true
		}
	}
	var zero T
	return zero, false
}

func (s *Service) computeAdminAnalytics(ctx context.Context, filter repository.AnalyticsFilter) (*AnalyticsOverview, error) {
	repo := s.repo.WithContext(ctx)
	activityFilter := filter
	rollingFrom := filter.To.AddDate(0, 0, -30)
	if rollingFrom.Before(activityFilter.From) {
		activityFilter.From = rollingFrom
	}
	widerRolling := activityFilter.From.Before(filter.From)
	creationFiltered := hasCreationDimensionFilter(filter)

	dauFrom := filter.To.AddDate(0, 0, -1)
	wauFrom := filter.To.AddDate(0, 0, -7)
	mauFrom := filter.To.AddDate(0, 0, -30)

	dauUsers := map[string]struct{}{}
	wauUsers := map[string]struct{}{}
	mauUsers := map[string]struct{}{}
	recordRollingUser := func(userID string, ts time.Time) {
		if userID == "" || !ts.Before(filter.To) {
			return
		}
		if !ts.Before(mauFrom) {
			mauUsers[userID] = struct{}{}
			if !ts.Before(wauFrom) {
				wauUsers[userID] = struct{}{}
				if !ts.Before(dauFrom) {
					dauUsers[userID] = struct{}{}
				}
			}
		}
	}

	points := map[string]*AnalyticsTrendPoint{}
	for day := time.Date(filter.From.Year(), filter.From.Month(), filter.From.Day(), 0, 0, 0, 0, time.UTC); day.Before(filter.To); day = day.AddDate(0, 0, 1) {
		key := day.Format("2006-01-02")
		points[key] = &AnalyticsTrendPoint{Day: key}
	}
	requestTotalsByDay := map[string]int{}
	requestSuccessByDay := map[string]int{}
	activeByDay := map[string]map[string]struct{}{}
	recordDayUser := func(day, userID string) {
		if activeByDay[day] == nil {
			activeByDay[day] = map[string]struct{}{}
		}
		activeByDay[day][userID] = struct{}{}
	}

	type modelAccumulator struct {
		row            AnalyticsModelRow
		users          map[string]struct{}
		taskSuccess    int
		taskTotal      int
		requestSuccess int
		requestTotal   int
		durations      boundedDurationSampler
	}
	modelItems := map[string]*modelAccumulator{}
	getModel := func(modelName, capability string) *modelAccumulator {
		if modelName == "" {
			modelName = "未识别"
		}
		key := modelName + "\x00" + capability
		if modelItems[key] == nil {
			modelItems[key] = &modelAccumulator{row: AnalyticsModelRow{Model: modelName, Capability: capability}, users: map[string]struct{}{}}
		}
		return modelItems[key]
	}

	userRows := map[string]*AnalyticsUserRow{}
	userModels := map[string]map[string]int{}
	userActiveDays := map[string]map[string]struct{}{}
	getUserRow := func(userID string) *AnalyticsUserRow {
		if userRows[userID] == nil {
			userRows[userID] = &AnalyticsUserRow{UserID: userID}
		}
		return userRows[userID]
	}

	failureItems := map[string]*AnalyticsFailureRow{}
	activeUsers := map[string]struct{}{}
	knownUserIDs := map[string]struct{}{}
	var globalDurations boundedDurationSampler
	var totalTasks, totalRequests, reqSucceeded, reqFailed int

	var windowLoggedTasks, rollingLoggedTasks map[string]struct{}
	if filter.ChannelID != "" {
		windowLoggedTasks = map[string]struct{}{}
		rollingLoggedTasks = map[string]struct{}{}
	}

	type financeLogCandidate struct {
		id         string
		model      string
		capability string
		createdAt  time.Time
	}
	billableByOrder := map[analyticsFinanceLogKey]financeLogCandidate{}
	billableOrderIDSet := map[string]struct{}{}

	logScanFilter := filter
	if widerRolling {
		logScanFilter = activityFilter
	}
	if err := repo.ScanAnalyticsAPICallLogs(logScanFilter, analyticsScanBatchSize, func(batch []model.ApiCallLog) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, entry := range batch {
			inWindow := !entry.CreatedAt.Before(filter.From)
			if filter.ChannelID != "" && entry.TaskID != "" {
				rollingLoggedTasks[entry.TaskID] = struct{}{}
				if inWindow {
					windowLoggedTasks[entry.TaskID] = struct{}{}
				}
			}
			if entry.RequestKind == "create" {
				recordRollingUser(entry.UserID, entry.CreatedAt)
			}
			if !inWindow {
				continue
			}
			if entry.Billable && entry.BillingOrderID != "" && isAnalyticsBillableKind(entry.RequestKind) {
				key := analyticsFinanceLogKey{orderID: entry.BillingOrderID, userID: entry.UserID, channelID: entry.ChannelID}
				prev, exists := billableByOrder[key]
				if !exists || entry.CreatedAt.Before(prev.createdAt) || (entry.CreatedAt.Equal(prev.createdAt) && entry.ID < prev.id) {
					billableByOrder[key] = financeLogCandidate{
						id:         entry.ID,
						model:      entry.Model,
						capability: entry.Capability,
						createdAt:  entry.CreatedAt,
					}
					billableOrderIDSet[entry.BillingOrderID] = struct{}{}
				}
			}
			if entry.RequestKind != "create" {
				continue
			}
			totalRequests++
			activeUsers[entry.UserID] = struct{}{}
			knownUserIDs[entry.UserID] = struct{}{}
			globalDurations.add(entry.DurationMs)
			switch entry.Status {
			case model.ApiCallStatusSucceeded:
				reqSucceeded++
			case model.ApiCallStatusFailed:
				reqFailed++
			}
			day := entry.CreatedAt.UTC().Format("2006-01-02")
			if point := points[day]; point != nil {
				point.Requests++
				switch entry.Status {
				case model.ApiCallStatusSucceeded:
					requestTotalsByDay[day]++
					requestSuccessByDay[day]++
				case model.ApiCallStatusFailed:
					requestTotalsByDay[day]++
				}
				recordDayUser(day, entry.UserID)
			}
			item := getModel(entry.Model, entry.Capability)
			item.row.Requests++
			item.users[entry.UserID] = struct{}{}
			item.durations.add(entry.DurationMs)
			switch entry.Status {
			case model.ApiCallStatusSucceeded:
				item.requestTotal++
				item.requestSuccess++
			case model.ApiCallStatusFailed:
				item.requestTotal++
			}
			if entry.UsageAvailable {
				item.row.UsageAvailable = true
				item.row.InputTokens += entry.InputTokens
				item.row.OutputTokens += entry.OutputTokens
				item.row.CachedTokens += entry.CachedTokens
			}
			item.row.MediaCount += entry.MediaCount
			item.row.VideoSeconds += entry.VideoSeconds
			if creationFiltered {
				getUserRow(entry.UserID)
				if userActiveDays[entry.UserID] == nil {
					userActiveDays[entry.UserID] = map[string]struct{}{}
				}
				userActiveDays[entry.UserID][day] = struct{}{}
			}
			if entry.Status == model.ApiCallStatusFailed {
				typeName := classifyAPICallError(entry)
				modelName := firstNonEmpty(entry.Model, "未识别")
				fKey := typeName + "\x00" + modelName
				if failureItems[fKey] == nil {
					failureItems[fKey] = &AnalyticsFailureRow{Type: typeName, Model: modelName}
				}
				fItem := failureItems[fKey]
				fItem.Count++
				if entry.CreatedAt.After(fItem.LastSeenAt) {
					fItem.LastSeenAt = entry.CreatedAt
					fItem.LastError = truncateRunes(entry.Error, 180)
				}
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}

	if err := repo.ScanAnalyticsTasks(activityFilter, analyticsScanBatchSize, func(batch []model.Task) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, task := range batch {
			inWindow := !task.CreatedAt.Before(filter.From)
			if filter.ChannelID != "" {
				if widerRolling {
					if _, ok := rollingLoggedTasks[task.ID]; !ok {
						continue
					}
				} else if _, ok := windowLoggedTasks[task.ID]; !ok {
					continue
				}
			}
			recordRollingUser(task.UserID, task.CreatedAt)
			if !inWindow {
				continue
			}
			if filter.ChannelID != "" {
				if _, ok := windowLoggedTasks[task.ID]; !ok {
					continue
				}
			}
			totalTasks++
			activeUsers[task.UserID] = struct{}{}
			knownUserIDs[task.UserID] = struct{}{}
			day := task.CreatedAt.UTC().Format("2006-01-02")
			if point := points[day]; point != nil {
				point.Tasks++
				recordDayUser(day, task.UserID)
			}
			capability := capabilityFromTaskType(task.Type)
			item := getModel(task.Model, capability)
			item.row.Tasks++
			item.users[task.UserID] = struct{}{}
			if task.Status != model.TaskStatusCancelled {
				item.taskTotal++
				if task.Status == model.TaskStatusSucceeded {
					item.taskSuccess++
				}
			}
			getUserRow(task.UserID).Tasks++
			if userModels[task.UserID] == nil {
				userModels[task.UserID] = map[string]int{}
			}
			userModels[task.UserID][task.Model]++
		}
		return nil
	}); err != nil {
		return nil, err
	}

	if !creationFiltered {
		if err := repo.ScanAnalyticsActivities(activityFilter, func(activities []model.UserDailyActivity) error {
			for _, activity := range activities {
				if !meaningfulActivity(activity) {
					continue
				}
				recordRollingUser(activity.UserID, activity.Day)
				if activity.Day.Before(filter.From) || !activity.Day.Before(filter.To) {
					continue
				}
				activeUsers[activity.UserID] = struct{}{}
				knownUserIDs[activity.UserID] = struct{}{}
				day := activity.Day.UTC().Format("2006-01-02")
				if points[day] != nil {
					recordDayUser(day, activity.UserID)
				}
				row := getUserRow(activity.UserID)
				row.ActiveDays++
				row.AgentMessages += activity.AgentMessageCount
				if activity.CanvasActive {
					row.CanvasDays++
				}
				row.Assets += activity.AssetCount
				row.Resources += activity.ResourceCount
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}

	userIDs := make([]string, 0, len(knownUserIDs))
	for userID := range knownUserIDs {
		userIDs = append(userIDs, userID)
	}
	users, err := repo.AnalyticsUsersByIDs(userIDs)
	if err != nil {
		return nil, err
	}
	names := make(map[string]string, len(users))
	for _, user := range users {
		names[user.ID] = firstNonEmpty(user.DisplayName, user.Username)
	}
	totalBalance, err := repo.TotalCreditBalance()
	if err != nil {
		return nil, err
	}
	queued, err := repo.CurrentQueuedTaskCount()
	if err != nil {
		return nil, err
	}

	result := &AnalyticsOverview{
		From:     filter.From,
		To:       filter.To,
		Trend:    make([]AnalyticsTrendPoint, 0, len(points)),
		Models:   make([]AnalyticsModelRow, 0, len(modelItems)),
		Users:    make([]AnalyticsUserRow, 0, len(userRows)),
		Failures: make([]AnalyticsFailureRow, 0, len(failureItems)),
	}
	result.KPI.GenerationTasks = totalTasks
	result.KPI.UpstreamRequests = totalRequests
	result.KPI.SuccessRate = ratio(reqSucceeded, reqSucceeded+reqFailed)
	result.KPI.ActiveUsers = len(activeUsers)
	result.KPI.DAU = len(dauUsers)
	result.KPI.WAU = len(wauUsers)
	result.KPI.MAU = len(mauUsers)
	result.KPI.P95DurationMs = percentile(globalDurations.samples, 0.95)
	result.KPI.TotalBalanceMicrocredits = totalBalance
	result.KPI.CurrentQueuedTasks = queued

	dayKeys := make([]string, 0, len(points))
	for key := range points {
		dayKeys = append(dayKeys, key)
	}
	sort.Strings(dayKeys)
	for _, key := range dayKeys {
		point := points[key]
		point.ActiveUsers = len(activeByDay[key])
		point.RequestSuccessRate = optionalRatio(requestSuccessByDay[key], requestTotalsByDay[key])
		result.Trend = append(result.Trend, *point)
	}
	for _, item := range modelItems {
		item.row.UniqueUsers = len(item.users)
		item.row.TaskSuccessRate = optionalRatio(item.taskSuccess, item.taskTotal)
		item.row.RequestSuccessRate = optionalRatio(item.requestSuccess, item.requestTotal)
		item.row.P50DurationMs = percentile(item.durations.samples, 0.5)
		item.row.P95DurationMs = percentile(item.durations.samples, 0.95)
		result.Models = append(result.Models, item.row)
	}
	sort.Slice(result.Models, func(i, j int) bool {
		if result.Models[i].Tasks == result.Models[j].Tasks {
			return result.Models[i].Requests > result.Models[j].Requests
		}
		return result.Models[i].Tasks > result.Models[j].Tasks
	})
	if creationFiltered {
		for userID, days := range userActiveDays {
			getUserRow(userID).ActiveDays = len(days)
		}
	}
	for userID, row := range userRows {
		row.Name = firstNonEmpty(names[userID], userID)
		bestCount := 0
		for modelName, count := range userModels[userID] {
			if modelName != "" && count > bestCount {
				row.CommonModel, bestCount = modelName, count
			}
		}
		result.Users = append(result.Users, *row)
	}
	sort.Slice(result.Users, func(i, j int) bool {
		if result.Users[i].Tasks == result.Users[j].Tasks {
			return result.Users[i].ActiveDays > result.Users[j].ActiveDays
		}
		return result.Users[i].Tasks > result.Users[j].Tasks
	})
	for _, item := range failureItems {
		result.Failures = append(result.Failures, *item)
	}
	sort.Slice(result.Failures, func(i, j int) bool { return result.Failures[i].Count > result.Failures[j].Count })

	if len(billableOrderIDSet) > 0 {
		orderIDs := make([]string, 0, len(billableOrderIDSet))
		for id := range billableOrderIDSet {
			orderIDs = append(orderIDs, id)
		}
		seenLogIDs := make(map[string]struct{}, len(orderIDs))
		for start := 0; start < len(orderIDs); start += analyticsBillingChunkLen {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			end := min(start+analyticsBillingChunkLen, len(orderIDs))
			orders, err := repo.SettledBillingOrderFinanceByIDs(orderIDs[start:end])
			if err != nil {
				return nil, err
			}
			if len(orders) == 0 {
				continue
			}
			chunkRecords := make(map[string]analyticsFinancialRecord, len(orders))
			for _, order := range orders {
				if order.Status != model.BillingStatusSettled {
					continue
				}
				candidate, exists := lookupAnalyticsFinanceLog(billableByOrder, order)
				if !exists {
					continue
				}
				if _, dup := seenLogIDs[candidate.id]; dup {
					continue
				}
				seenLogIDs[candidate.id] = struct{}{}
				cost, err := billingCreditCost(order)
				if err != nil {
					return nil, err
				}
				chunkRecords[candidate.id] = analyticsFinancialRecord{
					Log: model.ApiCallLog{
						ID:         candidate.id,
						Model:      candidate.model,
						Capability: candidate.capability,
						CreatedAt:  candidate.createdAt,
					},
					Revenue: order.ActualAmountMicrocredits,
					Cost:    cost,
				}
			}
			if len(chunkRecords) > 0 {
				applyAnalyticsFinance(result, chunkRecords)
			}
		}
	}
	return result, nil
}

func isAnalyticsBillableKind(requestKind string) bool {
	switch requestKind {
	case "poll", "download", "upload", "workflow-schema", "cancel-query", "cancel":
		return false
	default:
		return true
	}
}

var _ = repository.AnalyticsFilter{}

func (s *Service) AdminModelPricings(actor *model.User) ([]model.ModelPricing, error) {
	if err := s.RequireAdmin(actor); err != nil {
		return nil, err
	}
	return s.repo.ModelPricings()
}

func (s *Service) SaveModelPricing(actor *model.User, id string, req ModelPricingRequest) (*model.ModelPricing, error) {
	if err := s.RequireAdmin(actor); err != nil {
		return nil, err
	}
	req.Model = strings.TrimSpace(req.Model)
	req.Capability = normalizeCapability(req.Capability)
	req.Currency = strings.ToUpper(strings.TrimSpace(req.Currency))
	if req.Model == "" || req.Capability == "" {
		return nil, BadAuthRequest("请填写模型并选择能力类型")
	}
	if req.Currency == "" {
		req.Currency = "USD"
	}
	if len(req.Currency) > 12 || hasNegativePricing(req) {
		return nil, BadAuthRequest("价格配置格式无效")
	}
	pricing := &model.ModelPricing{ID: newID(), CreatedAt: time.Now()}
	if id != "" {
		current, err := s.repo.ModelPricingByID(id)
		if err != nil {
			return nil, err
		}
		pricing = current
	}
	pricing.ChannelID = strings.TrimSpace(req.ChannelID)
	pricing.Model = req.Model
	pricing.Capability = req.Capability
	pricing.Currency = req.Currency
	pricing.InputPerMillionMicros = req.InputPerMillionMicros
	pricing.OutputPerMillionMicros = req.OutputPerMillionMicros
	pricing.CachedPerMillionMicros = req.CachedPerMillionMicros
	pricing.PerRequestMicros = req.PerRequestMicros
	pricing.PerMediaMicros = req.PerMediaMicros
	pricing.PerVideoSecondMicros = req.PerVideoSecondMicros
	pricing.UpdatedAt = time.Now()
	if err := s.repo.Save(pricing); err != nil {
		return nil, err
	}
	return pricing, nil
}

func (s *Service) DeleteModelPricing(actor *model.User, id string) error {
	if err := s.RequireAdmin(actor); err != nil {
		return err
	}
	return s.repo.DeleteModelPricing(id)
}

func hasNegativePricing(req ModelPricingRequest) bool {
	return req.InputPerMillionMicros < 0 || req.OutputPerMillionMicros < 0 || req.CachedPerMillionMicros < 0 || req.PerRequestMicros < 0 || req.PerMediaMicros < 0 || req.PerVideoSecondMicros < 0
}

func (s *Service) recordActivity(userID string, event string, count int) {
	if err := s.repo.RecordUserActivity(userID, event, count, time.Now()); err != nil {
		log.Printf("record user activity failed: event=%s count=%d error=%v", event, count, err)
	}
}
