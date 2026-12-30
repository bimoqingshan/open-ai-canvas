package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

const (
	providerTaskRecoveryLeaseDuration = 10 * time.Minute
	maxAdminBatchRecoveryIDs          = 100
	adminBatchRecoveryWorkers         = 4
)

type ProviderTaskQueryResult struct {
	Task           *model.Task `json:"task"`
	ProviderStatus string      `json:"providerStatus"`
	Recovered      bool        `json:"recovered"`
	BillingSettled bool        `json:"billingSettled"`
	Error          string      `json:"error,omitempty"`
}

type ProviderTaskRecoveryItem struct {
	LogID          string `json:"logId"`
	Recovered      bool   `json:"recovered"`
	ProviderStatus string `json:"providerStatus,omitempty"`
	Error          string `json:"error,omitempty"`
}

type ProviderTaskRecoveryBatchResult struct {
	Items   []ProviderTaskRecoveryItem `json:"items"`
	Success int                        `json:"success"`
	Failed  int                        `json:"failed"`
	Skipped int                        `json:"skipped"`
}

func (s *Service) QueryFailedVideoTask(ctx context.Context, userID string, taskID string) (*ProviderTaskQueryResult, error) {
	task, err := s.repo.TaskForUser(strings.TrimSpace(userID), strings.TrimSpace(taskID))
	if err != nil {
		return nil, err
	}
	return s.queryFailedVideoTask(ctx, task, strings.TrimSpace(userID))
}

func (s *Service) AdminQueryFailedVideoTask(ctx context.Context, actor *model.User, logID string, requestedProviderID string) (result *ProviderTaskQueryResult, returnErr error) {
	if err := s.RequireAdmin(actor); err != nil {
		return nil, err
	}
	log, err := s.repo.APICallLog(strings.TrimSpace(logID))
	if err != nil {
		return nil, err
	}
	var task *model.Task
	defer func() {
		metadata := map[string]any{
			"apiCallLogId":              log.ID,
			"taskId":                    log.TaskID,
			"suppliedProviderRequestId": strings.TrimSpace(requestedProviderID),
			"providerRequestId":         "",
			"providerStatus":            "",
			"recovered":                 result != nil && result.Recovered,
			"outcome":                   "failed",
			"error":                     errorString(returnErr),
		}
		if task != nil {
			metadata["providerRequestId"] = task.ProviderRequestID
		}
		if result != nil {
			metadata["providerStatus"] = result.ProviderStatus
			if result.Recovered {
				metadata["outcome"] = "recovered"
			} else {
				metadata["outcome"] = "provider_processing"
			}
		}
		_ = s.appendAdminAudit(actor, "api_log.query_provider_task", "api_call_log", log.ID, "人工查询失败视频任务", metadata)
	}()
	if log.Capability != "video" || strings.TrimSpace(log.TaskID) == "" {
		return nil, BadAuthRequest("该请求没有可查询的视频任务")
	}
	task, returnErr = s.repo.Task(log.TaskID)
	if returnErr != nil {
		return nil, returnErr
	}
	if task.UserID != log.UserID {
		return nil, BadAuthRequest("请求与任务归属不一致")
	}
	if task.Status != model.TaskStatusSucceeded {
		task.ProviderRequestID = firstNonEmpty(strings.TrimSpace(requestedProviderID), task.ProviderRequestID, strings.TrimSpace(log.ProviderRequestID))
	}
	result, returnErr = s.queryFailedVideoTask(ctx, task, "")
	return result, returnErr
}

