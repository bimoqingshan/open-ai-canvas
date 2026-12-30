package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"yingce/backend/internal/canvas"
	"yingce/backend/internal/kernel"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

func agentStorageCapacityError(err error) bool {
	var appErr *kernel.AppError
	return errors.As(err, &appErr) && appErr.Reason == kernel.ReasonAgentHistoryCapacityExceeded
}

func structuredBytes(usage repository.UserStorageUsage) int64 {
	return usage.AssetBytes + usage.CanvasBytes
}

func validateStructuredStorageQuotaWithPolicy(usage repository.UserStorageUsage, kind string, creating bool, deltaBytes int64, policy RuntimeResourcePolicy) error {
	if structuredBytes(usage)+deltaBytes > megabytes(policy.StructuredDataMB) {
		return QuotaExceeded(fmt.Sprintf("账号画布和素材数据已达到 %dMB 上限，请先删除不需要的内容", policy.StructuredDataMB))
	}
	if !creating {
		return nil
	}
	switch kind {
	case "asset":
		if usage.AssetCount >= policy.AssetCount {
			return QuotaExceeded(fmt.Sprintf("账号素材数量已达到 %d 个上限", policy.AssetCount))
		}
	case "canvas":
		if usage.CanvasCount >= policy.CanvasCount {
			return QuotaExceeded(fmt.Sprintf("账号画布数量已达到 %d 个上限", policy.CanvasCount))
		}
	}
	return nil
}

func validateTaskStorageQuotaWithPolicy(usage repository.UserStorageUsage, incomingBytes int64, policy RuntimeResourcePolicy) error {
	if usage.TaskCount >= policy.TaskCount {
		return QuotaExceeded(fmt.Sprintf("账号任务历史已达到 %d 条上限，请联系管理员归档", policy.TaskCount))
	}
	return validateTaskDataGrowthQuotaWithPolicy(usage, incomingBytes, policy)
}

func validateTaskDataGrowthQuotaWithPolicy(usage repository.UserStorageUsage, incomingBytes int64, policy RuntimeResourcePolicy) error {
	if usage.TaskBytes+incomingBytes > gigabytes(policy.TaskDataGB) {
		return QuotaExceeded(fmt.Sprintf("账号任务历史数据已达到 %dGB 上限，请联系管理员归档", policy.TaskDataGB))
	}
	return nil
}

func validateAPICallLogQuotaWithPolicy(usage repository.UserStorageUsage, incomingBytes int64, policy RuntimeResourcePolicy) error {
	if usage.APICallCount >= policy.APICallLogCount {
		return QuotaExceeded(fmt.Sprintf("账号上游请求日志已达到 %d 条上限，请联系管理员归档", policy.APICallLogCount))
	}
	return validateTaskDataGrowthQuotaWithPolicy(usage, incomingBytes, policy)
}

func validateStructuredReplacementQuotaWithPolicy(usage repository.UserStorageUsage, kind string, count int, bytes int64, policy RuntimeResourcePolicy) error {
	deltaBytes := bytes
	switch kind {
	case "asset":
		if int64(count) > policy.AssetCount {
			return QuotaExceeded(fmt.Sprintf("账号素材数量不能超过 %d 个", policy.AssetCount))
		}
		deltaBytes -= usage.AssetBytes
	case "canvas":
		if int64(count) > policy.CanvasCount {
			return QuotaExceeded(fmt.Sprintf("账号画布数量不能超过 %d 个", policy.CanvasCount))
		}
		deltaBytes -= usage.CanvasBytes
	}
	return validateStructuredStorageQuotaWithPolicy(usage, kind, false, deltaBytes, policy)
}

func (s *Service) createTaskWithinStorageQuota(task *model.Task, billingOrder *model.BillingOrder, policy RuntimePolicySetting) error {
	unlock := s.lockUserStorage(task.UserID)
	err := func() error {
		defer unlock()
		return s.createTaskWithStorageQuotaCached(s.repo, task, billingOrder, policy)
	}()
	if err == nil {
		s.wakeTaskDispatcher()
	}
	return err
}

