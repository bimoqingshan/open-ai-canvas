// 上游调用日志写入（LogAPICall）与异步媒体任务多次轮询日志的合并。

package app

import (
	"context"
	stdlog "log"
	"time"

	"yingce/backend/internal/model"
	"yingce/backend/internal/protocol"
	"yingce/backend/internal/repository"
)

func (s *Service) LogAPICall(log model.ApiCallLog) error {
	return s.logAPICallWithLeaseOwner(log, "")
}

func (s *Service) logAPICallWithLeaseOwner(log model.ApiCallLog, leaseOwner string) error {
	if log.ID == "" {
		log.ID = newID()
	}
	if log.CreatedAt.IsZero() {
		log.CreatedAt = time.Now()
	}
	if log.StartedAt.IsZero() {
		log.StartedAt = log.CreatedAt.Add(-time.Duration(log.DurationMs) * time.Millisecond)
	}
	s.captureAPILogGeneration(&log)
	s.estimateCallCost(&log)
	if log.RequestKind == "create" && log.Status == model.ApiCallStatusSucceeded && log.BillingOrderID != "" && log.ProviderRequestID != "" {
		if err := s.repo.UpdateBillingProviderRequestID(log.BillingOrderID, log.ProviderRequestID); err != nil {
			// 账单关联是请求日志的辅助状态，不能因为关联更新失败而丢失
			// 已经发生的上游调用记录。后续由任务/账单对账流程补偿关联。
			stdlog.Printf("provider billing request id update failed: billing_order_id=%s provider_request_id=%s error=%v", log.BillingOrderID, log.ProviderRequestID, err)
		}
	}
	var pendingCancelTask *model.Task
	if log.TaskID != "" && (log.RequestKind == "create" || log.RequestKind == "poll" || log.RequestKind == "cancel") {
		stage := log.RequestKind
		acceptedID := ""
		var nextPollAt *time.Time
		if stage == "create" && log.Status == model.ApiCallStatusSucceeded && log.ProviderRequestID != "" {
			acceptedID = log.ProviderRequestID
			stage = "accepted"
			delay := 2 * time.Second
			if log.Capability == "video" {
				delay = defaultVideoPollInterval
			}
			next := time.Now().Add(delay)
			nextPollAt = &next
		} else if stage == "poll" {
			delay := 5 * time.Second
			if log.Capability == "video" {
				delay = defaultVideoPollInterval
			}
			next := time.Now().Add(delay)
			nextPollAt = &next
		}
		applied, err := s.repo.UpdateTaskProviderStateIfRunning(log.TaskID, leaseOwner, acceptedID, stage, nextPollAt)
		if err != nil {
			// 请求日志本身仍需保留；任务状态可由后续任务收尾或恢复流程
			// 重建，不能让一次状态写失败掩盖真实的上游调用。
			stdlog.Printf("provider task state update failed: task_id=%s provider_request_id=%s error=%v", log.TaskID, log.ProviderRequestID, err)
		} else if !applied && acceptedID != "" {
			// 并发用户取消刚好将任务置为 cancelled 时，补录上游任务 ID 并触发取消对账，防止遗留付费孤儿任务。
			if task, getErr := s.repo.Task(log.TaskID); getErr == nil && task != nil && task.Status == model.TaskStatusCancelled && task.ProviderRequestID == "" {
				task.ProviderRequestID = acceptedID
				task.PollStage = stage
				task.NextPollAt = nextPollAt
				pendingCancelTask = task
			}
		}
	}
	if pendingCancelTask != nil {
		cancelTask := *pendingCancelTask
		defer func() {
			if started := s.runWorkerTask(func() {
				requestCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				if cancelErr := s.requestProviderCancellation(requestCtx, &cancelTask); cancelErr != nil {
					stdlog.Printf("concurrent cancel provider reconciliation failed: task_id=%s provider_request_id=%s error=%v", cancelTask.ID, cancelTask.ProviderRequestID, cancelErr)
				}
			}); !started {
				requestCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				if cancelErr := s.requestProviderCancellation(requestCtx, &cancelTask); cancelErr != nil {
					stdlog.Printf("concurrent cancel provider reconciliation failed: task_id=%s provider_request_id=%s error=%v", cancelTask.ID, cancelTask.ProviderRequestID, cancelErr)
				}
			}
		}()
	}
	if merged, bytesDelta, err := s.mergeAsyncMediaAPICallLogWithDelta(log); err != nil {
		return err
	} else if merged {
		if bytesDelta != 0 {
			s.storageUsageCache.bumpTask(log.UserID, 0, 0, bytesDelta)
		}
		return nil
	}
	policy, err := s.RuntimePolicy()
	if err != nil {
		return err
	}
	unlock := s.lockUserStorage(log.UserID)
	defer unlock()
	incomingBytes := int64(len(log.Path) + len(log.Model) + len(log.ProviderRequestID) + len(log.ErrorCode) + len(log.Error) + len(log.UpstreamURL) + len(log.RequestContentType) + len(log.RequestBody) + len(log.ResponseBody) + len(log.GenerationContentJSON))
	incomingBytes += int64(len(log.ProtocolPluginID) + len(log.ProtocolPluginName) + len(log.ProtocolPluginVersion) + len(log.ProtocolProviderID))
	usage, err := s.cachedTaskStorageUsage(s.repo, log.UserID, incomingBytes, policy.Resource)
	if err != nil {
		return err
	}
	if err := validateAPICallLogQuotaWithPolicy(usage, incomingBytes, policy.Resource); err != nil {
		return err
	}
	if err := s.repo.Transaction(func(tx *repository.Repository) error {
		if err := tx.Create(&log); err != nil {
			return err
		}
		if log.Capability == "video" && log.RequestKind == "create" && log.GenerationContentJSON != "" {
			if syncErr := tx.SyncAPICallLogResources(&log); syncErr != nil {
				return syncErr
			}
		}
		return nil
	}); err != nil {
		return err
	}
	s.storageUsageCache.bumpTask(log.UserID, 0, 1, incomingBytes)
	return nil
}