func (s *Service) AdminRecoverVideoByURL(ctx context.Context, actor *model.User, logID string, rawURL string, providerRequestID string) (result *ProviderTaskQueryResult, returnErr error) {
	if err := s.RequireAdmin(actor); err != nil {
		return nil, err
	}
	log, task, err := s.adminRecoveryTask(logID)
	if err != nil {
		return nil, err
	}
	parsedURL := ""
	defer func() {
		metadata := map[string]any{
			"apiCallLogId":              log.ID,
			"taskId":                    task.ID,
			"suppliedProviderRequestId": strings.TrimSpace(providerRequestID),
			"providerRequestId":         task.ProviderRequestID,
			"url":                       parsedURL,
			"recovered":                 result != nil && result.Recovered,
			"outcome":                   "failed",
			"error":                     errorString(returnErr),
		}
		if result != nil {
			metadata["providerStatus"] = result.ProviderStatus
			if result.Recovered {
				metadata["outcome"] = "recovered"
			}
		}
		_ = s.appendAdminAudit(actor, "api_log.recover_video_url", "api_call_log", log.ID, "人工转存上游视频并回写", metadata)
	}()
	if task.Status == model.TaskStatusSucceeded {
		result = &ProviderTaskQueryResult{Task: taskForOutput(*task), ProviderStatus: "succeeded", Recovered: true, BillingSettled: s.billingSettled(task)}
		return result, nil
	}
	if task.Status != model.TaskStatusFailed {
		return nil, BadAuthRequest("只能恢复失败的视频任务")
	}
	if strings.TrimSpace(providerRequestID) != "" {
		task.ProviderRequestID = strings.TrimSpace(providerRequestID)
	}
	if task.ProviderRequestID == "" {
		task.ProviderRequestID = strings.TrimSpace(log.ProviderRequestID)
	}
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || parsed.Hostname() == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, BadAuthRequest("视频 URL 只支持有效的 http/https 地址")
	}
	parsedURL = recoveryURLForAudit(parsed)
	owner := "manual-recovery:" + newID()
	if err := s.repo.ClaimFailedTaskProviderRecovery(task.ID, "", owner, providerTaskRecoveryLeaseDuration); err != nil {
		if errors.Is(err, repository.ErrTaskProviderRecoveryConflict) {
			return nil, &AuthError{Status: 409, Message: "该任务正在恢复中，请稍后再试"}
		}
		return nil, err
	}
	task.LeaseOwner = owner
	defer func() {
		if releaseErr := s.repo.ReleaseTaskProviderRecovery(task.ID, owner); releaseErr != nil {
			_ = s.log(task.UserID, task.ID, "error", "人工转存租约释放失败", releaseErr.Error())
		}
	}()
	policy, err := s.RuntimePolicy()
	if err != nil {
		return nil, err
	}
	tempPath, _, mimeType, _, err := downloadRemoteResourceToTempFileWithContext(ctx, s.mediaStagingDir(), parsed.String(), megabytes(policy.Resource.GeneratedFileMB)+1)
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(tempPath) }()
	if !strings.HasPrefix(strings.ToLower(mimeType), "video/") {
		return nil, BadAuthRequest("上游地址返回的不是视频文件")
	}
	if capErr := s.requireStoredFileCapacityForTask(task.UserID, task.Type, policy); capErr != nil {
		return nil, capErr
	}
	resultPayload := map[string]interface{}{"mode": "video", "video": map[string]interface{}{generatedMediaTempFileKey: newStagedGeneratedMediaFile(tempPath), "mimeType": mimeType}}
	resultPayload, err = s.persistGeneratedMediaResultContext(ctx, task.UserID, resultPayload)
	if err != nil {
		return nil, err
	}
	resultJSON, err := json.Marshal(resultPayload)
	if err != nil {
		s.cleanupRecoveredTaskMediaResources(task.UserID, resultPayload)
		return nil, err
	}
	probeTask := *task
	probeTask.ResultJSON = string(resultJSON)
	durationMs, useDuration, err := s.prepareRecoveredVideoBillingDuration(&probeTask)
	if err != nil {
		s.cleanupRecoveredTaskMediaResources(task.UserID, resultPayload)
		var billingErr *recoveryBillingError
		innerErr := err
		if errors.As(err, &billingErr) {
			innerErr = billingErr.err
		}
		uncertainErr := s.taskBilling().MarkBillingUncertain(task.BillingOrderID, "人工转存视频已取得结果，但积分结算失败："+innerErr.Error())
		if uncertainErr != nil {
			return nil, errors.Join(innerErr, uncertainErr)
		}
		return nil, innerErr
	}
	task.Error = ""
	task.PollStage = "succeeded"
	task.NextPollAt = nil
	if err := s.saveTaskCompletionWithinStorageQuotaWithHook(task, resultJSON, nil, false, func(txRepo *repository.Repository) error {
		return s.settleRecoveredBillingTx(txRepo, &probeTask, task.ProviderRequestID, useDuration, durationMs)
	}); err != nil {
		s.cleanupRecoveredTaskMediaResources(task.UserID, resultPayload)
		var billingErr *recoveryBillingError
		if errors.As(err, &billingErr) {
			uncertainErr := s.taskBilling().MarkBillingUncertain(task.BillingOrderID, "人工转存视频已取得结果，但积分结算失败："+billingErr.err.Error())
			if uncertainErr != nil {
				return nil, errors.Join(billingErr.err, uncertainErr)
			}
			return nil, billingErr.err
		}
		_ = s.log(task.UserID, task.ID, "error", "人工转存视频任务恢复落库失败，已回滚计费结算", err.Error())
		return nil, fmt.Errorf("任务恢复落库失败，计费与任务已回滚：%w", err)
	}
	if err := s.RegisterTaskOutputFromTask(*task); err != nil {
		return nil, err
	}
	result = &ProviderTaskQueryResult{Task: taskForOutput(*task), ProviderStatus: "succeeded", Recovered: true, BillingSettled: true}
	return result, nil
}