func (s *Service) createTaskWithStorageQuotaCached(repo *repository.Repository, task *model.Task, billingOrder *model.BillingOrder, policy RuntimePolicySetting) error {
	incomingBytes := int64(len([]byte(task.Prompt)) + len([]byte(task.InputJSON)) + len([]byte(task.Error)))
	usage, err := s.cachedTaskStorageUsage(repo, task.UserID, incomingBytes, policy.Resource)
	if err != nil {
		return err
	}
	if err := validateTaskStorageQuotaWithPolicy(usage, incomingBytes, policy.Resource); err != nil {
		return err
	}
	if billingOrder != nil {
		if err := repo.CreateTaskWithCreditReservation(task, billingOrder, policy.Task.ActiveTaskLimit, policy.Task.AgentMaxRunsPerUser); err != nil {
			return err
		}
	} else {
		if err := repo.CreateTaskWithActiveLimit(task, policy.Task.ActiveTaskLimit, policy.Task.AgentMaxRunsPerUser); err != nil {
			return err
		}
	}
	if s != nil {
		s.storageUsageCache.bumpTask(task.UserID, 1, 0, incomingBytes)
	}
	return nil
}

func createTaskWithStorageQuotaRepository(repo *repository.Repository, task *model.Task, billingOrder *model.BillingOrder, policy RuntimePolicySetting) error {
	usage, err := repo.UserTaskStorageUsage(task.UserID)
	if err != nil {
		return err
	}
	incomingBytes := int64(len([]byte(task.Prompt)) + len([]byte(task.InputJSON)) + len([]byte(task.Error)))
	if err := validateTaskStorageQuotaWithPolicy(usage, incomingBytes, policy.Resource); err != nil {
		return err
	}
	if billingOrder != nil {
		return repo.CreateTaskWithCreditReservation(task, billingOrder, policy.Task.ActiveTaskLimit, policy.Task.AgentMaxRunsPerUser)
	}
	return repo.CreateTaskWithActiveLimit(task, policy.Task.ActiveTaskLimit, policy.Task.AgentMaxRunsPerUser)
}

// 任务完成会同时扩张任务历史和画布操作数据，必须在同一临界区核算并原子写入。
func (s *Service) saveTaskCompletionWithinStorageQuota(task *model.Task, resultJSON []byte, opsJSON []byte, hasCanvasOps bool) error {
	return s.saveTaskCompletionWithinStorageQuotaWithHook(task, resultJSON, opsJSON, hasCanvasOps, nil)
}