func (s *Service) mergeAsyncMediaAPICallLog(log model.ApiCallLog) (bool, error) {
	merged, _, err := s.mergeAsyncMediaAPICallLogWithDelta(log)
	return merged, err
}

func (s *Service) mergeAsyncMediaAPICallLogWithDelta(log model.ApiCallLog) (bool, int64, error) {
	// Delivery is a separate outcome: a failed download must not rewrite a
	// successful generation request as failed.
	if (log.Capability != "video" && log.Capability != "image" && log.Capability != "audio") || log.RequestKind != "poll" {
		return false, 0, nil
	}
	if log.TaskID == "" && log.ProviderRequestID == "" {
		return false, 0, nil
	}
	return s.repo.MergeAsyncMediaAPICallRootWithDelta(log)
}

// recordProviderTaskTerminalFailure 把适配器解析出的失败/取消终态写到本次上游任务的 create 根日志。
// 异步媒体的轮询日志会合并进根日志；计费只看根日志，所以统一改根日志。
// 写回失败只记进程日志：根日志保持 succeeded 时账单会进入待核对，不会误退款。
func recordProviderTaskTerminalFailure(ctx context.Context, failure providerTaskTerminalError) {
	metadata, ok := ctx.Value(providerAnalyticsKey{}).(providerAnalyticsContext)
	if !ok || metadata.Service == nil || metadata.Service.repo == nil {
		return
	}
	probe := model.ApiCallLog{TaskID: metadata.TaskID, UserID: metadata.UserID, ChannelID: metadata.ChannelID, Capability: metadata.Capability, ProviderRequestID: firstNonEmpty(failure.TaskID, metadata.ProviderRequestID)}
	if probe.TaskID == "" && probe.ProviderRequestID == "" {
		return
	}
	if err := metadata.Service.markAPICallRootTerminalFailure(probe, failure); err != nil {
		stdlog.Printf("provider terminal state log update failed: task_id=%s provider_request_id=%s error=%v", probe.TaskID, probe.ProviderRequestID, err)
	}
}

func (s *Service) markAPICallRootTerminalFailure(probe model.ApiCallLog, failure providerTaskTerminalError) error {
	code := "task_failed"
	if failure.Status == protocol.StatusCancelled {
		code = "task_cancelled"
	}
	return s.repo.MarkAPICallRootTerminalFailure(probe, code, truncateRunes(failure.Message, 2_000), string(failure.Status))
}

func (s *Service) APICallLogs(actor *model.User, limit int) ([]model.ApiCallLog, error) {
	if actor == nil {
		return nil, Unauthorized("请先登录")
	}
	return s.repo.ApiCallLogs(actor.ID, actor.Role == model.UserRoleAdmin, limit)
}