func (s *Service) AdminBatchQueryFailedVideoTasks(ctx context.Context, actor *model.User, logIDs []string) (*ProviderTaskRecoveryBatchResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := s.RequireAdmin(actor); err != nil {
		return nil, err
	}
	ids := uniqueNonEmpty(logIDs)
	if len(ids) > maxAdminBatchRecoveryIDs {
		return nil, BadAuthRequest(fmt.Sprintf("单次批量查询最多支持 %d 条记录", maxAdminBatchRecoveryIDs))
	}
	result := &ProviderTaskRecoveryBatchResult{Items: make([]ProviderTaskRecoveryItem, len(ids))}
	if len(ids) == 0 {
		return result, nil
	}
	type recoveryJob struct {
		index int
		id    string
	}
	jobs := make(chan recoveryJob)
	var wg sync.WaitGroup
	var scheduled sync.Map
	workerCount := min(adminBatchRecoveryWorkers, len(ids))
	for w := 0; w < workerCount; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobs {
				func(job recoveryJob) {
					defer func() {
						if rec := recover(); rec != nil {
							slog.Error("admin batch video recovery panic recovered", "logId", job.id, "panic", rec, "stack", string(debug.Stack()))
							result.Items[job.index] = ProviderTaskRecoveryItem{LogID: job.id, Error: fmt.Sprintf("内部异常：%v", rec)}
						}
					}()
					if err := ctx.Err(); err != nil {
						result.Items[job.index] = ProviderTaskRecoveryItem{LogID: job.id, Error: err.Error()}
						return
					}
					item := ProviderTaskRecoveryItem{LogID: job.id}
					log, logErr := s.repo.APICallLog(job.id)
					if logErr != nil {
						item.Error = logErr.Error()
						_ = s.appendAdminAudit(actor, "api_log.query_provider_task", "api_call_log", job.id, "批量查询视频任务失败", map[string]any{"apiCallLogId": job.id, "outcome": "failed", "error": item.Error})
						result.Items[job.index] = item
						return
					}
					if log.Capability != "video" {
						item.Error = "跳过：不是视频请求明细"
						_ = s.appendAdminAudit(actor, "api_log.query_provider_task", "api_call_log", job.id, "批量查询跳过非视频请求", map[string]any{"apiCallLogId": job.id, "outcome": "skipped", "error": item.Error})
						result.Items[job.index] = item
						return
					}
					if log.TaskID != "" {
						key := [3]string{log.UserID, log.TaskID, log.ProviderRequestID}
						if _, duplicate := scheduled.LoadOrStore(key, true); duplicate {
							item.Error = "跳过：同一视频任务已在本批查询"
							_ = s.appendAdminAudit(actor, "api_log.query_provider_task", "api_call_log", job.id, "批量查询跳过重复的视频任务", map[string]any{"apiCallLogId": job.id, "taskId": log.TaskID, "outcome": "skipped"})
							result.Items[job.index] = item
							return
						}
					}
					queryResult, queryErr := s.AdminQueryFailedVideoTask(ctx, actor, job.id, "")
					if queryErr != nil {
						item.Error = queryErr.Error()
					} else {
						item.Recovered, item.ProviderStatus = queryResult.Recovered, queryResult.ProviderStatus
					}
					result.Items[job.index] = item
				}(job)
			}
		}()
	}
	for index, id := range ids {
		if err := ctx.Err(); err != nil {
			for rem := index; rem < len(ids); rem++ {
				result.Items[rem] = ProviderTaskRecoveryItem{LogID: ids[rem], Error: err.Error()}
			}
			break
		}
		select {
		case jobs <- recoveryJob{index: index, id: id}:
		case <-ctx.Done():
			for rem := index; rem < len(ids); rem++ {
				result.Items[rem] = ProviderTaskRecoveryItem{LogID: ids[rem], Error: ctx.Err().Error()}
			}
			goto doneDispatch
		}
	}