func (s *Service) saveTaskCompletionWithinStorageQuotaWithHook(task *model.Task, resultJSON []byte, opsJSON []byte, hasCanvasOps bool, beforeCommit func(*repository.Repository) error) error {
	policy, err := s.RuntimePolicy()
	if err != nil {
		return err
	}
	unlock := s.lockUserStorage(task.UserID)
	defer unlock()

	var register func(*repository.Repository) error
	var assetDelta int64
	if _, team := model.TeamIDFromContentKey(task.UserID); team && task.Type == "canvas_text" {
		asset, encoded, err := s.workspaceTextResultAsset(task, resultJSON)
		if err != nil {
			return err
		}
		assetDelta = int64(len(asset.PayloadJSON))
		structuredUsage, err := s.cachedStructuredStorageUsage(s.repo, task.UserID, assetDelta, policy.Resource)
		if err != nil {
			return err
		}
		if err := validateStructuredStorageQuotaWithPolicy(structuredUsage, "asset", true, assetDelta, policy.Resource); err != nil {
			return err
		}
		register = func(repo *repository.Repository) error { return repo.UpsertAsset(&asset) }
		resultJSON = encoded
	}

	// 团队文本结果会补入 assetId，缓存判定与配额校验都要使用补全后的字节数。
	publicInputJSON := publicTaskInputJSON(task.InputJSON)
	taskDelta := int64(len(resultJSON) + len(publicInputJSON) - len(task.ResultJSON) - len(task.InputJSON))
	results := make([]model.Result, 0, 2)
	if hasCanvasOps {
		results = append(results, model.Result{ID: newID(), UserID: task.UserID, TaskID: task.ID, Kind: "canvas_ops", Payload: string(opsJSON)})
	}
	for index := range results {
		taskDelta += int64(len(results[index].URL) + len(results[index].Payload))
	}
	usage, err := s.cachedTaskStorageUsage(s.repo, task.UserID, taskDelta, policy.Resource)
	if err != nil {
		return err
	}
	if err := validateTaskDataGrowthQuotaWithPolicy(usage, taskDelta, policy.Resource); err != nil {
		return err
	}

	expectedStatus := task.Status
	completed := *task
	completed.Status = model.TaskStatusSucceeded
	completed.Stage = "任务完成"
	completed.Progress = 100
	completed.ResultJSON = string(resultJSON)
	completed.InputJSON = publicInputJSON
	completed.CompletedAt = ptr(time.Now())
	visualImage := strings.Contains(task.InputJSON, "project_asset_image")
	if register == nil && (task.MediaRecoveryJSON != "" || visualImage) {
		completed.MediaStage = "completed"
		register = func(repo *repository.Repository) error {
			writer := &Service{repo: repo, dataDir: s.dataDir}
			if visualImage {
				var result map[string]interface{}
				if err := json.Unmarshal(resultJSON, &result); err != nil {
					return err
				}
				if _, err := writer.finalizeProjectAssetImageTask(*task, result); err != nil {
					return err
				}
				encoded, err := json.Marshal(result)
				if err != nil {
					return err
				}
				if err := validateTaskDataGrowthQuotaWithPolicy(usage, taskDelta+int64(len(encoded)-len(resultJSON)), policy.Resource); err != nil {
					return err
				}
				completed.ResultJSON = string(encoded)
			}
			if task.MediaRecoveryJSON == "" {
				return nil
			}
			if err := writer.RegisterTaskOutputFromTask(completed); err != nil {
				return err
			}
			return writer.registerRecoveredMediaAssets(completed)
		}
	}
	txRegister := register
	if beforeCommit != nil {
		prevRegister := register
		txRegister = func(repo *repository.Repository) error {
			if prevRegister != nil {
				if err := prevRegister(repo); err != nil {
					return err
				}
			}
			return beforeCommit(repo)
		}
	}
	if err := s.repo.SaveTaskCompletionWithRegistration(&completed, expectedStatus, results, txRegister); err != nil {
		return err
	}
	finalTaskDelta := int64(len(completed.ResultJSON) + len(completed.InputJSON) - len(task.ResultJSON) - len(task.InputJSON))
	for index := range results {
		finalTaskDelta += int64(len(results[index].URL) + len(results[index].Payload))
	}
	s.storageUsageCache.bumpTask(task.UserID, 0, 0, finalTaskDelta)
	if assetDelta > 0 {
		s.storageUsageCache.bumpStructured(task.UserID, "asset", 1, assetDelta)
	} else if register != nil {
		s.storageUsageCache.invalidate(task.UserID)
	}
	*task = completed
	return nil
}

func (s *Service) workspaceTextResultAsset(task *model.Task, resultJSON []byte) (model.Asset, []byte, error) {
	var result map[string]json.RawMessage
	if err := json.Unmarshal(resultJSON, &result); err != nil {
		return model.Asset{}, nil, err
	}
	var text string
	if err := json.Unmarshal(result["text"], &text); err != nil || strings.TrimSpace(text) == "" {
		return model.Asset{}, nil, errors.New("生成结果缺少文本")
	}
	actor, err := s.taskModelActor(task)
	if err != nil {
		return model.Asset{}, nil, err
	}
	assetID := generationMediaAssetID(task.ID, 0)
	now := time.Now().UTC()
	raw, err := json.Marshal(map[string]any{"id": assetID, "kind": "text", "title": generationMediaAssetTitle(*task, "text", 0, 1), "tags": []string{}, "coverUrl": "", "data": map[string]string{"content": text}, "metadata": map[string]string{"source": "generation-task", "taskId": task.ID}, "createdAt": now, "updatedAt": now})
	if err != nil {
		return model.Asset{}, nil, err
	}
	asset, err := canvas.AssetFromJSON(task.UserID, raw)
	if err != nil {
		return model.Asset{}, nil, err
	}
	asset.CreatedBy = actor
	result["assetId"], err = json.Marshal(assetID)
	if err != nil {
		return model.Asset{}, nil, err
	}
	encoded, err := json.Marshal(result)
	return asset, encoded, err
}
