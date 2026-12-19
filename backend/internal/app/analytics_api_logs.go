// 管理后台的 API 调用日志：分页、详情、CSV 导出、媒体预览与上游响应摘要补全。
//
// 日志只保存脱敏后的请求摘要；上游响应体中的媒体通过资源访问合同读取，不暴露原始地址。

package app

import (
	"bytes"
	"context"
	"encoding/csv"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"yingce/backend/internal/assets"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

func (s *Service) AdminAPICallLogs(actor *model.User, query APICallLogQuery) (*APICallLogPage, error) {
	return s.AdminAPICallLogsContext(context.Background(), actor, query)
}

func (s *Service) AdminAPICallLogsContext(ctx context.Context, actor *model.User, query APICallLogQuery) (*APICallLogPage, error) {
	if err := s.RequireAdmin(actor); err != nil {
		return nil, err
	}
	if query.RecordType != "" && query.RecordType != "request" && query.RecordType != "download" && query.RecordType != "all" {
		return nil, BadAuthRequest("请求明细类型无效")
	}
	filter := normalizeAnalyticsFilter(query.AnalyticsQuery)
	repo := s.repo.WithContext(ctx)
	logs, total, err := repo.QueryAPICallLogs(repository.APICallLogFilter{AnalyticsFilter: filter, RecordType: query.RecordType, Keyword: query.Keyword, Status: query.Status, Page: query.Page, Limit: query.Limit})
	if err != nil {
		return nil, err
	}
	if err := s.decorateAPICallLogsWithRepo(repo, logs); err != nil {
		return nil, err
	}
	for index := range logs {
		// 原始报文只允许通过详情接口按单条读取。
		logs[index].RequestBody = ""
		logs[index].ResponseBody = ""
	}
	page, limit := query.Page, query.Limit
	if page <= 0 {
		page = 1
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	return &APICallLogPage{Logs: logs, Total: total, Page: page, Limit: limit}, nil
}

func (s *Service) decorateAPICallLogs(logs []model.ApiCallLog) error {
	return s.decorateAPICallLogsWithRepo(s.repo, logs)
}

func (s *Service) decorateAPICallLogsWithRepo(repo *repository.Repository, logs []model.ApiCallLog) error {
	if err := s.decorateAPICallLogSummariesWithRepo(repo, logs); err != nil {
		return err
	}
	logsByTask := make(map[string][]int)
	for index, log := range logs {
		if log.TaskID != "" && (log.Capability == "image" || log.Capability == "video" || log.Capability == "audio") {
			logsByTask[log.TaskID] = append(logsByTask[log.TaskID], index)
		}
	}
	tasks, err := repo.APICallLogTasks(slices.Collect(maps.Keys(logsByTask)))
	if err != nil {
		return err
	}
	logsByResource := make(map[string][]int)
	for _, task := range tasks {
		previewURL, previewKind := taskMediaPreview(task.ResultJSON, task.Type)
		resourceID := canvasResourceID(previewURL)
		for _, index := range logsByTask[task.ID] {
			log := &logs[index]
			if log.UserID == "" || log.UserID != task.UserID {
				continue
			}
			log.TaskStatus = task.Status
			log.MediaStage = task.MediaStage
			if resourceID != "" {
				log.MediaPreviewURL = "/api/admin/api-logs/" + log.ID + "/media"
				log.MediaPreviewKind = previewKind
				if log.Capability == "image" || log.Capability == "video" {
					logsByResource[resourceID] = append(logsByResource[resourceID], index)
				}
			} else if strings.HasPrefix(previewURL, "https://") || strings.HasPrefix(previewURL, "http://") {
				log.MediaPreviewURL = previewURL
				log.MediaPreviewKind = previewKind
			}
		}
	}
	resources, err := repo.ResourcesByIDs(slices.Collect(maps.Keys(logsByResource)))
	if err != nil {
		return err
	}
	for _, resource := range resources {
		if resource.Width <= 0 || resource.Height <= 0 {
			continue
		}
		for _, index := range logsByResource[resource.ID] {
			if logs[index].UserID == resource.UserID {
				logs[index].MediaWidth = resource.Width
				logs[index].MediaHeight = resource.Height
			}
		}
	}
	return nil
}

func (s *Service) decorateAPICallLogSummaries(logs []model.ApiCallLog) error {
	return s.decorateAPICallLogSummariesWithRepo(s.repo, logs)
}

func (s *Service) decorateAPICallLogSummariesWithRepo(repo *repository.Repository, logs []model.ApiCallLog) error {
	// 历史日志允许读取逻辑删除渠道的名称，但不读取或返回渠道密钥。
	channels, err := repo.HistoricalSystemChannelReferences()
	if err != nil {
		return err
	}
	channelNames := make(map[string]string, len(channels))
	for _, channel := range channels {
		channelNames[channel.ID] = channel.Name
	}
	userIDs := make([]string, 0, len(logs))
	seenUserIDs := make(map[string]struct{}, len(logs))
	for _, log := range logs {
		if log.UserID != "" {
			if _, exists := seenUserIDs[log.UserID]; !exists {
				seenUserIDs[log.UserID] = struct{}{}
				userIDs = append(userIDs, log.UserID)
			}
		}
	}
	users, err := repo.AnalyticsUsersByIDs(userIDs)
	if err != nil {
		return err
	}
	userByID := make(map[string]model.User, len(users))
	for _, user := range users {
		userByID[user.ID] = user
	}
	billingOrderIDs := make([]string, 0, len(logs))
	seenBillingOrderIDs := make(map[string]struct{}, len(logs))
	for _, log := range logs {
		if log.Billable && log.BillingOrderID != "" {
			if _, exists := seenBillingOrderIDs[log.BillingOrderID]; !exists {
				seenBillingOrderIDs[log.BillingOrderID] = struct{}{}
				billingOrderIDs = append(billingOrderIDs, log.BillingOrderID)
			}
		}
	}
	billingOrderByID, err := repo.BillingOrdersByIDs(billingOrderIDs)
	if err != nil {
		return err
	}
	for index := range logs {
		if logs[index].StartedAt.IsZero() {
			logs[index].StartedAt = logs[index].CreatedAt
		}
		if logs[index].ChannelID == "" {
			logs[index].ChannelName = "自定义渠道"
		} else if name := channelNames[logs[index].ChannelID]; name != "" {
			logs[index].ChannelName = name
		} else {
			logs[index].ChannelName = "已删除渠道"
		}
		if user, exists := userByID[logs[index].UserID]; exists {
			logs[index].UserDisplayName = user.DisplayName
			logs[index].UserAccount = user.Username
		}
		if logs[index].Billable {
			teamID, isTeam := model.TeamIDFromContentKey(logs[index].UserID)
			if order, exists := billingOrderByID[logs[index].BillingOrderID]; exists && (order.UserID == logs[index].UserID || (isTeam && order.TeamID == teamID)) {
				logs[index].BillingAvailable = true
				logs[index].BillingStatus = order.Status
				if order.ChannelID == logs[index].ChannelID {
					logs[index].CreditCostConfigured = order.CostPricing.Configured
					cost, costErr := billingCreditCost(order)
					if costErr != nil {
						return costErr
					}
					logs[index].CreditCostMicrocredits = cost
				}
				// 预授权与实收分列：只有已结算订单才有实收，其余状态不能把预授权额当成扣费额。
				logs[index].BillingReservedAmount = order.ReservedAmountMicrocredits
				if order.Status == model.BillingStatusSettled {
					settled := order.ActualAmountMicrocredits
					logs[index].BillingSettledAmount = &settled
				}
			}
		}
	}
	return nil
}

// 管理员媒体读取必须同时校验日志、任务和资源归属，不能绕过用户资源边界按资源 ID 任意读取。
func (s *Service) OpenAdminAPICallLogMediaRange(actor *model.User, logID string, rangeHeader string) (*ResourceStream, error) {
	userID, resource, err := s.adminAPICallLogMediaResource(actor, logID)
	if err != nil {
		return nil, err
	}
	return s.openResourceRange(userID, resource, rangeHeader)
}

func (s *Service) PrepareAdminAPICallLogMediaDelivery(actor *model.User, logID string, options ResourceAccessOptions, rangeHeader string) (*ResourceDelivery, error) {
	userID, resource, err := s.adminAPICallLogMediaResource(actor, logID)
	if err != nil {
		return nil, err
	}
	if options.Purpose == "" {
		options.Purpose = assets.PurposeDisplay
	}
	return s.prepareResourceDelivery(userID, resource, options, rangeHeader)
}

func (s *Service) adminAPICallLogMediaResource(actor *model.User, logID string) (string, *model.Resource, error) {
	if err := s.RequireAdmin(actor); err != nil {
		return "", nil, err
	}
	log, err := s.repo.APICallLog(strings.TrimSpace(logID))
	if err != nil {
		return "", nil, err
	}
	if log.TaskID == "" || (log.Capability != "image" && log.Capability != "video") {
		return "", nil, BadAuthRequest("该请求没有可预览媒体")
	}
	task, err := s.repo.Task(log.TaskID)
	if err != nil {
		return "", nil, err
	}
	if task.UserID != log.UserID {
		return "", nil, BadAuthRequest("请求与媒体归属不一致")
	}
	previewURL, _ := taskMediaPreview(task.ResultJSON, task.Type)
	resourceID := canvasResourceID(previewURL)
	if resourceID == "" {
		return "", nil, BadAuthRequest("该请求没有已持久化媒体")
	}
	resource, err := s.repo.ResourceForUser(log.UserID, resourceID)
	if err != nil {
		return "", nil, err
	}
	return log.UserID, resource, nil
}

func (s *Service) AdminAPICallLog(actor *model.User, id string) (*model.ApiCallLog, error) {
	if err := s.RequireAdmin(actor); err != nil {
		return nil, err
	}
	log, err := s.repo.APICallLog(strings.TrimSpace(id))
	if err != nil {
		return nil, err
	}
	logs := []model.ApiCallLog{*log}
	if err := s.decorateAPICallLogs(logs); err != nil {
		return nil, err
	}
	if err := s.decorateAPILogGeneration(&logs[0]); err != nil {
		return nil, err
	}
	return &logs[0], nil
}

func (s *Service) AdminAPICallLogsCSV(actor *model.User, query APICallLogQuery) ([]byte, error) {
	return s.AdminAPICallLogsCSVContext(context.Background(), actor, query)
}

func (s *Service) AdminAPICallLogsCSVContext(ctx context.Context, actor *model.User, query APICallLogQuery) ([]byte, error) {
	if err := s.RequireAdmin(actor); err != nil {
		return nil, err
	}
	if query.RecordType != "" && query.RecordType != "request" && query.RecordType != "download" && query.RecordType != "all" {
		return nil, BadAuthRequest("请求明细类型无效")
	}
	filter := normalizeAnalyticsFilter(query.AnalyticsQuery)
	ids := uniqueNonEmpty(query.IDs)
	if len(query.IDs) > 0 && len(ids) == 0 {
		return nil, BadAuthRequest("请选择要导出的请求明细")
	}
	if len(ids) > 200 {
		return nil, BadAuthRequest("单次最多导出 200 条已选请求明细")
	}
	repo := s.repo.WithContext(ctx)
	logs, err := repo.ExportAPICallLogs(repository.APICallLogFilter{AnalyticsFilter: filter, RecordType: query.RecordType, Keyword: query.Keyword, Status: query.Status, IDs: ids}, 10_000)
	if err != nil {
		return nil, err
	}
	if err := s.decorateAPICallLogSummariesWithRepo(repo, logs); err != nil {
		return nil, err
	}
	var buffer bytes.Buffer
	buffer.WriteString("\xEF\xBB\xBF")
	writer := csv.NewWriter(&buffer)
	_ = writer.Write([]string{"时间", "用户", "用户账号", "渠道", "模型", "能力", "状态", "轮询次数", "耗时毫秒", "输入Token", "输出Token", "缓存Token", "预授权(微积分)", "实收(微积分)", "积分计费状态", "成本价格(微积分)", "上游估算费用(微单位)", "币种", "错误码", "错误", "协议插件 ID", "协议插件名称", "协议插件版本", "Provider ID"})
	for _, log := range logs {
		startedAt := log.StartedAt
		if startedAt.IsZero() {
			startedAt = log.CreatedAt
		}
		reservedAmount, settledAmount, billingStatus := "", "", ""
		if log.BillingAvailable {
			reservedAmount = strconv.FormatInt(log.BillingReservedAmount, 10)
			if log.BillingSettledAmount != nil {
				settledAmount = strconv.FormatInt(*log.BillingSettledAmount, 10)
			}
			billingStatus = string(log.BillingStatus)
		}
		upstreamCost := ""
		creditCost := ""
		if log.CreditCostMicrocredits != nil {
			creditCost = strconv.FormatInt(*log.CreditCostMicrocredits, 10)
		}
		if log.CostAvailable {
			upstreamCost = strconv.FormatInt(log.EstimatedCostMicros, 10)
		}
		_ = writer.Write([]string{startedAt.UTC().Format(time.RFC3339), csvSafeCell(log.UserDisplayName), csvSafeCell(log.UserAccount), csvSafeCell(log.ChannelName), csvSafeCell(log.Model), csvSafeCell(log.Capability), string(log.Status), strconv.Itoa(log.PollCount), strconv.FormatInt(log.DurationMs, 10), strconv.FormatInt(log.InputTokens, 10), strconv.FormatInt(log.OutputTokens, 10), strconv.FormatInt(log.CachedTokens, 10), reservedAmount, settledAmount, csvSafeCell(billingStatus), creditCost, upstreamCost, csvSafeCell(log.Currency), csvSafeCell(log.ErrorCode), csvSafeCell(log.Error), csvSafeCell(log.ProtocolPluginID), csvSafeCell(log.ProtocolPluginName), csvSafeCell(log.ProtocolPluginVersion), csvSafeCell(log.ProtocolProviderID)})
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func csvSafeCell(value string) string {
	if value == "" {
		return ""
	}
	switch value[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + value
	default:
		return value
	}
}

const maxAnalyticsCSVExportRows = 100_000

func (s *Service) AdminAnalyticsCSV(actor *model.User, query AnalyticsQuery) ([]byte, error) {
	return s.AdminAnalyticsCSVContext(context.Background(), actor, query)
}

func (s *Service) AdminAnalyticsCSVContext(ctx context.Context, actor *model.User, query AnalyticsQuery) ([]byte, error) {
	if err := s.RequireAdmin(actor); err != nil {
		return nil, err
	}
	filter := normalizeAnalyticsFilter(query)
	type financeLogKey struct {
		orderID   string
		userID    string
		channelID string
	}
	type firstLog struct {
		id        string
		createdAt time.Time
	}
	billableByOrder := map[financeLogKey]firstLog{}
	orderIDSet := map[string]struct{}{}
	exportedLogs := make([]model.ApiCallLog, 0, analyticsScanBatchSize)
	if err := s.repo.WithContext(ctx).ScanAnalyticsAPICallLogs(filter, analyticsScanBatchSize, func(batch []model.ApiCallLog) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(exportedLogs)+len(batch) > maxAnalyticsCSVExportRows {
			return BadAuthRequest("单次导出明细超过 100000 条上限，请缩小时间范围或筛选条件")
		}
		for _, entry := range batch {
			exportedLogs = append(exportedLogs, entry)
			if !entry.Billable || entry.BillingOrderID == "" || !isAnalyticsBillableKind(entry.RequestKind) {
				continue
			}
			key := financeLogKey{orderID: entry.BillingOrderID, userID: entry.UserID, channelID: entry.ChannelID}
			prev, exists := billableByOrder[key]
			if !exists || entry.CreatedAt.Before(prev.createdAt) || (entry.CreatedAt.Equal(prev.createdAt) && entry.ID < prev.id) {
				billableByOrder[key] = firstLog{id: entry.ID, createdAt: entry.CreatedAt}
				orderIDSet[entry.BillingOrderID] = struct{}{}
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	records := make(map[string]analyticsFinancialRecord, len(orderIDSet))
	if len(orderIDSet) > 0 {
		orderIDs := make([]string, 0, len(orderIDSet))
		for id := range orderIDSet {
			orderIDs = append(orderIDs, id)
		}
		for start := 0; start < len(orderIDs); start += analyticsBillingChunkLen {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			end := min(start+analyticsBillingChunkLen, len(orderIDs))
			orders, err := s.repo.WithContext(ctx).BillingOrdersByIDs(orderIDs[start:end])
			if err != nil {
				return nil, err
			}
			for _, order := range orders {
				if order.Status != model.BillingStatusSettled {
					continue
				}
				entry, exists := billableByOrder[financeLogKey{orderID: order.ID, userID: order.UserID, channelID: order.ChannelID}]
				if !exists {
					continue
				}
				cost, err := billingCreditCost(order)
				if err != nil {
					return nil, err
				}
				records[entry.id] = analyticsFinancialRecord{Revenue: order.ActualAmountMicrocredits, Cost: cost}
			}
		}
	}
	var buffer bytes.Buffer
	buffer.WriteString("\xEF\xBB\xBF")
	writer := csv.NewWriter(&buffer)
	_ = writer.Write([]string{"时间", "用户ID", "渠道ID", "任务ID", "能力", "请求阶段", "模型", "状态", "状态码", "耗时毫秒", "输入Token", "输出Token", "缓存Token", "媒体数量", "视频秒数", "收入(微积分)", "成本(微积分)", "利润(微积分)", "错误类型"})
	for _, log := range exportedLogs {
		revenue, cost, profit := "", "", ""
		if record, exists := records[log.ID]; exists {
			revenue = strconv.FormatInt(record.Revenue, 10)
			if record.Cost != nil {
				cost = strconv.FormatInt(*record.Cost, 10)
				profit = strconv.FormatInt(record.Revenue-*record.Cost, 10)
			}
		}
		inputTokens, outputTokens, cachedTokens := "", "", ""
		if log.UsageAvailable {
			inputTokens = strconv.FormatInt(log.InputTokens, 10)
			outputTokens = strconv.FormatInt(log.OutputTokens, 10)
			cachedTokens = strconv.FormatInt(log.CachedTokens, 10)
		}
		_ = writer.Write([]string{log.CreatedAt.Format(time.RFC3339), csvSafeCell(log.UserID), csvSafeCell(log.ChannelID), csvSafeCell(log.TaskID), csvSafeCell(log.Capability), csvSafeCell(log.RequestKind), csvSafeCell(log.Model), string(log.Status), strconv.Itoa(log.StatusCode), strconv.FormatInt(log.DurationMs, 10), inputTokens, outputTokens, cachedTokens, strconv.Itoa(log.MediaCount), strconv.Itoa(log.VideoSeconds), revenue, cost, profit, csvSafeCell(classifyAPICallError(log))})
	}
	writer.Flush()
	return buffer.Bytes(), writer.Error()
}