doneDispatch:
	close(jobs)
	wg.Wait()
	for _, item := range result.Items {
		if strings.HasPrefix(item.Error, "跳过：") {
			result.Skipped++
		} else if item.Error != "" || !item.Recovered {
			result.Failed++
		} else {
			result.Success++
		}
	}
	return result, nil
}

func (s *Service) adminRecoveryTask(logID string) (*model.ApiCallLog, *model.Task, error) {
	log, err := s.repo.APICallLog(strings.TrimSpace(logID))
	if err != nil {
		return nil, nil, err
	}
	if log.Capability != "video" || strings.TrimSpace(log.TaskID) == "" {
		return nil, nil, BadAuthRequest("该请求没有可恢复的视频任务")
	}
	task, err := s.repo.Task(log.TaskID)
	if err != nil {
		return nil, nil, err
	}
	if task.UserID != log.UserID {
		return nil, nil, BadAuthRequest("请求与任务归属不一致")
	}
	return log, task, nil
}

func (s *Service) billingSettled(task *model.Task) bool {
	if task == nil || task.BillingOrderID == "" {
		return true
	}
	order, err := s.repo.BillingOrder(task.BillingOrderID)
	return err == nil && order.Status == model.BillingStatusSettled
}

func (s *Service) needsVideoProcessingDurationForSettlement(task model.Task) (bool, error) {
	if task.BillingOrderID == "" || !s.taskIsVideoProcessing(task) {
		return false, nil
	}
	order, err := s.taskBilling().BillingOrder(task.BillingOrderID)
	if err != nil || order == nil {
		return false, err
	}
	if order.Status == model.BillingStatusSettled {
		return false, nil
	}
	return order.Capability == "video" && order.BillingMode == "per_second", nil
}

func (s *Service) settleRecoveredBilling(task *model.Task, providerRequestID string) error {
	durationMs, useDuration, err := s.prepareRecoveredVideoBillingDuration(task)
	if err != nil {
		var billingErr *recoveryBillingError
		if errors.As(err, &billingErr) {
			return billingErr.err
		}
		return err
	}
	if err := s.settleRecoveredBillingWithCoordinator(s.taskBilling(), task, providerRequestID, useDuration, durationMs); err != nil {
		var billingErr *recoveryBillingError
		if errors.As(err, &billingErr) {
			return billingErr.err
		}
		return err
	}
	return nil
}

type recoveryBillingError struct {
	err error
}

func (e *recoveryBillingError) Error() string { return e.err.Error() }
func (e *recoveryBillingError) Unwrap() error { return e.err }

func (s *Service) prepareRecoveredVideoBillingDuration(task *model.Task) (int64, bool, error) {
	if task == nil || task.BillingOrderID == "" {
		return 0, false, nil
	}
	order, err := s.taskBilling().BillingOrder(task.BillingOrderID)
	if err != nil {
		return 0, false, &recoveryBillingError{err: err}
	}
	if order == nil {
		return 0, false, &recoveryBillingError{err: fmt.Errorf("任务计费订单不存在：%s", task.BillingOrderID)}
	}
	if order.Status == model.BillingStatusSettled {
		return 0, false, nil
	}
	if order.Capability != "video" || (order.BillingMode != "per_second" && order.CostBillingMode != "per_second") {
		return 0, false, nil
	}
	durationMs, handled, durErr := s.VideoProcessingOutputDurationMs(*task)
	if !handled {
		return 0, false, nil
	}
	if durErr != nil {
		if order.BillingMode != "per_second" {
			return 0, false, nil
		}
		return 0, false, &recoveryBillingError{err: durErr}
	}
	return durationMs, true, nil
}

func (s *Service) settleRecoveredBillingTx(txRepo *repository.Repository, task *model.Task, providerRequestID string, useDuration bool, durationMs int64) error {
	billing := s.taskBilling()
	if txRepo != nil {
		billing = newTaskBillingCoordinator(txRepo)
	}
	return s.settleRecoveredBillingWithCoordinator(billing, task, providerRequestID, useDuration, durationMs)
}

func (s *Service) settleRecoveredBillingWithCoordinator(billing *taskBillingCoordinator, task *model.Task, providerRequestID string, useDuration bool, durationMs int64) error {
	if task == nil || task.BillingOrderID == "" {
		return nil
	}
	order, err := billing.BillingOrder(task.BillingOrderID)
	if err != nil {
		return &recoveryBillingError{err: err}
	}
	if order == nil {
		return &recoveryBillingError{err: fmt.Errorf("任务计费订单不存在：%s", task.BillingOrderID)}
	}
	if order.Status == model.BillingStatusSettled {
		return nil
	}
	if order.Status == model.BillingStatusRefunded || (order.Status == model.BillingStatusUncertain && order.RefundedAt != nil) {
		if useDuration {
			if err := billing.RestoreRefundedBillingWithDuration(task.BillingOrderID, providerRequestID, durationMs); err != nil {
				return &recoveryBillingError{err: err}
			}
			return nil
		}
		if err := billing.RestoreRefundedBilling(task.BillingOrderID, providerRequestID); err != nil {
			return &recoveryBillingError{err: err}
		}
		return nil
	}
	if useDuration {
		if err := billing.SettleBillingWithAudioDuration(task.BillingOrderID, providerRequestID, durationMs); err != nil {
			return &recoveryBillingError{err: err}
		}
		return nil
	}
	if err := billing.SettleBilling(task.BillingOrderID, providerRequestID); err != nil {
		return &recoveryBillingError{err: err}
	}
	return nil
}

func errorString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func recoveryURLForAudit(value *url.URL) string {
	if value == nil {
		return ""
	}
	return value.Scheme + "://" + value.Host + value.Path
}

func (s *Service) queryFailedVideoTask(ctx context.Context, task *model.Task, claimUserID string) (*ProviderTaskQueryResult, error) {
	billing := s.taskBilling()
	if task == nil || task.ID == "" {
		return nil, BadAuthRequest("任务不存在")
	}
	if !strings.HasPrefix(task.Type, "canvas_video") && !strings.HasPrefix(task.Type, "video_") {
		return nil, BadAuthRequest("该任务不是视频生成任务")
	}
	if task.Status == model.TaskStatusSucceeded {
		return &ProviderTaskQueryResult{Task: taskForOutput(*task), ProviderStatus: "succeeded", Recovered: true, BillingSettled: s.billingSettled(task)}, nil
	}
	if task.Status != model.TaskStatusFailed {
		return nil, BadAuthRequest("只能人工查询状态为失败的任务")
	}
	if task.MediaRecoveryJSON != "" {
		return nil, BadAuthRequest("该任务已生成作品，请在任务中心重试保存，无需重新查询生成")
	}

	s.hydrateTaskProviderRequestID(task)
	providerRequestID := strings.TrimSpace(task.ProviderRequestID)
	if providerRequestID == "" {
		return nil, BadAuthRequest("该任务没有可恢复的上游任务 ID")
	}
	if task.BillingOrderID != "" {
		order, err := s.repo.BillingOrder(task.BillingOrderID)
		if err != nil {
			return nil, err
		}
		if !billingOrderMatchesTaskOwner(task, order) {
			return nil, BadAuthRequest("任务与计费订单归属不一致")
		}
	}

	decryptedInput, err := s.decryptTaskInputJSON(task.InputJSON)
	if err != nil {
		return nil, fmt.Errorf("读取任务配置失败：%w", err)
	}
	var input canvasGenerationInput
	if err := json.Unmarshal([]byte(decryptedInput), &input); err != nil {
		return nil, fmt.Errorf("任务输入解析失败：%w", err)
	}
	config, err := s.resolveProviderConfig(input.Config, task)
	if err != nil {
		return nil, err
	}
	ctx = withProtocolRegistry(ctx, config.registry)
	adapter, declarative := declarativeProtocolAdapterForContext(ctx, config.InterfaceType)
	if !declarative {
		return nil, BadAuthRequest("该任务的请求协议不支持安全查询上游状态")
	}
	input.Config = config
	task.InputJSON = decryptedInput
	task.ProviderRequestID = providerRequestID

	owner := "manual-recovery:" + newID()
	if err := s.repo.ClaimFailedTaskProviderRecovery(task.ID, claimUserID, owner, providerTaskRecoveryLeaseDuration); err != nil {
		if errors.Is(err, repository.ErrTaskProviderRecoveryConflict) {
			return nil, &AuthError{Status: 409, Message: "该任务正在查询上游状态，请稍后再试"}
		}
		return nil, err
	}
	task.LeaseOwner = owner
	defer func() {
		if releaseErr := s.repo.ReleaseTaskProviderRecovery(task.ID, owner); releaseErr != nil {
			_ = s.log(task.UserID, task.ID, "error", "人工查询租约释放失败", releaseErr.Error())
		}
	}()

	// 上游已成功后的完整媒体下载和本地入库可能持续数十秒。浏览器关闭抽屉、
	// 页面刷新或代理断开都不应中断这项运维恢复，否则任务会再次停在
	// failed/refunded。保留请求值用于审计，但把执行生命周期交给恢复租约控制。
	recoveryCtx, cancelRecovery := providerTaskRecoveryContext(ctx)
	defer cancelRecovery()
	queryCtx := withProviderAnalytics(recoveryCtx, s, *task)
	var result map[string]interface{}
	defer func() { cleanupGeneratedMediaTempFiles(result) }()
	var providerStatus string
	result, providerStatus, err = queryProtocolAdapterVideoTask(queryCtx, input, adapter, providerRequestID)
	if err != nil {
		_ = s.log(task.UserID, task.ID, "error", "人工查询上游视频任务失败", err.Error())
		return nil, err
	}
	if result == nil {
		_ = s.log(task.UserID, task.ID, "info", "人工查询完成，上游任务仍在处理", providerStatus)
		return &ProviderTaskQueryResult{Task: taskForOutput(*task), ProviderStatus: providerStatus, Recovered: false}, nil
	}

	policy, policyErr := s.RuntimePolicy()
	if policyErr != nil {
		return nil, policyErr
	}
	if capErr := s.requireStoredFileCapacityForTask(task.UserID, task.Type, policy); capErr != nil {
		return nil, capErr
	}
	result, err = s.persistGeneratedMediaResultContext(recoveryCtx, task.UserID, result)
	if err != nil {
		_ = s.log(task.UserID, task.ID, "error", "人工查询已取得视频，但结果保存失败", err.Error())
		return nil, err
	}
	resultJSON, err := json.Marshal(result)
	if err != nil {
		s.cleanupRecoveredTaskMediaResources(task.UserID, result)
		return nil, err
	}
	probeTask := *task
	probeTask.ResultJSON = string(resultJSON)
	durationMs, useDuration, billingPrepErr := s.prepareRecoveredVideoBillingDuration(&probeTask)
	if billingPrepErr != nil {
		s.cleanupRecoveredTaskMediaResources(task.UserID, result)
		var billingErr *recoveryBillingError
		innerErr := billingPrepErr
		if errors.As(billingPrepErr, &billingErr) {
			innerErr = billingErr.err
		}
		uncertainErr := billing.MarkBillingUncertain(task.BillingOrderID, "人工查询确认生成成功，但积分结算失败："+innerErr.Error())
		_ = s.log(task.UserID, task.ID, "error", "人工查询确认上游成功但积分结算失败，已进入待核对", innerErr.Error())
		if uncertainErr != nil {
			return nil, errors.Join(innerErr, fmt.Errorf("记录任务恢复后的计费待核对状态失败：%w", uncertainErr))
		}
		return nil, innerErr
	}
	task.Error = ""
	task.PollStage = strings.ToLower(providerStatus)
	task.NextPollAt = nil
	if err := s.saveTaskCompletionWithinStorageQuotaWithHook(task, resultJSON, nil, false, func(txRepo *repository.Repository) error {
		return s.settleRecoveredBillingTx(txRepo, &probeTask, providerRequestID, useDuration, durationMs)
	}); err != nil {
		s.cleanupRecoveredTaskMediaResources(task.UserID, result)
		var billingErr *recoveryBillingError
		if errors.As(err, &billingErr) {
			uncertainErr := billing.MarkBillingUncertain(task.BillingOrderID, "人工查询确认生成成功，但积分结算失败："+billingErr.err.Error())
			_ = s.log(task.UserID, task.ID, "error", "人工查询确认上游成功但积分结算失败，已进入待核对", billingErr.err.Error())
			if uncertainErr != nil {
				return nil, errors.Join(billingErr.err, fmt.Errorf("记录任务恢复后的计费待核对状态失败：%w", uncertainErr))
			}
			return nil, billingErr.err
		}
		_ = s.log(task.UserID, task.ID, "error", "人工查询任务恢复落库失败，已回滚计费结算", err.Error())
		return nil, fmt.Errorf("任务恢复落库失败，计费与任务已回滚：%w", err)
	}
	if err := s.RegisterTaskOutputFromTask(*task); err != nil {
		_ = s.log(task.UserID, task.ID, "error", "任务恢复成功但项目产物登记失败", err.Error())
		return nil, fmt.Errorf("任务已恢复并完成扣费，但项目素材登记失败：%w", err)
	}
	_ = s.log(task.UserID, task.ID, "info", "人工查询确认生成成功，任务已恢复、完成结算并登记项目产物", providerStatus)
	return &ProviderTaskQueryResult{Task: taskForOutput(*task), ProviderStatus: providerStatus, Recovered: true, BillingSettled: true}, nil
}

func (s *Service) cleanupRecoveredTaskMediaResources(userID string, payload map[string]interface{}) {
	if s == nil || len(payload) == 0 {
		return
	}
	ids := collectResultResourceIDs(payload)
	if len(ids) == 0 {
		return
	}
	var resources []*model.Resource
	for _, id := range ids {
		if res, err := s.repo.ResourceForUser(userID, id); err == nil && res != nil {
			resources = append(resources, res)
		}
	}
	if len(resources) > 0 {
		s.cleanupCopiedDiscoverResources(userID, resources)
	}
}

func collectResultResourceIDs(value interface{}) []string {
	seen := make(map[string]struct{})
	var ids []string
	var walk func(v interface{})
	walk = func(v interface{}) {
		switch item := v.(type) {
		case []interface{}:
			for _, child := range item {
				walk(child)
			}
		case map[string]interface{}:
			if id, ok := item["resourceId"].(string); ok {
				id = strings.TrimSpace(id)
				if id != "" {
					if _, exists := seen[id]; !exists {
						seen[id] = struct{}{}
						ids = append(ids, id)
					}
				}
			}
			for _, child := range item {
				walk(child)
			}
		}
	}
	walk(value)
	return ids
}

func providerTaskRecoveryContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(parent), providerTaskRecoveryLeaseDuration)
}
