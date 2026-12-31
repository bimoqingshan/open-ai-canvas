package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/redis/go-redis/v9"
	"golang.org/x/sync/errgroup"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"yingce/backend/internal/model"
	"yingce/backend/internal/platform"
	"yingce/backend/internal/production"
	"yingce/backend/internal/repository"

	"gorm.io/gorm"
)

// 短剧调度循环：每个运行中的项目按“同步任务结果 → 规划新工作 → 按优先级派发”推进。
// 所有状态都在数据库里，进程重启或多副本部署时由租约保证同一项目只被一个循环推进。

const (
	dramaTickInterval           = 3 * time.Second
	dramaLeaseTTL               = 2 * time.Minute
	dramaProjectsPerTick        = 20
	dramaEpisodeWindow          = 12
	dramaPlanBatchRunes         = 30000
	dramaPlanBatchChapters      = 12
	dramaBudgetPauseReason      = "已达到预算上限，提高预算后可继续"
	dramaSettingsPauseReason    = "作品设置已损坏，已停止提交新任务，请核对并重新保存制作设置后继续"
	dramaCreditsReason          = "积分不足，充值后点击继续制作"
	dramaPromptAutoRewriteLimit = 1
	dramaAttemptAutoRewrite     = "auto_rewrite"
)

func (s *Service) dramaWakeChannel() chan struct{} {
	s.dramaWakeOnce.Do(func() { s.dramaWakeCh = make(chan struct{}, 1) })
	return s.dramaWakeCh
}

const dramaWakeTopic = "yingce:drama:wake"

func (s *Service) signalLocalDramaWake() {
	select {
	case s.dramaWakeChannel() <- struct{}{}:
	default:
	}
}

func (s *Service) wakeDramaScheduler() {
	if s.coordinator != nil && s.coordinator.HasRedis() {
		ctx, cancel := context.WithTimeout(context.Background(), runtimeCoordinationTimeout)
		defer cancel()
		if err := s.coordinator.Redis().Publish(ctx, dramaWakeTopic, "wake").Err(); err != nil {
			slog.Warn("drama wake failed", "error", err)
		} else {
			return
		}
	}
	s.signalLocalDramaWake()
}

// wakeDramaAfterTask 在短剧任务进入终态后立即唤醒调度，回写结果和派发下一步不用等下一个轮询周期。
// 只看短剧提交的任务；分离式回查中的任务每 15 秒执行一次但仍未结束，不唤醒。
func (s *Service) wakeDramaAfterTask(taskID string, inputJSON string) {
	if !strings.Contains(inputJSON, `"drama_production"`) {
		return
	}
	task, err := s.repo.Task(taskID)
	if err != nil {
		return
	}
	switch task.Status {
	case model.TaskStatusSucceeded, model.TaskStatusFailed, model.TaskStatusCancelled:
		s.wakeDramaScheduler()
	}
}

func (s *Service) runDramaWakeSubscriber(ctx context.Context, client *redis.Client) {
	backoff := 200 * time.Millisecond
	for ctx.Err() == nil {
		sub := client.Subscribe(ctx, dramaWakeTopic)
		if _, err := sub.Receive(ctx); err != nil {
			_ = sub.Close()
			if ctx.Err() != nil {
				return
			}
			slog.Warn("drama wake subscribe failed, retrying", "error", err, "backoff", backoff)
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			backoff = min(backoff*2, 10*time.Second)
			continue
		}
		backoff = 200 * time.Millisecond
		// 重连成功后主动唤醒一次，补追断线窗口内可能遗漏的跨实例通知。
		s.signalLocalDramaWake()
		for {
			if _, err := sub.ReceiveMessage(ctx); err != nil {
				_ = sub.Close()
				if ctx.Err() != nil {
					return
				}
				slog.Warn("drama wake subscription disconnected, reconnecting", "error", err)
				break
			}
			s.signalLocalDramaWake()
		}
	}
}

func (s *Service) startDramaScheduler() {
	s.runWorkerLoop(func(ctx context.Context) {
		ticker := time.NewTicker(dramaTickInterval)
		defer ticker.Stop()
		if s.coordinator != nil && s.coordinator.HasRedis() {
			client := s.coordinator.Redis()
			s.runWorkerLoop(func(subCtx context.Context) {
				s.runDramaWakeSubscriber(subCtx, client)
			})
		}
		localWake := s.dramaWakeChannel()
		for {
			s.tickDramaProductions(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			case <-localWake:
			}
		}
	})
}

func (s *Service) tickDramaProductions(ctx context.Context) {
	if s.IsDraining() {
		return
	}
	s.finishDramaShotDeletions(ctx)
	productions, err := s.repo.RunningDramaProductions(dramaProjectsPerTick)
	if err != nil {
		slog.Warn("drama scheduler load failed", "error", err)
		return
	}
	var workers errgroup.Group
	workers.SetLimit(4)
	for i := range productions {
		if ctx.Err() != nil {
			break
		}
		workers.Go(func() error {
			s.tickLeasedDrama(ctx, &productions[i])
			return nil
		})
	}
	_ = workers.Wait()
}

func (s *Service) tickLeasedDrama(ctx context.Context, production *model.DramaProduction) {
	if ctx.Err() != nil {
		return
	}
	projectID := production.ProjectID
	lease, acquired, err := s.coordinator.AcquireLease(ctx, "drama:"+projectID, 1, dramaLeaseTTL)
	if err != nil || !acquired {
		return
	}
	const dramaTickMaxDuration = 10 * time.Minute
	tickCtx, cancelTick := context.WithTimeout(ctx, dramaTickMaxDuration)
	stopRenew := make(chan struct{})
	renewDone := make(chan struct{})
	go func() {
		defer close(renewDone)
		ticker := time.NewTicker(dramaLeaseTTL / 3)
		defer ticker.Stop()
		lastRenewedAt := time.Now()
		for {
			select {
			case <-stopRenew:
				return
			case <-tickCtx.Done():
				return
			case <-ticker.C:
				renewCtx, cancelRenew := context.WithTimeout(tickCtx, 5*time.Second)
				renewErr := lease.Renew(renewCtx)
				cancelRenew()
				if renewErr == nil {
					lastRenewedAt = time.Now()
					continue
				}
				if errors.Is(renewErr, platform.ErrLeaseLost) || time.Since(lastRenewedAt) >= dramaLeaseTTL-15*time.Second {
					slog.Warn("drama lease lost or renewal timed out, cancelling tick", "project", projectID, "elapsed", time.Since(lastRenewedAt), "error", renewErr)
					cancelTick()
					return
				}
			}
		}
	}()
	if err := s.tickDramaWithContext(tickCtx, production); err != nil {
		slog.Warn("drama tick failed", "project", projectID, "error", err)
		// 出错时推进 updated_at，让坏数据或缺失项目排到队尾，防止占满调度上限饿死其他项目。
		_ = s.repo.TouchDramaProduction(projectID)
	}
	close(stopRenew)
	<-renewDone
	cancelTick()
	lease.Release()
}

// dramaRun 是一次 tick 内的工作集，避免同一 tick 反复读库。
type dramaRun struct {
	s               *Service
	production      *model.DramaProduction
	project         *model.Project
	settings        DramaSettings
	settingsInvalid bool
	meta            dramaBibleMeta
	casts           []model.DramaCast
	castByID        map[string]*model.DramaCast
	active          map[string]bool
	// running 是各并发池（见 dramaDispatchPool）正在运行的作业数。
	running            map[string]int
	newJobs            []model.DramaJob
	pendingShotDeletes map[string]bool
	// imageSizes 缓存本轮调度中“期望画幅 → 模型尺寸参数”的换算，避免每张参考图重复读取能力合同。
	imageSizes map[string]dramaImageRequest
}

func dramaJobKey(kind, episodeID, shotID, castID string) string {
	if kind == model.DramaJobCompose {
		kind = model.DramaJobRender
	}
	return kind + "|" + episodeID + "|" + shotID + "|" + castID
}

func (s *Service) tickDrama(productionRow *model.DramaProduction) error {
	return s.tickDramaWithContext(context.Background(), productionRow)
}

func (s *Service) tickDramaWithContext(ctx context.Context, productionRow *model.DramaProduction) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	fresh, err := s.repo.DramaProduction(productionRow.ProjectID)
	if err != nil {
		return err
	}
	productionRow = fresh
	project, err := s.repo.ProjectForUser(productionRow.UserID, productionRow.ProjectID)
	if err != nil {
		return err
	}
	settings, settingsErr := parseDramaSettingsStrict(productionRow.SettingsJSON)
	run := &dramaRun{s: s, production: productionRow, project: project, settings: settings, settingsInvalid: settingsErr != nil, meta: parseDramaBibleMeta(productionRow.BibleJSON)}
	run.pendingShotDeletes, err = s.repo.PendingDramaShotEpisodes(project.ID)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	status := productionRow.Status
	if err := run.syncJobs(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// 仍同步已提交的任务和账单，但普通及获准在暂停时运行的作业都不能用缺失的配置派单。
	if run.settingsInvalid {
		if status == model.DramaStatusRunning {
			slog.Warn("drama settings invalid, pausing dispatch", "project", project.ID)
			run.production.Status, run.production.PauseReason = model.DramaStatusPaused, dramaSettingsPauseReason
		}
		return s.repo.SaveDramaProductionProgress(run.production, status, run.production.Status != status)
	}
	if run.production.Status == model.DramaStatusRunning {
		if err := normalizeLegacyCastImageStatus(s.repo, run.production.ProjectID); err != nil {
			return err
		}
		if err := run.loadCasts(); err != nil {
			return err
		}
		if err := run.plan(); err != nil {
			return err
		}
		now := time.Now()
		run.production.LastTickAt = &now
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.repo.CreateDramaJobs(run.newJobs); err != nil {
		return err
	}
	if err := run.dispatch(); err != nil {
		return err
	}
	return s.repo.SaveDramaProductionProgress(run.production, status, run.production.Status != status)
}

// normalizeLegacyCastImageStatus 把 image_status 为 NULL 的历史设定行归一为 draft，不修改 updated_at。
// 功能上线前的设定行 image_status 为 NULL，GORM 扫进 string 会变成空串，与“从未请求（放行后自动生成）”
// 混淆后每轮都被重新排队；归一后由 dramaCastHasImageBrief 等既有条件决定能否生成。空串写入也可能落成 NULL，须落库归一。
func normalizeLegacyCastImageStatus(repo *repository.Repository, projectID string) error {
	return repo.NormalizeLegacyDramaCastImageStatus(projectID)
}

func (r *dramaRun) loadCasts() error {
	if r.castByID != nil {
		return nil
	}
	casts, err := r.s.repo.DramaCasts(r.production.ProjectID)
	if err != nil {
		return err
	}
	r.casts = casts
	r.castByID = make(map[string]*model.DramaCast, len(casts))
	for i := range r.casts {
		r.castByID[r.casts[i].ID] = &r.casts[i]
	}
	return nil
}

// syncJobs 读取已派发任务的终态并写回业务对象。
func (r *dramaRun) syncJobs() error {
	jobs, err := r.s.repo.DramaJobsByStatus(r.project.ID, model.DramaJobQueued, model.DramaJobRunning)
	if err != nil {
		return err
	}
	failedRecoverable, err := r.s.repo.RecoverableFailedDramaJobs(r.project.ID, time.Now().Add(-24*time.Hour))
	if err != nil {
		return err
	}
	if len(failedRecoverable) > 0 {
		jobs = append(jobs, failedRecoverable...)
	}
	taskIDs := make([]string, 0, len(jobs))
	for i := range jobs {
		if (jobs[i].Status == model.DramaJobRunning || jobs[i].Status == model.DramaJobFailed) && strings.TrimSpace(jobs[i].TaskID) != "" {
			taskIDs = append(taskIDs, jobs[i].TaskID)
		}
	}
	tasksByID, batchErr := r.s.repo.TasksByIDs(taskIDs)
	tasksLoaded := batchErr == nil
	r.active = map[string]bool{}
	r.running = map[string]int{}
	for i := range jobs {
		job := &jobs[i]
		condenseHeld := false
		if job.Status == model.DramaJobFailed {
			// 暂停后掉出运行中列表的可恢复失败：拉回运行并重新排队下载/保存。
			var preloaded *model.Task
			if tasksLoaded {
				preloaded = tasksByID[job.TaskID]
			}
			if err := r.recoverFailedJobMediaWithTask(job, preloaded, tasksLoaded); err != nil {
				var deferred *dramaSyncDeferred
				if !errors.As(err, &deferred) {
					return err
				}
				slog.Warn("drama recoverable job sync deferred", "project", r.project.ID, "job", job.ID, "error", deferred.err)
			}
		} else if job.Status == model.DramaJobRunning {
			var preloaded *model.Task
			if tasksLoaded {
				preloaded = tasksByID[job.TaskID]
			}
			if err := r.syncRunningJobWithTask(job, preloaded, tasksLoaded); err != nil {
				var deferred *dramaSyncDeferred
				if !errors.As(err, &deferred) {
					return err
				}
				// 任务或账单暂时读不到、或订单还没结算：本作业保持运行、下一轮再读，不按失败或 0 花费落账。
				// 不中断本轮，前面已回写的作业花费随本轮进度一起保存。等待结算与后台抽尾帧是正常过程，不记告警。
				var pending *dramaPendingBilling
				var tail *dramaPendingTail
				condenseHeld = errors.Is(deferred.err, errDramaCondensePaused)
				if !errors.As(deferred.err, &pending) && !errors.As(deferred.err, &tail) && !condenseHeld {
					slog.Warn("drama job sync deferred", "project", r.project.ID, "job", job.ID, "error", deferred.err)
				}
			}
		}
		if job.Status == model.DramaJobQueued || job.Status == model.DramaJobRunning {
			r.active[dramaJobKey(job.Kind, job.EpisodeID, job.ShotID, job.CastID)] = true
			if job.Status == model.DramaJobRunning && !condenseHeld {
				r.running[dramaRunningPool(job)]++
			}
		}
	}
	return nil
}

// dramaTaskMediaRecoveryRetryable 表示失败任务仍有作品恢复检查点且未用尽自动重试窗口。
func (s *Service) dramaTaskMediaRecoveryRetryable(task *model.Task) bool {
	if task == nil || task.Status != model.TaskStatusFailed || strings.TrimSpace(task.MediaRecoveryJSON) == "" {
		return false
	}
	// 下载工作线程已判为终态（例如 403）时，不能用剩余次数重新打开自动恢复。
	if diagnostic := taskExecutionDiagnostic(task); diagnostic != nil && diagnostic.Phase == "result_persistence" {
		return false
	}
	checkpoint, err := s.decodeMediaCheckpoint(task)
	if err != nil {
		return false
	}
	return checkpoint.Attempts < len(mediaRecoveryDelays) && time.Since(checkpoint.StartedAt) < 20*time.Minute
}

// recoverFailedJobMedia 把“上游已成功、本地保存失败”的作业重新置为运行并排队恢复下载。
func (r *dramaRun) recoverFailedJobMedia(job *model.DramaJob) error {
	return r.recoverFailedJobMediaWithTask(job, nil, false)
}

func (r *dramaRun) recoverFailedJobMediaWithTask(job *model.DramaJob, preloaded *model.Task, tasksLoaded bool) error {
	if strings.TrimSpace(job.TaskID) == "" {
		return nil
	}
	task := preloaded
	if !tasksLoaded {
		var err error
		task, err = r.s.repo.Task(job.TaskID)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return &dramaSyncDeferred{err: err}
		}
	}
	if !r.s.dramaTaskMediaRecoveryRetryable(task) || task.UserID != r.project.UserID || !dramaMediaTaskMatchesJob(task, job) {
		return nil
	}
	next := *job
	err := r.s.repo.Transaction(func(repo *repository.Repository) error {
		if err := resumeDramaMediaJob(repo, &next, false); err != nil {
			return err
		}
		return repo.RequeueTaskMediaRecovery(task, task.MediaRecoveryJSON)
	})
	if errors.Is(err, repository.ErrTaskStateConflict) || errors.Is(err, repository.ErrDramaJobChanged) {
		return nil
	}
	if err != nil {
		return &dramaSyncDeferred{err: err}
	}
	*job = next
	r.s.wakeTaskDispatcher()
	return nil
}

// 仅在已知可恢复时保留原作业。载荷、模型配置或结果内容错误仍走原来的失败处理。
func retryableDramaJobError(err error) bool {
	var modelErr *ModelError
	if errors.As(err, &modelErr) {
		return false
	}
	var appErr *AppError
	if errors.As(err, &appErr) {
		return appErr.Retryable
	}
	var pgErr interface{ SQLState() string }
	if errors.As(err, &pgErr) {
		switch pgErr.SQLState() {
		case "40001", "40P01", "55P03": // 序列化冲突、死锁、锁暂不可用
			return true
		}
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "database is locked") || strings.Contains(message, "database table is locked") || strings.Contains(message, "database is busy")
}

// dramaSyncDeferred 表示任务、账单或结果暂时无法读写，本轮跳过、下一轮重试。
type dramaSyncDeferred struct{ err error }

func (e *dramaSyncDeferred) Error() string { return e.err.Error() }

func (r *dramaRun) syncRunningJob(job *model.DramaJob) error {
	return r.syncRunningJobWithTask(job, nil, false)
}

func (r *dramaRun) syncRunningJobWithTask(job *model.DramaJob, preloaded *model.Task, tasksLoaded bool) error {
	task := preloaded
	if !tasksLoaded {
		var err error
		task, err = r.s.repo.Task(job.TaskID)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return r.failJob(job, "任务记录丢失")
		}
		if err != nil {
			// 读库出错不等于任务丢失：已付费的生成结果可能还在，不能直接判失败。
			return &dramaSyncDeferred{err: err}
		}
	}
	if task == nil || task.UserID != r.project.UserID || task.ProjectID != job.ProjectID {
		return r.failJob(job, "任务记录丢失或无权访问")
	}
	switch task.Status {
	case model.TaskStatusSucceeded:
		return r.applyCompletedJob(job, task)
	case model.TaskStatusFailed, model.TaskStatusCancelled:
		// 上游已出结果、仅本地下载/保存失败：若仍有自动重试额度则重新排队恢复，
		// 不把设定/段标失败，也不因作品暂停而丢掉已付费结果。
		mediaFailed := task.Status == model.TaskStatusFailed && (job.Kind == model.DramaJobCastImage || job.Kind == model.DramaJobSegmentVideo)
		if mediaFailed {
			if !dramaMediaTaskMatchesJob(task, job) {
				return r.failJob(job, "原媒体任务与当前作业不匹配，请核对任务记录")
			}
			id, err := dramaTaskResource(task)
			if err != nil {
				return r.failJob(job, err.Error())
			}
			if id != "" {
				return r.applyCompletedJob(job, task)
			}
		}
		if mediaFailed && r.s.dramaTaskMediaRecoveryRetryable(task) {
			if err := r.s.repo.RequeueTaskMediaRecovery(task, task.MediaRecoveryJSON); err != nil {
				if !errors.Is(err, repository.ErrTaskStateConflict) {
					return &dramaSyncDeferred{err: err}
				}
			} else {
				r.s.wakeTaskDispatcher()
			}
			return nil
		}
		reason := firstNonEmpty(task.Error, "生成失败")
		canResubmit, err := r.settleTaskAttempt(job, task, reason)
		if err != nil {
			return err
		}
		if !canResubmit {
			return r.failJob(job, dramaBillingReviewReason+reason)
		}
		if dramaKeyframePending(job) {
			if !mediaFailed || task.MediaRecoveryJSON != "" {
				return r.failJob(job, firstNonEmpty(task.Error, "关键帧已取消或需要恢复"))
			}
			return r.finishSegmentKeyframe(job, task, firstNonEmpty(task.Error, "关键帧生成失败"))
		}
		if isDramaRecoveryTask(task) || r.settingsInvalid {
			return r.failJob(job, reason)
		}
		if retried, err := r.scheduleDramaRetry(job, task); err != nil || retried {
			return err
		}
		return r.failJob(job, reason)
	}
	return nil
}

func (r *dramaRun) applyCompletedJob(job *model.DramaJob, task *model.Task) error {
	if _, err := r.settleTaskAttempt(job, task, ""); err != nil {
		return err
	}
	if dramaKeyframePending(job) {
		if !dramaMediaTaskMatchesJob(task, job) {
			return r.failJob(job, "关键帧任务与当前作业不匹配，请核对任务记录")
		}
		return r.finishSegmentKeyframe(job, task, "")
	}
	if reading, err := dramaJobSkillReading(job); err != nil {
		return r.failJob(job, "读取作业写作技能失败："+err.Error())
	} else if reading != nil {
		return r.queueDramaSkillWriter(job, reading, task.ID)
	}
	if job.Kind == model.DramaJobBible {
		return r.applyBibleJob(job, task)
	}
	if r.settingsInvalid && job.Kind == model.DramaJobScript {
		// 分镜时长依赖作品设置和视频模型。保留已结算的原任务，设置修复后再拆镜。
		return nil
	}
	if applyErr := r.applyJob(job, task); applyErr != nil {
		if errors.Is(applyErr, repository.ErrDramaRewriteStale) || errors.Is(applyErr, errDramaTargetRemoved) {
			return r.cancelObsoleteJob(job)
		}
		var deferred *dramaSyncDeferred
		if errors.As(applyErr, &deferred) {
			return applyErr
		}
		var next *dramaJobContinued
		if errors.As(applyErr, &next) {
			if job.TaskID == next.taskID {
				return nil
			}
			previousTaskID := job.TaskID
			job.TaskID, job.CostMicrocredits = next.taskID, 0
			return r.s.repo.BindDramaJobTask(job, model.DramaJobRunning, previousTaskID)
		}
		var issue *dramaResultIssue
		if errors.As(applyErr, &issue) {
			return r.failJob(job, issue.message)
		}
		var textIssue *dramaTextOutputIssue
		if errors.As(applyErr, &textIssue) {
			return r.resolveInvalidTextOutput(job, textIssue)
		}
		if retryableDramaJobError(applyErr) {
			return &dramaSyncDeferred{err: applyErr}
		}
		return r.failJob(job, "结果处理失败（保留原任务，重试不重复生成）："+applyErr.Error())
	}
	// 精简等后续步骤可能已换绑任务。旧结果不能将新任务或用户已取消的作业标为成功。
	if job.Status != model.DramaJobRunning || job.TaskID != task.ID {
		return nil
	}
	now := time.Now()
	next := *job
	next.Status, next.FinishedAt, next.Error = model.DramaJobSucceeded, &now, ""
	if err := r.s.repo.BindDramaJobTask(&next, model.DramaJobRunning, task.ID); err != nil {
		if errors.Is(err, repository.ErrDramaJobChanged) {
			return nil
		}
		return err
	}
	*job = next
	return nil
}

// 结算和自动重试共用一次订单查询。中断恢复时仅失败任务需要复核退款状态，不重复记账。
func (r *dramaRun) settleTaskAttempt(job *model.DramaJob, task *model.Task, reason string) (bool, error) {
	recorded := dramaAttemptRecorded(job, task.ID)
	if recorded && reason == "" {
		return false, nil
	}
	cost, canResubmit, err := r.taskSettlement(task)
	if err != nil {
		return false, &dramaSyncDeferred{err: err}
	}
	if recorded {
		return canResubmit, nil
	}
	previousAttempts := job.AttemptsJSON
	job.CostMicrocredits = cost
	recordDramaAttempt(job, task.ID, string(task.Status), reason, cost)
	// 先原子保存去重记录与作品花费，再处理结果；中断恢复只重做结果应用。
	if err := r.s.repo.RecordDramaJobCost(job, previousAttempts); err != nil {
		job.AttemptsJSON = previousAttempts
		return false, &dramaSyncDeferred{err: err}
	}
	r.production.SpentMicrocredits += cost
	return canResubmit, nil
}

// dramaResultIssue 是生成结果本身不合格（例如参考图画幅不符）：任务已成功结算，失败原因原样展示给用户。
type dramaResultIssue struct{ message string }

func (e *dramaResultIssue) Error() string { return e.message }

// dramaJobContinued 表示结果需要同一作业再跑一轮（例如段提示词超长时自动精简），taskID 是已提交的新任务。
type dramaJobContinued struct{ taskID string }

func (e *dramaJobContinued) Error() string { return "作业继续运行：" + e.taskID }

// dramaTextOutputIssue 表示文本模型已经返回结果，但分镜或段提示词需要重新生成。
// 这类错误只允许自动重写一次，额度、权限和模型能力错误仍进入待处理。
type dramaTextOutputIssue struct {
	message           string
	condenseExhausted bool
	timingConflict    bool
}

func (e *dramaTextOutputIssue) Error() string { return e.message }

func (r *dramaRun) resolveInvalidTextOutput(job *model.DramaJob, issue *dramaTextOutputIssue) error {
	var payload dramaRevisionPayload
	if err := json.Unmarshal([]byte(job.PayloadJSON), &payload); err != nil {
		return err
	}
	next := *job
	retainScript := job.Kind == model.DramaJobScript && (payload.TimingFailed || issue.timingConflict)
	if retainScript {
		payload.TimingFailed = true
		encoded, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		next.PayloadJSON = string(encoded)
	} else {
		next.TaskID = ""
	}
	if !retainScript && job.Attempt < dramaPromptAutoRewriteLimit && !issue.condenseExhausted {
		next.Status, next.Error, next.StartedAt, next.FinishedAt = model.DramaJobQueued, "", nil, nil
		next.Attempt++
		recordDramaAttempt(&next, "", dramaAttemptAutoRewrite, issue.message, 0)
	} else {
		now := time.Now()
		next.Status, next.Error, next.FinishedAt = model.DramaJobFailed, issue.message, &now
		if job.Attempt > 0 && !retainScript {
			next.Error = "自动重写后仍未通过：" + issue.message
		}
	}
	var err error
	if job.Kind == model.DramaJobScript {
		err = r.s.repo.WithDramaEpisodeRevision(job.ProjectID, job.EpisodeID, payload.Revision, func(repo *repository.Repository) error {
			if err := repo.BindDramaJobTask(&next, job.Status, job.TaskID); err != nil {
				return err
			}
			if next.Status == model.DramaJobFailed {
				_, err := repo.UpdateDramaEpisodeIfRevision(job.EpisodeID, payload.Revision, map[string]any{"error": truncateRunes(next.Error, 300)})
				return err
			}
			return nil
		})
	} else {
		err = r.s.repo.ResolveInvalidDramaPrompt(&next, job.TaskID, payload.Revision)
	}
	if errors.Is(err, repository.ErrDramaSegmentChanged) || errors.Is(err, repository.ErrDramaEpisodeRevisionConflict) {
		return r.cancelObsoleteJob(job)
	}
	if err != nil {
		return &dramaSyncDeferred{err: err}
	}
	*job = next
	return nil
}

var errDramaTargetRemoved = errors.New("作业对应的集或剧情段已删除")

func (r *dramaRun) cancelObsoleteJob(job *model.DramaJob) error {
	next := *job
	now := time.Now()
	next.Status, next.FinishedAt = model.DramaJobCanceled, &now
	if err := r.s.repo.BindDramaJobTask(&next, job.Status, job.TaskID); err != nil {
		return &dramaSyncDeferred{err: err}
	}
	*job = next
	return nil
}

// failJob 让失败落到具体镜头或设定上，进入“待处理”而不是卡住整条流水线。
func (r *dramaRun) failJob(job *model.DramaJob, reason string) error {
	now := time.Now()
	next := *job
	next.Status, next.FinishedAt, next.Error = model.DramaJobFailed, &now, truncateRunes(reason, 500)
	err := r.s.repo.Transaction(func(repo *repository.Repository) error {
		// 和取消、派发保持相同的加锁顺序。若作业已换绑，关联状态也随事务回滚。
		if err := markFailedDramaTarget(repo, &next); err != nil {
			return err
		}
		return repo.BindDramaJobTask(&next, job.Status, job.TaskID)
	})
	if errors.Is(err, repository.ErrDramaJobChanged) {
		return nil
	}
	if err != nil {
		return err
	}
	*job = next
	if job.Kind == model.DramaJobBible || job.Kind == model.DramaJobPlan {
		r.production.Status = model.DramaStatusPaused
		r.production.PauseReason = "作品改编失败：" + truncateRunes(reason, 200)
	}
	return nil
}

func markFailedDramaTarget(repo *repository.Repository, job *model.DramaJob) error {
	// 载荷损坏时只结束作业；缺失版本不能当成版本 0 去修改分镜或设定。
	var target struct {
		Revision   *int64 `json:"revision"`
		Incomplete bool   `json:"incomplete"`
	}
	if json.Unmarshal([]byte(job.PayloadJSON), &target) != nil || target.Revision == nil {
		return nil
	}
	switch job.Kind {
	case model.DramaJobCastImage:
		_, err := repo.UpdateDramaCastRevision(job.CastID, *target.Revision, map[string]any{"image_status": model.DramaMediaFailed})
		return err
	case model.DramaJobSegmentPrompt:
		_, err := repo.UpdateDramaSegmentRevision(job.ShotID, *target.Revision, map[string]any{"prompt_status": model.DramaMediaFailed, "prompt_error": truncateRunes(job.Error, 300)})
		return err
	case model.DramaJobSegmentVideo:
		_, err := repo.UpdateDramaSegmentRevision(job.ShotID, *target.Revision, map[string]any{"video_status": model.DramaMediaFailed, "video_error": job.Error})
		return err
	case model.DramaJobScript, model.DramaJobRender, model.DramaJobCompose:
		episode, err := repo.DramaEpisode(job.ProjectID, job.EpisodeID)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if job.Kind == model.DramaJobCompose && (target.Incomplete || episode.Stage != model.DramaEpisodeRender) {
			return nil
		}
		_, err = repo.UpdateDramaEpisodeIfRevision(episode.ID, *target.Revision, map[string]any{"error": truncateRunes(job.Error, 300)})
		return err
	}
	return nil
}

// recordDramaAttempt 追加一次提交记录；最多保留最近 20 次，供队列详情回看历次请求。
func recordDramaAttempt(job *model.DramaJob, taskID, status, reason string, cost int64) {
	var attempts []DramaJobAttempt
	_ = json.Unmarshal([]byte(job.AttemptsJSON), &attempts)
	if taskID != "" {
		for _, attempt := range attempts {
			if attempt.TaskID == taskID {
				return
			}
		}
	}
	attempts = append(attempts, DramaJobAttempt{TaskID: taskID, Status: status, Error: truncateRunes(reason, 500), CostMicrocredits: cost, At: time.Now().Format(time.RFC3339)})
	if len(attempts) > 20 {
		attempts = attempts[len(attempts)-20:]
	}
	encoded, _ := json.Marshal(attempts)
	job.AttemptsJSON = string(encoded)
}

func dramaAttemptRecorded(job *model.DramaJob, taskID string) bool {
	var attempts []DramaJobAttempt
	_ = json.Unmarshal([]byte(job.AttemptsJSON), &attempts)
	for _, a := range attempts {
		if a.TaskID == taskID {
			return true
		}
	}
	return false
}

func (r *dramaRun) enqueue(kind, episodeID, shotID, castID string, priority int, label string, payload any) bool {
	if r.active == nil {
		r.active = map[string]bool{}
	}
	key := dramaJobKey(kind, episodeID, shotID, castID)
	if r.active[key] {
		return false
	}
	r.active[key] = true
	now := time.Now()
	job := model.DramaJob{ID: newID(), ProjectID: r.project.ID, Status: model.DramaJobQueued, Kind: kind, EpisodeID: episodeID, ShotID: shotID, CastID: castID, Priority: priority, Label: truncateRunes(label, 200), CreatedAt: now, UpdatedAt: now}
	if payload != nil {
		encoded, _ := json.Marshal(payload)
		job.PayloadJSON = string(encoded)
	}
	r.newJobs = append(r.newJobs, job)
	return true
}

type dramaPlanPayload struct {
	Start         int    `json:"start"`
	End           int    `json:"end"`
	InvalidOutput string `json:"invalidOutput,omitempty"`
}

// plan 根据业务对象的当前状态推导需要的工作；它是幂等的，重复执行只会跳过已排队项。
func (r *dramaRun) plan() error {
	p := r.production
	if p.Stage == model.DramaStageBible {
		return r.planBible()
	}
	chapters, err := r.s.repo.DramaChapterSummaries(r.project.ID)
	if err != nil {
		return err
	}
	if !p.PlanDone {
		if p.PlanCursor >= len(chapters) {
			p.PlanDone = true
		} else if r.settings.EpisodeMode == DramaEpisodeModeChapter {
			// 规划中途改成按章分集：剩余章节直接分组建集，在途的规划结果因游标前移作废。
			if err := r.groupRemainingChapters(chapters); err != nil {
				return err
			}
			if p.Status == model.DramaStatusPaused {
				return nil
			}
		} else if !r.active[dramaJobKey(model.DramaJobPlan, "", "", "")] {
			end, runes := p.PlanCursor, 0
			for end < len(chapters) && end-p.PlanCursor < dramaPlanBatchChapters && (runes == 0 || runes+chapters[end].WordCount <= dramaPlanBatchRunes) {
				runes += chapters[end].WordCount
				end++
			}
			r.enqueue(model.DramaJobPlan, "", "", "", dramaPriorityPlan, fmt.Sprintf("分集规划：第 %d-%d 章", p.PlanCursor+1, end), dramaPlanPayload{Start: p.PlanCursor, End: end})
		}
	}
	for i := range r.casts {
		cast := &r.casts[i]
		if !dramaCastImageRequested(*cast, r.settings, p) {
			continue
		}
		// 造型以角色本体参考图为底图：优先复用本轮已加载的 r.castByID，避免每轮 N+1 查库。
		if cast.ParentID != "" {
			base, ok := r.castByID[cast.ParentID]
			switch {
			case !ok:
				if err := r.failCastLook(cast, "角色本体已被删除，无法生成造型参考图"); err != nil {
					return err
				}
				continue
			case base.ImageStatus == model.DramaMediaFailed:
				if err := r.failCastLook(cast, "角色本体参考图生成失败，请先重试本体"); err != nil {
					return err
				}
				continue
			case base.ImageStatus != model.DramaMediaReady:
				// 本体排队、生成中或尚未请求：造型先不排队，等本体就绪后的下一轮再排。
				continue
			}
		}
		r.enqueue(model.DramaJobCastImage, "", "", cast.ID, castImagePriority(cast.Position), "参考图："+cast.Name, nil)
	}
	episodes, err := r.s.repo.DramaEpisodes(r.project.ID)
	if err != nil {
		return err
	}
	segmentsByEpisode, err := r.s.repo.DramaSegmentsByProject(r.project.ID)
	if err != nil {
		return err
	}
	inFlight := 0
	var activeVideoEpisodes []string
	for i := range episodes {
		episode := &episodes[i]
		if !r.usesEpisodeWindow(episode, segmentsByEpisode[episode.ID]) {
			continue
		}
		inFlight++
		if episode.Stage == model.DramaEpisodeVideo {
			activeVideoEpisodes = append(activeVideoEpisodes, episode.ID)
		}
	}
	// 只有窗口已满且有失败的主角参考图时，才批量读取镜头判断哪些集在等待主角。
	if inFlight >= dramaEpisodeWindow && len(activeVideoEpisodes) > 0 && r.settings.StrictCastReferences && slices.ContainsFunc(r.casts, dramaCoreCharacterFailed) {
		shots, err := r.s.repo.DramaShotsByEpisodeIDs(activeVideoEpisodes)
		if err != nil {
			return err
		}
		shotsByEpisode := map[string][]model.DramaShot{}
		for _, shot := range shots {
			shotsByEpisode[shot.EpisodeID] = append(shotsByEpisode[shot.EpisodeID], shot)
		}
		for id, episodeShots := range shotsByEpisode {
			if slices.ContainsFunc(segmentsByEpisode[id], func(segment model.DramaSegment) bool {
				return (segment.VideoStatus == "" || segment.VideoStatus == model.DramaMediaQueued) && len(dramaFailedCoreCharacters(segment.SegmentIndex, episodeShots, r.castLookup)) > 0
			}) {
				inFlight--
			}
		}
	}
	allDone := p.PlanDone && len(episodes) > 0
	for i := range episodes {
		episode := &episodes[i]
		if episode.Stage != model.DramaEpisodeDone || episode.FinalStale {
			allDone = false
		}
		loadedStage := episode.Stage
		if r.pendingShotDeletes[episode.ID] {
			continue
		}
		if loadedStage == model.DramaEpisodeRender || (loadedStage == model.DramaEpisodeDone && !episode.FinalStale) {
			continue
		}
		if episode.Stage == model.DramaEpisodeQueued {
			if inFlight >= dramaEpisodeWindow {
				continue
			}
			episode.Stage = model.DramaEpisodeScript
			inFlight++
		}
		if err := r.advanceEpisode(episode, loadedStage, segmentsByEpisode[episode.ID]); err != nil {
			return err
		}
	}
	// 完整视频提示词只花文本费用，剧本一写好就撰写，不受手动生图放行限制。
	segments, err := r.s.repo.PendingDramaSegments(r.project.ID)
	if err != nil {
		return err
	}
	episodeByID := map[string]model.DramaEpisode{}
	for _, episode := range episodes {
		episodeByID[episode.ID] = episode
	}
	for _, segment := range segments {
		episode := episodeByID[segment.EpisodeID]
		if r.pendingShotDeletes[episode.ID] {
			continue
		}
		if episode.RewriteReviewRequired && episode.Stage == model.DramaEpisodeScript {
			continue
		}
		number := episode.Number
		r.enqueue(model.DramaJobSegmentPrompt, segment.EpisodeID, segment.ID, "", segmentPriority(dramaRankPrompt, number, segment.SegmentIndex), fmt.Sprintf("第 %d 集第 %d 段 视频提示词", number, segment.SegmentIndex+1), nil)
		allDone = false
	}
	if allDone {
		p.Status, p.Stage = model.DramaStatusCompleted, model.DramaStageDone
	}
	return nil
}

// failCastLook 把等待本体的造型落为失败，并写一条失败作业供「待处理」展示原因；
// 按造型版本号更新，同一次失败只落一条记录。
func (r *dramaRun) failCastLook(cast *model.DramaCast, reason string) error {
	applied, err := r.s.repo.UpdateDramaCastRevision(cast.ID, cast.Revision, map[string]any{"image_status": model.DramaMediaFailed})
	if err != nil || !applied {
		return err
	}
	cast.ImageStatus = model.DramaMediaFailed
	now := time.Now()
	job := model.DramaJob{
		ID: newID(), ProjectID: r.project.ID, Status: model.DramaJobFailed, Kind: model.DramaJobCastImage, CastID: cast.ID,
		Priority: castImagePriority(cast.Position), Label: truncateRunes("参考图："+cast.Name, 200), Error: truncateRunes(reason, 500),
		CreatedAt: now, UpdatedAt: now, FinishedAt: &now,
	}
	r.newJobs = append(r.newJobs, job)
	return nil
}

func (r *dramaRun) manualMedia() bool { return r.settings.MediaMode == DramaMediaManual }

func (r *dramaRun) assetsReleased() bool { return !r.manualMedia() || r.production.AssetsReleased }

// 手动模式下“全部放行”只排队当时的草稿，后来新增的草稿需单独请求。视频等待和参考图排队共用此判断。
func dramaCastImageRequested(cast model.DramaCast, settings DramaSettings, p *model.DramaProduction) bool {
	if cast.Locked || !dramaCastHasImageBrief(cast) {
		return false
	}
	switch cast.ImageStatus {
	case model.DramaMediaQueued:
		return true
	case "":
		return p.Status == model.DramaStatusRunning && (settings.MediaMode != DramaMediaManual || p.AssetsReleased)
	case model.DramaMediaDraft:
		return p.Status == model.DramaStatusRunning && settings.MediaMode != DramaMediaManual
	}
	return false
}

// 需要人工处理的集仍可推进其余段，但不占用后续集的启动窗口。
func (r *dramaRun) usesEpisodeWindow(e *model.DramaEpisode, segments []model.DramaSegment) bool {
	if r.mediaHeld(e) {
		return false
	}
	switch e.Stage {
	case model.DramaEpisodeScript:
		return e.Error == ""
	case model.DramaEpisodePrompts, model.DramaEpisodeVideo:
		for _, segment := range segments {
			if segment.PromptStatus != "" && !mediaBusyStatus(segment.PromptStatus) && !dramaPromptReady(segment) {
				return false
			}
			switch segment.VideoStatus {
			case model.DramaMediaFailed, model.DramaMediaSkipped, model.DramaMediaStale:
				return false
			}
		}
		return len(segments) > 0
	}
	return false
}

// mediaHeld 表示用户尚未放行本集的参考图和段视频。
func (r *dramaRun) mediaHeld(episode *model.DramaEpisode) bool {
	return dramaMediaHeld(r.settings, episode)
}

func dramaMediaHeld(settings DramaSettings, e *model.DramaEpisode) bool {
	return e.RewriteReviewRequired || (settings.MediaMode == DramaMediaManual && !e.MediaReleased && (e.Stage == model.DramaEpisodePrompts || e.Stage == model.DramaEpisodeReview || e.Stage == model.DramaEpisodeVideo))
}

func (r *dramaRun) sampleBlocked(episode *model.DramaEpisode) bool {
	return r.settings.ReviewMode == DramaReviewSample && !r.production.SampleApproved && episode.Number != 1
}

func (r *dramaRun) needsReview(e *model.DramaEpisode) bool {
	return r.settings.ReviewMode == DramaReviewEvery && !e.Approved
}

// advanceEpisode 推进单集：剧本 → 段提示词 → 审阅 → 段视频 → 成片。
func (r *dramaRun) advanceEpisode(e *model.DramaEpisode, loadedStage string, segments []model.DramaSegment) error {
	var err error
	label := fmt.Sprintf("第 %d 集", e.Number)
	// 从画布采用的视频可能只写入了视频（Agent 在事务内采用不做存储 IO），尾帧在后台补抽，不阻塞调度循环；
	// 补抽结果按段版本写回，完成后唤醒调度，下一段在下一轮拿到首帧。
	started := false
	for _, segment := range segments {
		if segment.VideoStatus != model.DramaMediaReady || segment.VideoResourceID == "" || segment.TailFrameResourceID != "" {
			continue
		}
		s, userID, segment := r.s, r.project.UserID, segment
		started = s.startDramaTail(dramaTailSourceKey(segment.VideoResourceID, segment.VideoContentDurationMs), func() error {
			if err := s.backfillDramaSegmentTail(userID, segment); err != nil {
				slog.Warn("drama tail backfill failed", "project", segment.ProjectID, "segment", segment.ID, "error", err)
			}
			return nil
		}) || started
	}
	if started {
		// 后台执行器可能已同步跑完（测试），按最新状态推进本集。
		if segments, err = r.s.repo.DramaSegments(e.ID); err != nil {
			return err
		}
	}
	if !e.RewriteReviewRequired && (e.Stage == model.DramaEpisodePrompts || e.Stage == model.DramaEpisodeReview || e.Stage == model.DramaEpisodeVideo) {
		for _, segment := range segments {
			if segment.VideoStatus == model.DramaMediaQueued {
				r.enqueueSegmentVideo(e, segment)
			}
		}
	}
	switch e.Stage {
	case model.DramaEpisodeScript:
		if e.Error != "" || e.RewriteReviewRequired || r.active[dramaJobKey(model.DramaJobScript, e.ID, "", "")] {
			break
		}
		handled, err := r.applyDirectStoryboard(e)
		if err != nil {
			return err
		}
		if handled {
			// 分镜已直接写入（阶段与版本由 ApplyDramaScript 更新）或已记录错误，本轮不再回写阶段。
			return nil
		}
		r.enqueue(model.DramaJobScript, e.ID, "", "", episodePriority(dramaRankScript, e.Number), label+" 剧本与分镜", nil)
	case model.DramaEpisodePrompts:
		ready := len(segments) > 0
		for _, seg := range segments {
			if !dramaPromptReady(seg) {
				ready = false
			}
		}
		if ready {
			e.Stage = model.DramaEpisodeReview
		} else if _, err := r.enqueueSegmentVideos(e, segments, r.needsReview(e)); err != nil {
			return err
		}
	case model.DramaEpisodeReview:
		if e.RewriteReviewRequired || r.sampleBlocked(e) || r.needsReview(e) {
			break
		}
		if !r.mediaHeld(e) {
			e.Stage = model.DramaEpisodeVideo
			break
		}
		// 逐段生成完毕后可直接成片，无需放行整集的其他生图请求。
		if len(segments) > 0 {
			for _, segment := range segments {
				if !dramaSegmentVideoDone(segment) {
					return nil
				}
			}
			e.Stage = model.DramaEpisodeRender
		}
	case model.DramaEpisodeVideo:
		if r.needsReview(e) {
			// 逐段生成会把本集推到视频阶段；未确认的集退回审阅，只生成用户点过的段，确认整集后再生成其余段。
			e.Stage = model.DramaEpisodeReview
			break
		}
		ready, err := r.enqueueSegmentVideos(e, segments, false)
		if err != nil {
			return err
		}
		if ready {
			e.Stage = model.DramaEpisodeRender
		}
	case model.DramaEpisodeDone:
		if e.FinalStale {
			e.Stage = model.DramaEpisodeVideo
		}
	}
	if e.Stage != loadedStage {
		_, err = r.s.repo.UpdateDramaEpisodeIfRevision(e.ID, e.Revision, map[string]any{"stage": e.Stage})
	}
	return err
}

func (r *dramaRun) enqueueSegmentVideo(episode *model.DramaEpisode, segment model.DramaSegment) {
	var payload any
	if segment.VideoStatus == model.DramaMediaQueued {
		payload = dramaRevisionPayload{Revision: segment.Revision}
	}
	r.enqueue(model.DramaJobSegmentVideo, episode.ID, segment.ID, "", segmentPriority(dramaRankVideo, episode.Number, segment.SegmentIndex), fmt.Sprintf("第 %d 集 第 %d 段视频", episode.Number, segment.SegmentIndex+1), payload)
}

// enqueueSegmentVideos 提交可生成的段视频。尾帧续接时按段序只提交下一段（第 2 段起要等上一段尾帧）；
// 并行出片时本集所有满足条件的段一起提交，由派发并发与渠道排队决定实际出片节奏。
// requestedOnly 时只提交用户明确请求（queued）的段，用于全集尚未进入视频阶段时。返回全部段视频是否就绪。
// 等待条件与 dramaVideoWaitReason 同源，详情页显示的等待原因就是这里卡住的条件。
func (r *dramaRun) enqueueSegmentVideos(e *model.DramaEpisode, segments []model.DramaSegment, requestedOnly bool) (bool, error) {
	if len(segments) == 0 {
		return false, nil
	}
	if r.settings.parallelVideo() || r.settings.VideoContinuity == DramaContinuityScene {
		return r.enqueueParallelSegmentVideos(e, segments, requestedOnly)
	}
	var shots []model.DramaShot
	for i, seg := range segments {
		if dramaSegmentVideoDone(seg) {
			continue
		}
		// Edits mark media stale; only an explicit request may regenerate it.
		wanted := seg.VideoStatus == model.DramaMediaQueued || (!requestedOnly && seg.VideoStatus == "")
		if !wanted {
			return false, nil
		}
		if shots == nil {
			loaded, err := r.s.repo.DramaShots(e.ID)
			if err != nil {
				return false, err
			}
			shots = loaded
		}
		if dramaVideoWaitReason(r.settings, r.production, e, segments, i, shots, r.castLookup, r.episodeCastExtractPending(e.ID), false) == "" {
			r.enqueueSegmentVideo(e, seg)
		}
		return false, nil
	}
	return true, nil
}

// enqueueParallelSegmentVideos 是并行出片的提交：段与段互不依赖，过期、失败或未请求的段只影响自己。
// r.enqueue 按作业键去重，已在队列或生成中的段不会重复提交。
func (r *dramaRun) enqueueParallelSegmentVideos(e *model.DramaEpisode, segments []model.DramaSegment, requestedOnly bool) (bool, error) {
	var shots []model.DramaShot
	ready := true
	for i, seg := range segments {
		if dramaSegmentVideoDone(seg) {
			continue
		}
		ready = false
		wanted := seg.VideoStatus == model.DramaMediaQueued || (!requestedOnly && seg.VideoStatus == "")
		if !wanted {
			continue
		}
		if shots == nil {
			loaded, err := r.s.repo.DramaShots(e.ID)
			if err != nil {
				return false, err
			}
			shots = loaded
		}
		if dramaVideoWaitReason(r.settings, r.production, e, segments, i, shots, r.castLookup, r.episodeCastExtractPending(e.ID), false) == "" {
			r.enqueueSegmentVideo(e, seg)
		}
	}
	return ready, nil
}

func (r *dramaRun) castLookup(id string) (model.DramaCast, bool) {
	cast := r.castByID[id]
	if cast == nil {
		return model.DramaCast{}, false
	}
	return *cast, true
}

// dispatch 按优先级把排队工作提交为生成任务，受各并发池的同时生成数、账号并发与预算约束。
// 挡住提交的条件与 dramaDispatchWaits 同源，详情页和队列显示的等待原因就是这里的判断。
func (r *dramaRun) dispatch() error {
	queued, err := r.s.repo.DramaJobsByStatus(r.project.ID, model.DramaJobQueued)
	if err != nil {
		return err
	}
	sortDramaJobsForDispatch(queued)
	// 分集规划可能在这一轮将作品暂停，不能再用规划前的状态派发普通任务。
	allowGeneration := r.production.Status == model.DramaStatusRunning
	scopedWork := !allowGeneration && slices.ContainsFunc(queued, func(job model.DramaJob) bool { return job.RunWhilePaused })
	if scopedWork {
		if err := r.loadCasts(); err != nil {
			return err
		}
	}
	waits, err := r.queuedVideoWaits(queued, nil)
	if err != nil {
		return err
	}
	r.applyPromptDependencies(queued, waits)
	// 预算按订单口径保守判断：流水线与画布精修的实收加上所有未结算订单的冻结额。每轮只汇总一次，
	// 本轮新提交任务的冻结额逐项累加；同时把流水线实收回写到 spent_microcredits 缓存。
	var committed int64
	budgeted := (allowGeneration || scopedWork) && r.production.BudgetMicrocredits > 0 && len(queued) > 0
	if budgeted {
		totals, err := r.s.dramaBillingTotals(r.production)
		if err != nil {
			return err
		}
		committed = totals.ChargedMicrocredits() + totals.HeldMicrocredits()
		r.production.SpentMicrocredits = totals.PipelineChargedMicrocredits
	}
	for i := range queued {
		job := &queued[i]
		if job.Kind == model.DramaJobRender || job.Kind == model.DramaJobCompose {
			now := time.Now()
			job.Status, job.FinishedAt = model.DramaJobCanceled, &now
			if err := r.s.repo.BindDramaJobTask(job, model.DramaJobQueued, job.TaskID); err != nil && !errors.Is(err, repository.ErrDramaJobChanged) {
				return err
			}
			continue
		}
		if (!allowGeneration && !job.RunWhilePaused) || waits[job.ID] != "" || (job.NextRetryAt != nil && time.Now().Before(*job.NextRetryAt)) {
			continue
		}
		pool := dramaDispatchPool(job.Kind)
		if r.pendingShotDeletes[job.EpisodeID] {
			continue
		}
		if r.running[pool] >= r.settings.poolLimit(pool) {
			continue
		}
		if budgeted && committed >= r.production.BudgetMicrocredits {
			if !allowGeneration {
				if err := r.failJob(job, dramaBudgetPauseReason); err != nil {
					return err
				}
				continue
			}
			r.production.Status, r.production.PauseReason = model.DramaStatusPaused, dramaBudgetPauseReason
			return nil
		}
		task, skip, err := r.submit(job)
		if errors.Is(err, errDramaVideoWaiting) {
			continue
		}
		if errors.Is(err, repository.ErrDramaJobChanged) {
			// 派发期间作业被取消或重试：任务与计费预留已随绑定一起回滚，按最新状态在下一轮处理。
			continue
		}
		var deferred *dramaSyncDeferred
		if errors.As(err, &deferred) {
			return deferred.err
		}
		if err != nil {
			message := err.Error()
			switch {
			case strings.Contains(message, "同时排队或运行的任务最多"):
				return nil
			case strings.Contains(message, "积分不足"):
				if allowGeneration {
					r.production.Status, r.production.PauseReason = model.DramaStatusPaused, dramaCreditsReason
					return nil
				}
			case strings.Contains(message, "维护"):
				return nil
			}
			if retryableDramaJobError(err) {
				return err
			}
			recordDramaAttempt(job, "", "rejected", message, 0)
			if failErr := r.failJob(job, message); failErr != nil {
				return failErr
			}
			allowGeneration = r.production.Status == model.DramaStatusRunning
			continue
		}
		if skip {
			now := time.Now()
			job.Status, job.FinishedAt = model.DramaJobCanceled, &now
			if err := r.s.repo.BindDramaJobTask(job, model.DramaJobQueued, job.TaskID); err != nil && !errors.Is(err, repository.ErrDramaJobChanged) {
				return err
			}
			continue
		}
		if job.Status != model.DramaJobRunning {
			if err := r.s.repo.Transaction(func(repo *repository.Repository) error {
				return bindDramaRunningTask(repo, job, task.ID)
			}); err != nil {
				return err
			}
		}
		r.running[dramaRunningPool(job)]++
		if budgeted && task.BillingOrderID != "" {
			order, err := r.s.repo.BillingOrder(task.BillingOrderID)
			if err != nil {
				// 读不到刚提交任务的冻结额时本轮不再派发，下一轮按订单重新汇总。
				slog.Warn("drama dispatch billing read failed", "project", r.project.ID, "task", task.ID, "error", err)
				return nil
			}
			charged, held, _ := dramaOrderSpend(*order)
			committed += charged + held
		}
	}
	return nil
}

func bindDramaRunningTask(repo *repository.Repository, job *model.DramaJob, taskID string) error {
	bound := *job
	bound.NextRetryAt, bound.Error = nil, ""
	bound.Status, bound.TaskID, bound.CostMicrocredits = model.DramaJobRunning, taskID, 0
	if bound.StartedAt == nil {
		now := time.Now()
		bound.StartedAt = &now
	}
	if job.Kind == model.DramaJobSegmentPrompt || job.Kind == model.DramaJobSegmentVideo || job.Kind == model.DramaJobCastImage {
		var payload dramaRevisionPayload
		if err := json.Unmarshal([]byte(job.PayloadJSON), &payload); err != nil {
			return fmt.Errorf("读取生成任务版本失败：%w", err)
		}
		var updated bool
		var err error
		if job.Kind == model.DramaJobCastImage {
			allowed := []string{"", model.DramaMediaDraft, model.DramaMediaQueued}
			if job.Status == model.DramaJobFailed {
				allowed = []string{model.DramaMediaFailed}
			} else if job.Status == model.DramaJobRunning {
				allowed = []string{model.DramaMediaRunning}
			}
			updated, err = repo.UpdateDramaCastImage(job.ProjectID, job.CastID, payload.Revision, allowed, map[string]any{"image_status": model.DramaMediaRunning})
		} else {
			field := "video_status"
			if job.Kind == model.DramaJobSegmentPrompt {
				field = "prompt_status"
			}
			updated, err = repo.UpdateDramaSegmentRevision(job.ShotID, payload.Revision, map[string]any{field: model.DramaMediaRunning})
		}
		if err != nil {
			return err
		}
		if !updated {
			return repository.ErrDramaJobChanged
		}
	}
	if err := repo.BindDramaJobTask(&bound, job.Status, job.TaskID); err != nil {
		return err
	}
	*job = bound
	return nil
}

// ===== 结果回写 =====

func (r *dramaRun) applyJob(job *model.DramaJob, task *model.Task) error {
	switch job.Kind {
	case model.DramaJobPlan:
		return r.applyPlan(job, task)
	case model.DramaJobScript:
		return r.applyScript(job, task)
	case model.DramaJobCastImage:
		return r.applyCastImage(job, task)
	case model.DramaJobCastExtract:
		return r.applyCastExtract(job, task)
	case model.DramaJobSegmentVideo:
		return r.applySegmentVideo(job, task)
	case model.DramaJobRender, model.DramaJobCompose:
		return r.applyRender(job, task)
	case model.DramaJobSegmentPrompt:
		return r.applySegmentPrompt(job, task)
	}
	return nil
}

func dramaTaskText(task *model.Task) (string, error) {
	var result struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(task.ResultJSON), &result); err != nil || strings.TrimSpace(result.Text) == "" {
		return "", errors.New("模型没有返回文本结果")
	}
	return result.Text, nil
}

func (r *dramaRun) mergeBibleCasts(repo *repository.Repository, bible production.Bible) error {
	existing, err := repo.DramaCasts(r.project.ID)
	if err != nil {
		return err
	}
	// 提前手动创建或跨季导入的设定不能阻止本季提取其余素材；同类型同名只补缺失项。
	// 重名角色存在歧义时保留现状，不把模型提取的造型挂到任意一条角色上。
	byName := map[string][]model.DramaCast{}
	byAlias := map[string]map[string]model.DramaCast{}
	indexAliases := func(cast model.DramaCast) {
		for _, alias := range decodeStringList(cast.AliasesJSON) {
			key := production.NormalizeName(alias)
			if key == "" {
				continue
			}
			if byAlias[key] == nil {
				byAlias[key] = map[string]model.DramaCast{}
			}
			byAlias[key][cast.ID] = cast
		}
	}
	lookNames, lookCounts := map[string]map[string]bool{}, map[string]int{}
	positions := map[string]int{}
	for _, cast := range existing {
		if cast.ParentID == "" {
			key := cast.Kind + "|" + production.NormalizeName(cast.Name)
			byName[key] = append(byName[key], cast)
			if cast.Kind == "character" {
				indexAliases(cast)
			}
			positions[cast.Kind] = max(positions[cast.Kind], cast.Position+1)
		} else {
			if lookNames[cast.ParentID] == nil {
				lookNames[cast.ParentID] = map[string]bool{}
			}
			lookNames[cast.ParentID][production.NormalizeName(cast.LookName)] = true
			lookCounts[cast.ParentID]++
		}
	}
	now := time.Now()
	casts := make([]model.DramaCast, 0, len(bible.Characters)+len(bible.Props)+len(bible.Scenes))
	addBase := func(cast model.DramaCast) model.DramaCast {
		cast.Position = positions[cast.Kind]
		positions[cast.Kind]++
		casts = append(casts, cast)
		key := cast.Kind + "|" + production.NormalizeName(cast.Name)
		byName[key] = append(byName[key], cast)
		return cast
	}
	for index, character := range bible.Characters {
		name := truncateRunes(character.Name, 60)
		key := production.NormalizeName(name)
		matches := byName["character|"+key]
		if len(matches) == 0 {
			for _, cast := range byAlias[key] {
				matches = append(matches, cast)
			}
		}
		if len(matches) > 1 {
			continue
		}
		var base model.DramaCast
		if len(matches) == 1 {
			base = matches[0]
		} else {
			base = addBase(model.DramaCast{ID: newID(), ProjectID: r.project.ID, Kind: "character", Name: name, AliasesJSON: encodeStringList(character.Aliases), Role: truncateRunes(character.Role, 60), Description: truncateRunes(character.Description, 1000), Appearance: truncateRunes(dramaCharacterAppearance(character), 1000), VoiceInstructions: truncateRunes(dramaCharacterVoice(character), 500), Importance: len(bible.Characters) - index, CreatedAt: now, UpdatedAt: now})
			indexAliases(base)
		}
		if lookNames[base.ID] == nil {
			lookNames[base.ID] = map[string]bool{}
		}
		for _, look := range character.Looks {
			key := production.NormalizeName(look.Name)
			if lookNames[base.ID][key] || lookCounts[base.ID] >= production.MaxCharacterLooks {
				continue
			}
			lookCounts[base.ID]++
			lookNames[base.ID][key] = true
			casts = append(casts, model.DramaCast{ID: newID(), ProjectID: r.project.ID, Kind: "character", ParentID: base.ID, Name: base.Name, LookName: truncateRunes(look.Name, 60), Appearance: truncateRunes(look.Appearance, 1000), LookFromChapter: int(look.FromChapter), LookToChapter: int(look.ToChapter), Position: base.Position*100 + lookCounts[base.ID], CreatedAt: now, UpdatedAt: now})
		}
	}
	for _, prop := range bible.Props {
		name := truncateRunes(prop.Name, 60)
		if len(byName["prop|"+production.NormalizeName(name)]) == 0 {
			addBase(model.DramaCast{ID: newID(), ProjectID: r.project.ID, Kind: "prop", Name: name, AliasesJSON: "[]", Description: truncateRunes(prop.Description, 1000), Appearance: truncateRunes(prop.Appearance, 1000), CreatedAt: now, UpdatedAt: now})
		}
	}
	for _, scene := range bible.Scenes {
		name := truncateRunes(scene.Name, 60)
		if len(byName["scene|"+production.NormalizeName(name)]) == 0 {
			addBase(model.DramaCast{ID: newID(), ProjectID: r.project.ID, Kind: "scene", Name: name, AliasesJSON: "[]", Description: truncateRunes(scene.Description, 1000), Appearance: truncateRunes(scene.Appearance, 1000), CreatedAt: now, UpdatedAt: now})
		}
	}
	return repo.CreateDramaCasts(casts)
}

func nonEmpty(values ...string) []string {
	result := []string{}
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			result = append(result, strings.TrimSpace(value))
		}
	}
	return result
}

func (r *dramaRun) applyPlan(job *model.DramaJob, task *model.Task) error {
	var payload dramaPlanPayload
	if err := json.Unmarshal([]byte(job.PayloadJSON), &payload); err != nil {
		return err
	}
	if payload.Start != r.production.PlanCursor {
		// 游标已被其他回写推进，本次结果作废。
		return nil
	}
	text, err := dramaTaskText(task)
	if err != nil {
		return r.rejectDramaPlanOutput(job, payload, task, "", err)
	}
	chapters, err := r.s.repo.DramaChapterSummaries(r.project.ID)
	if err != nil {
		return &dramaSyncDeferred{err: err}
	}
	if payload.End > len(chapters) {
		payload.End = len(chapters)
	}
	batchIDs := make([]string, 0, payload.End-payload.Start)
	for _, chapter := range chapters[payload.Start:payload.End] {
		batchIDs = append(batchIDs, chapter.ID)
	}
	batch, err := r.loadChapters(batchIDs)
	if err != nil {
		return &dramaSyncDeferred{err: err}
	}
	chapterIDs := make(map[int]string, len(batch))
	for _, chapter := range batch {
		chapterIDs[chapter.Index] = chapter.ID
	}
	planned, err := production.ParsePlan(text, batch)
	if err != nil {
		return r.rejectDramaPlanOutput(job, payload, task, text, err)
	}
	next, err := r.s.repo.MaxDramaEpisodeNumber(r.project.ID)
	if err != nil {
		return &dramaSyncDeferred{err: err}
	}
	now := time.Now()
	episodes := make([]model.DramaEpisode, 0, len(planned))
	for _, item := range planned {
		next++
		ids := make([]string, 0, len(item.Chapters))
		for _, index := range item.Chapters {
			ids = append(ids, chapterIDs[index])
		}
		episode := model.DramaEpisode{ID: newID(), ProjectID: r.project.ID, Number: next, Title: truncateRunes(item.Title, 60), Synopsis: truncateRunes(item.Synopsis, 1000), Hook: truncateRunes(item.Hook, 300), Cliffhanger: truncateRunes(item.Cliffhanger, 300), ChapterIDsJSON: encodeStringList(ids), SourceFormat: model.DramaSourceNovel, Stage: model.DramaEpisodeQueued, Revision: 1, CreatedAt: now, UpdatedAt: now}
		episode.Warning = strings.Join(item.Warnings, "；")
		if len(item.SourceWindows) > 0 {
			byID := make(map[string]production.SourceWindow, len(item.SourceWindows))
			for number, window := range item.SourceWindows {
				byID[chapterIDs[number]] = window
			}
			encoded, err := json.Marshal(byID)
			if err != nil {
				return err
			}
			episode.SourceWindowsJSON = string(encoded)
		}
		episodes = append(episodes, episode)
	}
	expected := r.production.PlanCursor
	progress := *r.production
	progress.PlanCursor = payload.End
	progress.PlanDone = payload.End >= len(chapters)
	if err := r.s.repo.AppendDramaEpisodes(&progress, episodes, expected); err != nil {
		return &dramaSyncDeferred{err: err}
	}
	*r.production = progress
	return nil
}

// groupRemainingChapters 把尚未分集的章节按“每 N 章一集”直接建集，写入与模型规划同一游标 CAS。
func (r *dramaRun) groupRemainingChapters(chapters []model.ProjectUnit) error {
	next, err := r.s.repo.MaxDramaEpisodeNumber(r.project.ID)
	if err != nil {
		return err
	}
	episodes, err := groupDramaChapterEpisodes(r.project.ID, next+1, chapters[r.production.PlanCursor:], r.settings.ChaptersPerEpisode, model.DramaSourceNovel, time.Now())
	if err != nil {
		r.production.Status, r.production.PauseReason = model.DramaStatusPaused, "分集失败："+err.Error()
		return nil
	}
	expected := r.production.PlanCursor
	r.production.PlanCursor, r.production.PlanDone = len(chapters), true
	return r.s.repo.AppendDramaEpisodes(r.production, episodes, expected)
}

func (r *dramaRun) applyScript(job *model.DramaJob, task *model.Task) error {
	var payload dramaRevisionPayload
	if err := json.Unmarshal([]byte(job.PayloadJSON), &payload); err != nil {
		return &dramaResultIssue{message: "读取分镜任务版本失败：" + err.Error()}
	}
	episode, err := r.s.repo.DramaEpisode(r.project.ID, job.EpisodeID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return errDramaTargetRemoved
	}
	if err != nil {
		return &dramaSyncDeferred{err: err}
	}
	if episode.Stage != model.DramaEpisodeScript || episode.Revision != payload.Revision || (payload.Rewrite != nil && !episode.RewriteReviewRequired) {
		if payload.Rewrite != nil {
			return repository.ErrDramaRewriteStale
		}
		return nil
	}
	text, err := dramaTaskText(task)
	if err != nil {
		return &dramaTextOutputIssue{message: err.Error()}
	}
	parsed, err := production.ParseScriptWithDiagnostics(text)
	if err != nil {
		return &dramaTextOutputIssue{message: "分镜脚本解析失败：" + err.Error()}
	}
	if payload.TimingFailed {
		if production.NormalizeSourceFormat(episode.SourceFormat) != production.SourceNovel {
			return &dramaTextOutputIssue{message: "本集素材类型已修改，无法沿用已有分镜，请确认后重新改编本集"}
		}
		unchanged, err := r.s.repo.DramaChaptersUnchangedSince(episode.ProjectID, decodeStringList(episode.ChapterIDsJSON), task.CreatedAt)
		if err != nil {
			return &dramaSyncDeferred{err: err}
		}
		if !unchanged {
			return &dramaTextOutputIssue{message: "原文已修改，无法沿用已有分镜，请确认后重新改编本集"}
		}
	}
	episode.NovelDialogueMode = payload.NovelDialogueMode
	if episode.NovelDialogueMode == production.NovelDialogueAdapted {
		chapters, err := r.loadEpisodeSources(episode)
		if err != nil {
			return err
		}
		texts := make([]string, len(chapters))
		for index, chapter := range chapters {
			texts[index] = chapter.Text
		}
		if _, missing := production.CheckAdaptedDialogueSources(texts, parsed.Shots); len(missing) > 0 {
			return &dramaTextOutputIssue{message: "改编台词需要本集原文中连续、可定位的 sourceQuote（1 至 300 字）：" + strings.Join(missing[:min(3, len(missing))], "、")}
		}
	}
	if payload.Rewrite != nil {
		payload.Rewrite.runWhilePaused = job.RunWhilePaused
	}
	return r.applyScriptShots(episode, parsed, false, payload.Rewrite)
}

// applyDirectStoryboard 用户上传的分镜能直接解析时跳过文本模型，镜头与台词原样入库。返回是否已处理。
func (r *dramaRun) applyDirectStoryboard(e *model.DramaEpisode) (bool, error) {
	if production.NormalizeSourceFormat(e.SourceFormat) != production.SourceStoryboard {
		return false, nil
	}
	chapters, err := r.loadEpisodeSources(e)
	if err != nil || len(chapters) == 0 {
		return false, err
	}
	texts := make([]string, 0, len(chapters))
	for _, chapter := range chapters {
		texts = append(texts, chapter.Text)
	}
	parse := production.ParseStoryboardSource
	if e.Passthrough {
		parse = production.ParsePassthroughStoryboard
	}
	scripted, err := parse(strings.Join(texts, "\n"))
	if err == nil {
		if scripted == nil {
			return false, nil
		}
		e.NovelDialogueMode = ""
		err = r.applyScriptShots(e, production.ScriptParseResult{Shots: scripted}, true, nil)
		if err == nil {
			return true, nil
		}
		// 只将确定的分镜内容问题写入本集，否则下一轮会因 episode.error 跳过导入。
		var issue *dramaResultIssue
		var textIssue *dramaTextOutputIssue
		if !errors.As(err, &issue) && !errors.As(err, &textIssue) {
			return true, err
		}
	}
	_, saveErr := r.s.repo.UpdateDramaEpisodeIfRevision(e.ID, e.Revision, map[string]any{"error": "分镜导入失败：" + err.Error()})
	return true, saveErr
}

// applyScriptShots 把镜头表写入本集：解析角色、道具与场景引用，按分镜规则计时并切分剧情段。
// hints 是剧本给出的新设定外观，用于即时建档；info 补齐逐集追加时缺少的梗概。
// imported 表示镜头来自用户分镜：写明的时长照写执行，只有模型写的剧本才按镜头节奏夹紧。
func (r *dramaRun) applyScriptShots(episode *model.DramaEpisode, parsed production.ScriptParseResult, imported bool, rewrite *dramaRewriteSteps) error {
	scripted, hints, info, warnings := parsed.Shots, parsed.Cast, parsed.Episode, parsed.Warnings
	if episode.Warning != "" && episode.ShotCount == 0 {
		warnings = append([]string{episode.Warning}, warnings...)
	}
	casts, err := r.s.repo.DramaCasts(r.project.ID)
	if err != nil {
		return err
	}
	// 本集对应的原著章节序号（从 1 起），用于按章节选默认造型。
	chapterNumbers, err := r.dramaEpisodeChapterNumbers(episode)
	if err != nil {
		return err
	}
	hintByKey := map[string]production.ScriptCast{}
	lookHints := map[string]production.ScriptCast{}
	for _, hint := range hints {
		if hint.Kind == "look" {
			lookHints[production.NormalizeName(hint.Name)+"|"+production.NormalizeName(hint.Look)] = hint
			continue
		}
		hintByKey[hint.Kind+"|"+production.NormalizeName(hint.Name)] = hint
	}
	characters, props, scenes := dramaKindIndex(casts, "character"), dramaKindIndex(casts, "prop"), dramaKindIndex(casts, "scene")
	now := time.Now()
	var created []model.DramaCast
	position := len(casts)
	// looksByCharacter 既含作品圣经建的造型，也含本集剧本即时建的造型；按名称找本镜要用的造型行。
	looksByCharacter := map[string][]model.DramaCast{}
	for _, cast := range casts {
		if cast.Kind == "character" && cast.ParentID != "" {
			looksByCharacter[cast.ParentID] = append(looksByCharacter[cast.ParentID], cast)
		}
	}
	resolve := func(index *production.CastIndex, kind string, name string) string {
		name = strings.TrimSpace(name)
		if name == "" || production.IsNarrator(name) {
			return ""
		}
		if id, ok := index.Lookup(name); ok {
			return id
		}
		// 剧本里首次出现的人物或地点即时建档，后续集通过别名归并复用；剧本给了外观就一并写入，参考图才有依据。
		cast := model.DramaCast{ID: newID(), ProjectID: r.project.ID, Kind: kind, Name: truncateRunes(name, 60), AliasesJSON: "[]", Position: position, CreatedAt: now, UpdatedAt: now}
		if hint, ok := hintByKey[kind+"|"+production.NormalizeName(name)]; ok {
			cast.Appearance = truncateRunes(hint.Appearance, 1000)
			if kind == "character" {
				cast.VoiceInstructions = truncateRunes(hint.Voice, 500)
			}
		}
		position++
		created = append(created, cast)
		index.Add(cast.ID, cast.Name)
		return cast.ID
	}
	// resolveLook 为出镜角色挑出本镜造型行 ID：先看镜头指定的造型名，再看本集默认造型；
	// 剧本给了新造型名（looks 里有、设定表没有）时即时建一行造型。chapters 是本集章节序号。
	resolveLook := func(characterID, chosen string) string {
		if characterID == "" {
			return ""
		}
		existing := looksByCharacter[characterID]
		if id := dramaResolveShotLook(model.DramaCast{ID: characterID}, existing, chosen, chapterNumbers); id != "" {
			return id
		}
		name := strings.TrimSpace(chosen)
		if name == "" || production.IsBaseLookName(name) || len(existing) >= production.MaxCharacterLooks {
			return ""
		}
		hint, ok := lookHints[dramaLookHintKey(casts, characterID)+"|"+production.NormalizeName(name)]
		if !ok || strings.TrimSpace(hint.Appearance) == "" {
			return ""
		}
		appearanceKey := production.NormalizeName(hint.Appearance)
		for _, cast := range append(append([]model.DramaCast{}, casts...), created...) {
			if cast.ID == characterID && production.NormalizeName(cast.Appearance) == appearanceKey {
				return ""
			}
			if cast.ParentID == characterID && production.NormalizeName(cast.Appearance) == appearanceKey {
				return cast.ID
			}
		}
		look := model.DramaCast{ID: newID(), ProjectID: r.project.ID, Kind: "character", ParentID: characterID, Name: dramaCastName(casts, created, characterID), LookName: truncateRunes(name, 60), Appearance: truncateRunes(hint.Appearance, 1000), Position: position, CreatedAt: now, UpdatedAt: now}
		position++
		created = append(created, look)
		looksByCharacter[characterID] = append(looksByCharacter[characterID], look)
		return look.ID
	}
	shots := make([]model.DramaShot, 0, len(scripted))
	for index, item := range scripted {
		// 剧本列出的人物与道具全部挂到镜头上；每段实际发几张参考图由“每段最多参考图”和模型上限决定，人物优先。
		castIDs := []string{}
		lookIDs := []string{}
		resolveCharacter := func(name string) {
			id := resolve(characters, "character", name)
			if id == "" || containsString(castIDs, id) {
				return
			}
			castIDs = append(castIDs, id)
			if lookID := resolveLook(id, item.Looks[strings.TrimSpace(name)]); lookID != "" && !containsString(lookIDs, lookID) {
				lookIDs = append(lookIDs, lookID)
			}
		}
		for _, name := range item.Characters {
			resolveCharacter(name)
		}
		resolveCharacter(item.Speaker)
		propIDs := []string{}
		for _, name := range item.Props {
			if id := resolve(props, "prop", name); id != "" && !containsString(propIDs, id) {
				propIDs = append(propIDs, id)
			}
		}
		scripted[index].SceneCastID = resolve(scenes, "scene", item.Scene)
		shot := model.DramaShot{ID: newID(), ProjectID: r.project.ID, EpisodeID: episode.ID, Position: index, Scene: truncateRunes(item.Scene, 120), SceneCastID: scripted[index].SceneCastID, CastIDsJSON: encodeStringList(castIDs), LookCastIDsJSON: encodeStringList(lookIDs), PropIDsJSON: encodeStringList(propIDs), Speaker: truncateRunes(item.Speaker, 60), Dialogue: truncateRunes(item.Dialogue, dramaMaxDialogueRunes), Action: truncateRunes(item.Action, 1000), ShotSize: truncateRunes(item.ShotSize, 30), Camera: truncateRunes(item.Camera, 60), ImagePrompt: truncateRunes(item.ImagePrompt, 2000), VideoPrompt: truncateRunes(item.VideoPrompt, 2000), SourceQuote: truncateRunes(item.SourceQuote, 300), Transition: production.NormalizeTransition(item.Transition), CreatedAt: now, UpdatedAt: now}
		if imported && episode.Passthrough {
			shot.SourceNumber, shot.Dialogue, shot.Action = item.SourceNumber, item.Dialogue, item.Action
			shot.ImagePrompt, shot.VideoPrompt = item.ImagePrompt, item.VideoPrompt
			shot.Scene, shot.Speaker, shot.ShotSize, shot.Camera, shot.SourceQuote = item.Scene, item.Speaker, item.ShotSize, item.Camera, item.SourceQuote
		}
		if !imported {
			if shot.Dialogue != item.Dialogue {
				warnings = append(warnings, fmt.Sprintf("第 %d 镜台词超过 %d 字，已截断", index+1, dramaMaxDialogueRunes))
			}
			if shot.Action != item.Action || shot.ImagePrompt != item.ImagePrompt || shot.VideoPrompt != item.VideoPrompt {
				warnings = append(warnings, fmt.Sprintf("第 %d 镜动作或提示词过长，已截断", index+1))
			}
		}
		shots = append(shots, shot)
	}
	var durations []int64
	var segments []production.Segment
	locked := imported && episode.Passthrough
	if locked {
		durations, segments = production.PassthroughTiming(scripted)
	} else {
		profile, err := r.s.dramaVideoProfile(r.settings.Models.Video)
		if err != nil {
			return err
		}
		var timingErr error
		durations, segments, timingErr = dramaScriptTiming(r.settings, scripted, episode.SourceFormat, imported, profile)
		if timingErr != nil {
			var modelTiming *production.EpisodeModelTimingError
			return &dramaTextOutputIssue{message: timingErr.Error(), timingConflict: errors.As(timingErr, &modelTiming)}
		}
	}
	var total int64
	for index, segment := range segments {
		for position := segment.Start; position < segment.End; position++ {
			shots[position].SegmentIndex = index
			if locked {
				shots[position].SegmentTitle = segment.Title
			} else {
				shots[position].SegmentTitle = truncateRunes(segment.Title, 120)
			}
			shots[position].DurationMs = durations[position]
			total += durations[position]
		}
	}
	fields := map[string]any{"shot_count": len(shots), "duration_ms": total, "stage": model.DramaEpisodePrompts, "error": "", "warning": strings.Join(warnings, "；"), "approved": false, "novel_dialogue_mode": episode.NovelDialogueMode}
	if strings.TrimSpace(episode.Synopsis) == "" && info.Synopsis != "" {
		fields["synopsis"], fields["hook"], fields["cliffhanger"] = truncateRunes(info.Synopsis, 1000), truncateRunes(info.Hook, 300), truncateRunes(info.Cliffhanger, 300)
	}
	revision := episode.Revision
	if rewrite != nil {
		fields["final_stale"] = episode.FinalResourceID != ""
		for index := range created {
			if r.assetsReleased() {
				created[index].ImageStatus = model.DramaMediaQueued
			} else {
				created[index].ImageStatus = model.DramaMediaDraft
			}
		}
	}
	var applied bool
	extract := lateAssetExtractJob(episode, created)
	err = r.s.repo.Transaction(func(repo *repository.Repository) error {
		var saveErr error
		applied, saveErr = repo.ApplyDramaScript(episode.ID, &revision, fields, shots)
		if saveErr != nil {
			return saveErr
		}
		if !applied {
			if rewrite != nil {
				return repository.ErrDramaRewriteStale
			}
			return nil
		}
		if err := repo.CreateDramaCasts(created); err != nil {
			return err
		}
		if locked {
			rows, err := repo.DramaSegments(episode.ID)
			if err != nil {
				return err
			}
			for _, row := range rows {
				group := segments[row.SegmentIndex]
				var parts []string
				var span int64
				for _, shot := range shots[group.Start:group.End] {
					body := shot.VideoPrompt
					if body == "" {
						body = strings.Join(nonEmpty(shot.Scene, shot.ShotSize, shot.Camera, shot.ImagePrompt, shot.Action), "\n")
					}
					if shot.Dialogue != "" && !strings.Contains(body, shot.Dialogue) {
						body = strings.Join(nonEmpty(body, strings.Join(nonEmpty(shot.Speaker, shot.Dialogue), "：")), "\n")
					}
					parts = append(parts, body)
					span += shot.DurationMs
				}
				if err := repo.UpdateDramaSegmentFields(row.ID, map[string]any{"video_prompt_override": strings.Join(parts, "\n"), "prompt_status": model.DramaMediaReady, "prompt_content_duration_ms": span}); err != nil {
					return err
				}
			}
		}
		if extract != nil {
			if err := repo.CreateDramaJobs([]model.DramaJob{*extract}); err != nil {
				return err
			}
		}
		if rewrite == nil {
			return nil
		}
		segments, err := repo.DramaSegments(episode.ID)
		if err != nil {
			return err
		}
		return queueEpisodeRewritePrompts(repo, episode, segments, rewrite)
	})
	if err == nil && applied && extract != nil {
		if r.active == nil {
			r.active = map[string]bool{}
		}
		r.active[dramaJobKey(extract.Kind, episode.ID, "", extract.CastID)] = true
	}
	return err
}

// dramaMaxDialogueRunes 是单镜台词的存储上限；远高于分镜规则的单镜字数，只防异常输入，不用于裁剪正常台词。
const dramaMaxDialogueRunes = 500

// dramaEpisodeChapterNumbers 返回本集引用的原著章节序号（从 1 起，即 position+1），按序号升序去重。
func (r *dramaRun) dramaEpisodeChapterNumbers(episode *model.DramaEpisode) ([]int, error) {
	ids := decodeStringList(episode.ChapterIDsJSON)
	if len(ids) == 0 {
		return nil, nil
	}
	units, err := r.s.repo.DramaChaptersByIDs(r.project.ID, ids)
	if err != nil {
		return nil, err
	}
	numbers := make([]int, 0, len(units))
	for _, unit := range units {
		numbers = append(numbers, unit.Position+1)
	}
	return numbers, nil
}

// dramaLookHintKey 返回角色的标准名归一后作为造型提示键的前缀；造型提示按角色名 + 造型名归并。
func dramaLookHintKey(casts []model.DramaCast, characterID string) string {
	for _, cast := range casts {
		if cast.ID == characterID {
			return production.NormalizeName(cast.Name)
		}
	}
	return ""
}

// dramaCastName 在已入库与本轮新建的设定里找角色名，供造型行沿用。
func dramaCastName(casts, created []model.DramaCast, characterID string) string {
	for _, cast := range append(append([]model.DramaCast{}, casts...), created...) {
		if cast.ID == characterID {
			return cast.Name
		}
	}
	return ""
}

func dramaKindIndex(casts []model.DramaCast, kind string) *production.CastIndex {
	index := production.NewCastIndex()
	for _, cast := range casts {
		if cast.Kind == kind {
			index.Add(cast.ID, append([]string{cast.Name}, decodeStringList(cast.AliasesJSON)...)...)
		}
	}
	return index
}

// dramaTaskResource 从任务结果中取第一个媒体资源 ID；兼容 storageKey 与裸 resourceId 两种写法。
func dramaTaskResource(task *model.Task) (string, error) {
	if strings.TrimSpace(task.ResultJSON) == "" {
		return "", nil
	}
	var value any
	if err := json.Unmarshal([]byte(task.ResultJSON), &value); err != nil {
		return "", &dramaResultIssue{message: "媒体任务结果格式错误：" + err.Error()}
	}
	if id, _ := findTaskOutputResource(value, taskOutputMediaType(task.Type)); id != "" {
		return id, nil
	}
	var find func(any) string
	find = func(node any) string {
		switch item := node.(type) {
		case map[string]any:
			if id, ok := item["resourceId"].(string); ok && strings.TrimSpace(id) != "" {
				return strings.TrimSpace(id)
			}
			for _, child := range item {
				if id := find(child); id != "" {
					return id
				}
			}
		case []any:
			for _, child := range item {
				if id := find(child); id != "" {
					return id
				}
			}
		}
		return ""
	}
	return find(value), nil
}

// 任务成功只表示有结果。写版本记录和切换当前素材前，按作品所有者读取实际资源。
func (r *dramaRun) outputResource(resourceID, kind string) (*model.Resource, error) {
	if resourceID == "" {
		return nil, &dramaResultIssue{message: "生成任务没有返回媒体资源"}
	}
	resource, err := r.s.repo.ResourceForUser(r.project.UserID, resourceID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, &dramaResultIssue{message: "生成的媒体资源不存在或无权使用"}
	}
	if err != nil {
		return nil, fmt.Errorf("读取生成的媒体资源失败：%w", err)
	}
	if resource.Status != model.ResourceStatusReady || dramaResourceMediaKind(*resource) != kind {
		return nil, &dramaResultIssue{message: "生成的媒体资源尚未就绪或类型不匹配"}
	}
	return resource, nil
}

func (r *dramaRun) applyCastImage(job *model.DramaJob, task *model.Task) error {
	var payload dramaRevisionPayload
	if err := json.Unmarshal([]byte(job.PayloadJSON), &payload); err != nil {
		return &dramaResultIssue{message: "读取参考图任务版本失败：" + err.Error()}
	}
	cast, err := r.s.repo.DramaCast(r.project.ID, job.CastID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	id, err := dramaTaskResource(task)
	if err != nil {
		return err
	}
	resource, err := r.outputResource(id, "image")
	if err != nil {
		return err
	}
	// 版本始终入库；只有槽位仍在等待本任务时才切换当前参考图，用户期间发起的重做不会被旧结果覆盖。
	if err := r.s.repo.CreateDramaTake(&model.DramaTake{ID: newID(), ProjectID: r.project.ID, OwnerID: job.CastID, Kind: "cast", ResourceID: resource.ID, TaskID: task.ID, Prompt: truncateRunes(task.Prompt, 2000), CreatedAt: time.Now()}); err != nil {
		return err
	}
	if cast.Revision != payload.Revision || cast.Locked || !mediaBusyStatus(cast.ImageStatus) {
		return nil
	}
	// 有的模型会无视尺寸参数出方图：画幅明显不符时不设为当前参考图（否则会带进每个剧情段），
	ratio := r.castImageRatio(cast.Kind)
	if r.settingsInvalid && cast.Kind == "character" {
		// 角色画幅可自定义，按已派发请求记录的画幅核对，无法确认时保留版本等待修复。
		var input struct {
			Metadata struct {
				Ratio string `json:"assetRatio"`
			} `json:"metadata"`
		}
		if err := json.Unmarshal([]byte(task.InputJSON), &input); err != nil {
			return &dramaSyncDeferred{err: err}
		}
		if _, ok := dramaRatioValue(input.Metadata.Ratio); !ok {
			return &dramaSyncDeferred{err: errors.New(dramaSettingsPauseReason)}
		}
		ratio = input.Metadata.Ratio
	}
	if dramaImageRatioMismatch(resource.Width, resource.Height, ratio) {
		return &dramaResultIssue{message: fmt.Sprintf("图片模型返回了 %d×%d（%s）的参考图，与要求的 %s 不符；结果已保留在版本记录中，请换用支持 %s 的图片模型后重新生成", resource.Width, resource.Height, dramaRatioLabel(fmt.Sprintf("%dx%d", resource.Width, resource.Height)), ratio, ratio)}
	}
	_, err = r.s.repo.UpdateDramaCastImage(r.project.ID, job.CastID, payload.Revision, []string{model.DramaMediaRunning, model.DramaMediaQueued}, map[string]any{"image_resource_id": resource.ID, "image_status": model.DramaMediaReady, "image_version": gorm.Expr("image_version + 1")})
	return err
}

func (r *dramaRun) applyRender(job *model.DramaJob, task *model.Task) error {
	var result timelineRenderResult
	if err := json.Unmarshal([]byte(task.ResultJSON), &result); err != nil || result.ResourceID == "" {
		return errors.New("成片渲染没有返回视频")
	}
	episode, err := r.s.repo.DramaEpisode(r.project.ID, job.EpisodeID)
	if err != nil {
		return err
	}
	if err := r.s.repo.CreateDramaTake(&model.DramaTake{ID: newID(), ProjectID: r.project.ID, OwnerID: episode.ID, Kind: "final", ResourceID: result.ResourceID, TaskID: task.ID, DurationMs: result.DurationMs, CreatedAt: time.Now()}); err != nil {
		return err
	}
	var payload dramaRenderRevision
	if err := json.Unmarshal([]byte(job.PayloadJSON), &payload); err != nil {
		return err
	}
	if episode.Revision != payload.Revision || (job.Kind == model.DramaJobRender && episode.Stage != model.DramaEpisodeRender) {
		return nil
	}
	fields := map[string]any{"final_resource_id": result.ResourceID, "subtitle_srt": result.SubtitleSRT, "final_stale": payload.Incomplete}
	if !payload.Incomplete && (episode.Stage == model.DramaEpisodeRender || episode.Stage == model.DramaEpisodeDone || (episode.Stage == model.DramaEpisodeVideo && !r.needsReview(episode) && !r.mediaHeld(episode) && !r.sampleBlocked(episode))) {
		fields["duration_ms"], fields["stage"], fields["error"] = result.DurationMs, model.DramaEpisodeDone, ""
	}
	_, err = r.s.repo.UpdateDramaEpisodeIfRevision(episode.ID, episode.Revision, fields)
	return err
}

// ===== 任务构建 =====

// submit 在派发时构建任务请求；skip=true 表示目标已不再需要该工作。
func (r *dramaRun) submit(job *model.DramaJob) (*model.Task, bool, error) {
	reading, err := dramaJobSkillReading(job)
	if err != nil {
		return nil, false, err
	}
	if reading != nil {
		if err := setDramaJobSkillReading(job, nil); err != nil {
			return nil, false, err
		}
		if reading.PlanTaskID == "" {
			reading = nil
		}
	}
	switch job.Kind {
	case model.DramaJobBible:
		return r.submitBible(job, reading)
	case model.DramaJobPlan:
		return r.submitPlan(job, reading)
	case model.DramaJobScript:
		return r.submitScript(job, reading)
	case model.DramaJobCastImage:
		return r.submitCastImage(job)
	case model.DramaJobCastExtract:
		return r.submitCastExtract(job, reading)
	case model.DramaJobSegmentVideo:
		return r.submitSegmentVideo(job)
	case model.DramaJobSegmentPrompt:
		return r.submitSegmentPrompt(job, reading)
	}
	return nil, true, nil
}

// submitSegmentPrompt 让文本模型按镜头表把一个剧情段写成完整视频提示词。
func (r *dramaRun) submitSegmentPrompt(job *model.DramaJob, reading *dramaSkillReading) (*model.Task, bool, error) {
	segment, err := r.s.repo.DramaSegment(r.project.ID, job.ShotID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	var payload dramaRevisionPayload
	if job.PayloadJSON != "" {
		if err := json.Unmarshal([]byte(job.PayloadJSON), &payload); err != nil {
			return nil, false, err
		}
		if (job.Attempt > 0 || job.AutoRetry > 0 || payload.Rewrite != nil || reading != nil) && payload.Revision != segment.Revision {
			return nil, true, nil
		}
		if payload.Revision != segment.Revision {
			payload.PreviousWork = nil
		}
	}
	payload.Revision = segment.Revision
	initial, _ := json.Marshal(payload)
	job.PayloadJSON = string(initial)
	if segment.PromptStatus != "" && !(payload.Rewrite != nil && segment.PromptStatus == model.DramaMediaQueued) && !(reading != nil && segment.PromptStatus == model.DramaMediaRunning) {
		return nil, true, nil
	}
	shots, err := r.s.repo.DramaShots(segment.EpisodeID)
	if err != nil {
		return nil, false, err
	}
	castByID := make(map[string]model.DramaCast, len(r.casts))
	for _, cast := range r.casts {
		castByID[cast.ID] = cast
	}
	rows, err := r.s.repo.DramaSegments(segment.EpisodeID)
	if err != nil {
		return nil, false, err
	}
	drafts := buildDramaSegmentDrafts(r.settings, r.meta, shots, castByID, rows)
	for position, draft := range drafts {
		if draft.view.Index != segment.SegmentIndex {
			continue
		}
		previous := ""
		if position > 0 && !draft.input.NewScene {
			priorShots := drafts[position-1].input.Shots
			previous = priorShots[len(priorShots)-1].ContinuityRecord()
		}
		profile, err := r.s.dramaVideoProfile(segmentVideoChoice(*segment, r.settings.Models.Video))
		if err != nil {
			return nil, false, err
		}
		if draft.view.DurationMs > int64(profile.maxSeconds())*1000 {
			return nil, false, errors.New("剧情段时长超过所选模型上限")
		}
		episode, err := r.s.repo.DramaEpisode(r.project.ID, segment.EpisodeID)
		if err != nil {
			return nil, false, err
		}
		draft.passthrough = episode.Passthrough
		seconds, err := draft.requestSeconds(r.settings, profile.Durations)
		if err != nil {
			return nil, false, err
		}
		draft.input.TrailingHandleMs = int64(seconds)*1000 - draft.view.DurationMs
		payload.ContentDurationMs = 0
		if draft.input.TrailingHandleMs > 0 {
			payload.ContentDurationMs = draft.view.DurationMs
		}
		preview, err := r.segmentPromptPreview(draft, segment, rows, castByID, profile)
		if err != nil {
			return nil, false, err
		}
		draft.input = segmentPromptInputWithAvailableReferences(draft.input, preview)
		draft.input.GenerateAudio = preview.GenerateAudio
		draft.input.FirstFrame = !preview.TailFrameAsReference && (preview.FirstFramePending || preview.FirstFrameResourceID != "")
		draft.input.TailFrameAsReference = preview.TailFrameAsReference
		maxChars, err := segmentPromptBudget(profile, preview)
		if err != nil {
			return nil, false, err
		}
		// 文本模型数字数常常超出要求，写作目标比硬上限再留一成；硬上限在结果回写时校验。
		draft.input.MaxChars = maxChars * 9 / 10
		payload.Seconds, payload.MaxChars, payload.Condensed = seconds, maxChars, 0
		encoded, _ := json.Marshal(payload)
		job.PayloadJSON = string(encoded)
		modelChoice, skillRef := r.settings.Models.textFor(DramaStepPrompt), r.settings.PromptSkill
		if payload.Rewrite != nil {
			modelChoice, skillRef = payload.Rewrite.Prompt.Model, payload.Rewrite.Prompt.Skill
		}
		method, err := r.writingMethod(modelChoice, skillRef, DramaStepPrompt, "视频提示词", &profile, reading)
		if err != nil {
			return nil, false, err
		}
		video := segmentVideoChoice(*segment, r.settings.Models.Video)
		method.focus = fmt.Sprintf("《%s》第 %d 段，%d 秒，共 %d 镜，视频模型 %s，运镜动感 %d/10。%s", draft.input.Title, draft.input.Index+1, seconds, len(draft.input.Shots), firstNonEmpty(video.Label, video.ModelKey, video.LogicalModelID), draft.input.CameraMotion, production.SegmentSoundDirection(draft.input.GenerateAudio, draft.input.SoundMode))
		prompt := production.SegmentWriterPrompt(draft.input, previous, method.promptSkill())
		if job.Attempt > 0 {
			prompt += "\n上次输出为空或正文过短。请根据本段镜头和对白，重新输出完整可用的视频提示词正文。"
		}
		task, err := r.createWritingTask(job, method, prompt, production.SegmentWriterSystemPrompt())
		return task, false, err
	}
	return nil, true, nil
}

// dramaPromptCondenseAttempts 是段提示词超出视频模型上限时自动精简的次数上限。
const dramaPromptCondenseAttempts = 2

// dramaMinPromptBudget 是段提示词正文至少要有的字符数；参考图说明占掉太多时直接报错，不写一段注定被拒的提示词。
const dramaMinPromptBudget = 300

const dramaMaxSegmentPromptRunes = 12000

func (r *dramaRun) segmentPromptPreview(draft dramaSegmentDraft, segment *model.DramaSegment, rows []model.DramaSegment, casts map[string]model.DramaCast, profile dramaVideoProfile) (DramaSegmentRequest, error) {
	var previous *model.DramaSegment
	for i := range rows {
		if rows[i].ID == segment.ID && i > 0 && !r.settings.parallelVideo() {
			previous = &rows[i-1]
		}
	}
	preparation := dramaSegmentPreparation{
		videoProfile: func(DramaModelChoice) (dramaVideoProfile, error) { return profile, nil },
		speakerIndex: dramaSpeakerIndex(casts),
		resource: func(id string) (*model.Resource, error) {
			resource, err := r.s.repo.ResourceForUser(r.project.UserID, id)
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				// 查询故障会让预演只返回部分参考图，不能据此清空编号、付费撰写。
				return nil, &dramaSyncDeferred{err: err}
			}
			return resource, err
		},
	}
	request, _, _, err := preparation.prepare(r.settings, draft, *segment, previous, casts)
	if err != nil {
		var deferred *dramaSyncDeferred
		if errors.As(err, &deferred) || errors.Is(err, errDramaReferenceImageUnavailable) {
			return request, err
		}
		// 画幅等确定性问题在提交视频时会再次校验，不阻止撰写。
		request.Warning = err.Error()
	}
	return request, nil
}

// segmentPromptInputWithAvailableReferences keeps the logical labels that will
// actually be sent with the video request. Other assets remain available as
// text context without giving the text model a reference number it cannot use.
func segmentPromptInputWithAvailableReferences(input production.SegmentPromptInput, request DramaSegmentRequest) production.SegmentPromptInput {
	sent := make(map[string]bool, len(request.References))
	for _, reference := range request.References {
		sent[reference.Label] = reference.Sent
	}
	input.References = slices.Clone(input.References)
	for index := range input.References {
		label := input.References[index].Label
		input.References[index].AttachmentOnly = request.ReferenceAttachmentsOnly && label != "" && sent[label]
		if !sent[label] || request.ReferenceAttachmentsOnly {
			input.References[index].Label = ""
		}
	}
	return input
}

// segmentPromptBudget 取制作台正文上限与模型扣除参考图说明后的可用字数中的较小值。
func segmentPromptBudget(profile dramaVideoProfile, request DramaSegmentRequest) (int, error) {
	if profile.PromptMaxChars <= 0 {
		return dramaMaxSegmentPromptRunes, nil
	}
	header := utf8.RuneCountInString(request.Header)
	budget := profile.PromptMaxChars - header - 2
	if budget < dramaMinPromptBudget {
		return 0, fmt.Errorf("开头的参考图说明占用 %d 个字符，所选视频模型的提示词上限只有 %d 个字符，放不下本段正文；请减少本段参考图，或换用提示词上限更大的视频模型", header, profile.PromptMaxChars)
	}
	return min(budget, dramaMaxSegmentPromptRunes), nil
}

func (r *dramaRun) applySegmentPrompt(job *model.DramaJob, task *model.Task) error {
	var payload dramaRevisionPayload
	if err := json.Unmarshal([]byte(job.PayloadJSON), &payload); err != nil {
		return &dramaResultIssue{message: "读取提示词任务版本失败：" + err.Error()}
	}
	// 先确认目标仍在，避免把已删除段的旧稿送去重写或付费精简。
	current, err := r.s.repo.DramaSegment(r.project.ID, job.ShotID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return errDramaTargetRemoved
	}
	if err != nil {
		return &dramaSyncDeferred{err: err}
	}
	if current.Revision != payload.Revision {
		if payload.Rewrite != nil {
			return repository.ErrDramaRewriteStale
		}
		return nil
	}
	if payload.Rewrite != nil {
		episode, err := r.s.repo.DramaEpisode(job.ProjectID, job.EpisodeID)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return repository.ErrDramaRewriteStale
		}
		if err != nil {
			return err
		}
		// 过期改写不能再触发自动重试或精简。写入时仍需在事务内复核。
		if episode.Stage != model.DramaEpisodePrompts || !episode.RewriteReviewRequired {
			return repository.ErrDramaRewriteStale
		}
	}
	text, err := dramaTaskText(task)
	if err != nil {
		return &dramaTextOutputIssue{message: err.Error()}
	}
	prompt := production.CleanWrittenPrompt(text)
	if prompt == "" {
		return &dramaTextOutputIssue{message: "模型没有返回可用的视频提示词"}
	}
	if payload.MaxChars <= 0 || payload.MaxChars > dramaMaxSegmentPromptRunes {
		payload.MaxChars = dramaMaxSegmentPromptRunes
	}
	fields := map[string]any{"video_prompt": prompt, "prompt_seconds": payload.Seconds, "prompt_content_duration_ms": production.ConfirmedSegmentEditPoint(prompt, payload.ContentDurationMs)}
	chars := utf8.RuneCountInString(prompt)
	if chars > payload.MaxChars {
		if payload.Condensed < dramaPromptCondenseAttempts {
			return r.condenseSegmentPrompt(job, payload, prompt, chars)
		}
		// 自动精简后仍超长：保存这一版供手动精简，本段标记失败；不截断，也不提交注定被拒的视频。
		if err := r.saveSegmentPrompt(job, payload, fields); err != nil {
			return err
		}
		return &dramaTextOutputIssue{message: fmt.Sprintf("视频提示词 %d 个字符，自动精简 %d 次后仍超过本段上限 %d 个字符，请手动精简或重新撰写", chars, payload.Condensed, payload.MaxChars), condenseExhausted: true}
	}
	fields["prompt_status"], fields["prompt_error"] = model.DramaMediaReady, ""
	if strings.TrimSpace(current.VideoPromptOverride) != "" {
		fields["prompt_status"] = model.DramaPromptReview
		fields["prompt_error"] = "AI 新稿已生成，原手写内容仍保留。可采用 AI 版本，或核对后确认使用当前提示词。"
	} else {
		shots, err := r.s.repo.DramaShots(current.EpisodeID)
		if err != nil {
			return err
		}
		var segmentShots []production.SegmentShot
		for _, shot := range shots {
			if shot.SegmentIndex == current.SegmentIndex {
				segmentShots = append(segmentShots, production.SegmentShot{Speaker: shot.Speaker, Dialogue: shot.Dialogue})
			}
		}
		if issue := production.SegmentDialogueIssue(segmentShots, prompt); issue != "" {
			fields["prompt_status"] = model.DramaPromptConflict
			fields["prompt_error"] = issue + "。新稿已保留，请核对后保存，或重新撰写本段。"
		} else if chars < 50 {
			fields["prompt_status"] = model.DramaPromptReview
			fields["prompt_error"] = "模型返回的视频提示词较短，请核对后采用或重新撰写本段"
		}
	}
	return r.saveSegmentPrompt(job, payload, fields)
}

func (r *dramaRun) saveSegmentPrompt(job *model.DramaJob, payload dramaRevisionPayload, fields map[string]any) error {
	if payload.Rewrite != nil {
		return r.s.repo.ApplyDramaRewritePrompt(job.ProjectID, job.EpisodeID, job.ShotID, payload.Revision, fields)
	}
	_, err := r.s.repo.UpdateDramaSegmentRevision(job.ShotID, payload.Revision, fields)
	return err
}

// condenseSegmentPrompt 让文本模型把超长的段提示词精简到上限内。同一作业换成精简任务继续运行，
// 撰写状态保持“撰写中”，精简结果回写时按同一上限再校验一次。
func (r *dramaRun) condenseSegmentPrompt(job *model.DramaJob, payload dramaRevisionPayload, prompt string, chars int) error {
	if r.settingsInvalid || (r.production.Status != model.DramaStatusRunning && !job.RunWhilePaused) {
		return &dramaSyncDeferred{err: errDramaCondensePaused}
	}
	// 计数随绑定一起落库；提交失败时恢复原值，不占用用户重试时的精简次数。
	previousPayload := job.PayloadJSON
	payload.Condensed++
	encoded, _ := json.Marshal(payload)
	job.PayloadJSON = string(encoded)
	modelChoice := r.settings.Models.textFor(DramaStepPrompt)
	if payload.Rewrite != nil {
		modelChoice = payload.Rewrite.Prompt.Model
	}
	task, err := r.createTaskWith(job, modelChoice, "text", "text", production.SegmentCondensePrompt(prompt, payload.MaxChars), r.textInput(job, production.SegmentCondenseSystemPrompt(), DramaStepPrompt))
	if err != nil {
		job.PayloadJSON = previousPayload
		if errors.Is(err, repository.ErrDramaJobChanged) {
			return &dramaSyncDeferred{err: err}
		}
		return &dramaResultIssue{message: fmt.Sprintf("视频提示词 %d 个字符，超过本段上限 %d 个字符，自动精简未能提交：%s", chars, payload.MaxChars, err.Error())}
	}
	return &dramaJobContinued{taskID: task.ID}
}

var errDramaCondensePaused = errors.New("提示词等待继续制作后精简")

func (r *dramaRun) metadata(job *model.DramaJob) map[string]any {
	return map[string]any{"source": "drama_production", "dramaJobId": job.ID, "domainProjectId": r.project.ID, "episodeId": job.EpisodeID, "shotId": job.ShotID}
}

func (r *dramaRun) createTaskWith(job *model.DramaJob, choice DramaModelChoice, capability string, operation string, prompt string, input map[string]any) (*model.Task, error) {
	if choice.Empty() {
		return nil, fmt.Errorf("没有可用的%s模型", map[string]string{"text": "文本", "image": "图片", "video": "视频"}[capability])
	}
	config, _ := input["config"].(map[string]any)
	if config == nil {
		config = map[string]any{}
	}
	input["config"], input["mode"], input["prompt"] = config, capability, prompt
	if r.settings.AutoFallbackModel && job.AutoRetry >= 2 {
		alternate, err := r.dramaFallbackChoice(job, choice, ModelRequestIntentFromTaskInput(input, "canvas_"+capability, operation), prompt, config)
		if err != nil {
			return nil, err
		}
		choice = alternate
	}
	req := dramaTaskRequest(r.project.ID, choice, capability, operation, prompt, input)
	task, err := r.s.submitDramaTask(r.project.UserID, req, job)
	// 准入只说“指定的模型不存在”；作品里可能选了多个模型，点名是哪一个、去哪里改。
	var modelErr *ModelError
	if errors.As(err, &modelErr) && modelErr.ErrorCode == ErrCodeInvalidModelSelection {
		return nil, dramaModelUnavailable(capability, choice, "不可用（"+modelErr.Error()+"）")
	}
	return task, err
}

func dramaTaskRequest(projectID string, choice DramaModelChoice, capability, operation, prompt string, input map[string]any) CreateTaskRequest {
	input["mode"], input["prompt"] = capability, prompt
	if choice.ChannelID != "" {
		config := input["config"].(map[string]any)
		config["channelId"], config["model"], config["channelModelKey"] = choice.ChannelID, choice.ModelKey, choice.ModelKey
	}
	return CreateTaskRequest{ProjectID: projectID, Type: "canvas_" + capability, Operation: operation, Prompt: prompt, LogicalModelID: choice.LogicalModelID, Model: choice.ModelKey, Input: input}
}

// imageRequest 把某类参考图的期望画幅与分辨率换算到该类所用图片模型真正支持的尺寸；一轮调度内按模型、画幅与档位缓存。
func (r *dramaRun) imageRequest(kind string) dramaImageRequest {
	if r.imageSizes == nil {
		r.imageSizes = map[string]dramaImageRequest{}
	}
	choice, ratio, tier := r.settings.Models.imageFor(kind), r.castImageRatio(kind), r.settings.Assets.ResolutionFor(kind)
	key := dramaChoiceCacheKey(choice) + "|" + ratio + "|" + tier
	request, cached := r.imageSizes[key]
	if !cached {
		request = r.s.dramaImageRequestFor(choice, ratio, tier)
		r.imageSizes[key] = request
	}
	return request
}

func dramaChoiceCacheKey(choice DramaModelChoice) string {
	if choice.LogicalModelID != "" {
		return "l:" + choice.LogicalModelID
	}
	return "c:" + choice.ChannelID + ":" + choice.ModelKey
}

// castImageRatio 是设定参考图的期望画幅：场景与道具统一横版 16:9，角色按参考图方案。
func (r *dramaRun) castImageRatio(kind string) string {
	if kind == "character" {
		return r.settings.Assets.CharacterRatio
	}
	return production.AssetImageRatio
}

// textInput 让上游以流式返回：剧本与分镜这类长输出在非流式下要等全部写完才回第一个字节，
// 中转站前的网关（如 Cloudflare 约 100 秒无响应）会先断开并报 524；流式边写边回，连接一直有数据。
// 结果仍在流结束后整段写入任务结果，模型声明不支持流式时由执行层改走非流式。
func (r *dramaRun) textInput(job *model.DramaJob, systemPrompt string, step string) map[string]any {
	options := map[string]any{"stream": true, "thinkingLevel": r.settings.TextThinking.levelFor(step)}
	switch step {
	case DramaStepBible, DramaStepPlan, DramaStepScript:
		// 作品设定和后续设定补全共用 bible 工序。段提示词及其精简仍返回纯文本。
		options["responseFormat"] = "json_object"
	}
	return map[string]any{
		"config":      map[string]any{"systemPrompt": systemPrompt},
		"textOptions": options,
		"metadata":    r.metadata(job),
	}
}

func (r *dramaRun) loadChapters(ids []string) ([]production.Chapter, error) {
	var units []model.ProjectUnit
	var err error
	if ids == nil {
		units, err = r.s.repo.DramaChapters(r.project.ID)
	} else {
		units, err = r.s.repo.DramaChaptersByIDs(r.project.ID, ids)
	}
	if err != nil {
		return nil, err
	}
	return dramaSourceChapters(units), nil
}

func dramaSourceChapters(units []model.ProjectUnit) []production.Chapter {
	chapters := make([]production.Chapter, 0, len(units))
	for _, unit := range units {
		chapters = append(chapters, production.Chapter{ID: unit.ID, Index: unit.Position + 1, Title: unit.Title, Text: unit.SourceText})
	}
	return chapters
}

func (r *dramaRun) bibleSummary() string {
	var b strings.Builder
	if direction := r.settings.worldDirection(r.meta); direction != "" {
		b.WriteString("世界锚卡：" + direction + "\n")
	}
	if r.meta.Logline != "" {
		b.WriteString("卖点：" + r.meta.Logline + "\n")
	}
	if r.meta.Tone != "" {
		b.WriteString("基调：" + r.meta.Tone + "\n")
	}
	b.WriteString(r.castSummary("character", 24, nil))
	return b.String()
}

func (r *dramaRun) castSummary(kind string, limit int, chapters []int) string {
	var b strings.Builder
	count := 0
	for _, cast := range r.casts {
		if cast.Kind != kind || cast.ParentID != "" || count >= limit {
			continue
		}
		count++
		aliases := decodeStringList(cast.AliasesJSON)
		line := "- " + cast.Name
		if len(aliases) > 0 {
			line += "（又称 " + strings.Join(aliases, "、") + "）"
		}
		if detail := firstNonEmpty(cast.Role, cast.Description); detail != "" {
			line += "：" + truncateRunes(detail, 60)
		}
		if cast.Appearance != "" && (kind != "character" || len(chapters) > 0) {
			line += " · 外观：" + truncateRunes(cast.Appearance, 100)
		}
		if kind == "character" && len(chapters) > 0 {
			if cast.VoiceInstructions != "" {
				line += " · 说话方式：" + truncateRunes(cast.VoiceInstructions, 100)
			}
			looks := dramaLooksForCharacter(r.casts, cast.ID)
			defaultLook := production.DefaultLook(dramaLookRanges(looks), chapters)
			for _, look := range looks {
				line += " · 造型：" + look.LookName
				if look.ID == defaultLook {
					line += "（本集默认）"
				}
			}
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}

func (r *dramaRun) submitPlan(job *model.DramaJob, reading *dramaSkillReading) (*model.Task, bool, error) {
	var payload dramaPlanPayload
	if err := json.Unmarshal([]byte(job.PayloadJSON), &payload); err != nil {
		return nil, false, err
	}
	if payload.Start != r.production.PlanCursor {
		return nil, true, nil
	}
	chapters, err := r.loadChapters(nil)
	if err != nil {
		return nil, false, err
	}
	if payload.End > len(chapters) {
		payload.End = len(chapters)
	}
	next, err := r.s.repo.MaxDramaEpisodeNumber(r.project.ID)
	if err != nil {
		return nil, false, err
	}
	previous := ""
	if last, err := r.s.repo.LastDramaEpisode(r.project.ID); err == nil && last != nil {
		previous = last.Cliffhanger
	}
	method, err := r.writingMethod(r.settings.Models.textFor(DramaStepPlan), r.settings.PlanSkill, DramaStepPlan, "分集规划", nil, reading)
	if err != nil {
		return nil, false, err
	}
	prompt := production.PlanPrompt(r.project.Name, r.settings.Settings, r.bibleSummary(), chapters[payload.Start:payload.End], next+1, previous, method.promptSkill())
	method.focus = fmt.Sprintf("为第 %d 至 %d 章规划分集，下一集编号 %d，目标单集 %d 秒。上集悬念：%s", payload.Start+1, payload.End, next+1, r.settings.EpisodeSeconds, dramaSkillExcerpt(previous))
	if payload.InvalidOutput != "" {
		prompt += "\n【上一版分集需要纠正】\n" + payload.InvalidOutput + "\n请按本批原文纠正取材范围，并为有意回看的内容交代用途。"
		payload.InvalidOutput = ""
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, false, err
		}
		method.writerPayload = string(encoded)
	}
	task, err := r.createWritingTask(job, method, prompt, production.PlanSystemPrompt())
	return task, false, err
}

func (r *dramaRun) submitScript(job *model.DramaJob, reading *dramaSkillReading) (*model.Task, bool, error) {
	episode, err := r.s.repo.DramaEpisode(r.project.ID, job.EpisodeID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, true, nil
		}
		return nil, false, err
	}
	if episode.Stage != model.DramaEpisodeScript {
		return nil, true, nil
	}
	var payload dramaRevisionPayload
	if job.PayloadJSON != "" {
		if err := json.Unmarshal([]byte(job.PayloadJSON), &payload); err != nil {
			return nil, false, err
		}
	}
	modelChoice, skillRef := r.settings.Models.textFor(DramaStepScript), r.settings.ScriptSkill
	if payload.Rewrite != nil {
		if payload.Revision != episode.Revision || !episode.RewriteReviewRequired {
			return nil, true, nil
		}
		modelChoice, skillRef = payload.Rewrite.Script.Model, payload.Rewrite.Script.Skill
	} else {
		if episode.RewriteReviewRequired || ((reading != nil || job.AutoRetry > 0) && payload.Revision != episode.Revision) {
			return nil, true, nil
		}
		payload.Revision = episode.Revision
	}
	if production.NormalizeSourceFormat(episode.SourceFormat) == production.SourceNovel {
		payload.NovelDialogueMode = r.settings.NovelDialogueMode
	} else {
		payload.NovelDialogueMode = ""
	}
	encodedPayload, err := json.Marshal(payload)
	if err != nil {
		return nil, false, err
	}
	job.PayloadJSON = string(encodedPayload)
	chapters, err := r.loadEpisodeSources(episode)
	if err != nil {
		return nil, false, err
	}
	profile, err := r.s.dramaVideoProfile(r.settings.Models.Video)
	if err != nil {
		return nil, false, err
	}
	method, err := r.writingMethod(modelChoice, skillRef, DramaStepScript, "分镜拆分", &profile, reading)
	if err != nil {
		return nil, false, err
	}
	method.focus = fmt.Sprintf("第 %d 集《%s》，目标 %d 秒，素材 %s，小说对白模式 %s，镜头节奏 %s、运镜动感 %d/10。%s", episode.Number, episode.Title, r.settings.EpisodeSeconds, episode.SourceFormat, payload.NovelDialogueMode, r.settings.Storyboard.Pacing, r.settings.Storyboard.CameraMotion, dramaSkillExcerpt(episode.Synopsis))
	chapterNumbers := make([]int, 0, len(chapters))
	for _, chapter := range chapters {
		chapterNumbers = append(chapterNumbers, chapter.Index)
	}
	prompt := production.ScriptPrompt(production.ScriptContext{
		Segment: r.settings.Storyboard.SegmentLimits(profile.Durations), VideoDurations: profile.Durations,
		Title: r.project.Name, Settings: r.settings.Settings, VisualRules: r.meta.VisualRules, WorldDirection: r.settings.worldDirection(r.meta),
		EpisodeNumber: episode.Number, EpisodeTitle: episode.Title, Synopsis: episode.Synopsis, Hook: episode.Hook, Cliffhanger: episode.Cliffhanger,
		CastSummary: r.castSummary("character", 30, chapterNumbers), PropSummary: r.castSummary("prop", 20, nil), SceneSummary: r.castSummary("scene", 20, nil), SourceChapters: chapters,
		SourceFormat: episode.SourceFormat, Skill: method.promptSkill(),
	})
	if job.Attempt > 0 {
		var attempts []DramaJobAttempt
		if err := json.Unmarshal([]byte(job.AttemptsJSON), &attempts); err != nil {
			return nil, false, err
		}
		for _, attempt := range slices.Backward(attempts) {
			if attempt.Status == dramaAttemptAutoRewrite {
				prompt += "\n【上一版分镜需要纠正】\n" + attempt.Error + "\n请重新依据原文和本集大纲编排，遵守本次素材与对白规则，同时满足整集预算和视频模型的段时长。"
				break
			}
		}
	}
	task, err := r.createWritingTask(job, method, prompt, production.ScriptSystemPrompt(episode.SourceFormat, payload.NovelDialogueMode))
	return task, false, err
}

func (r *dramaRun) submitCastImage(job *model.DramaJob) (*model.Task, bool, error) {
	cast, err := r.s.repo.DramaCast(r.project.ID, job.CastID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, true, nil
		}
		return nil, false, err
	}
	if cast.Locked || cast.ImageStatus == model.DramaMediaReady || cast.ImageStatus == model.DramaMediaFailed || cast.ImageStatus == model.DramaMediaRunning {
		return nil, true, nil
	}
	if job.AutoRetry > 0 {
		var submitted dramaRevisionPayload
		if err := json.Unmarshal([]byte(job.PayloadJSON), &submitted); err != nil {
			return nil, false, err
		}
		if submitted.Revision != cast.Revision {
			return nil, true, nil
		}
	}
	job.PayloadJSON = encodeDramaRevision(cast.Revision)
	if !dramaCastHasImageBrief(*cast) {
		// 没有外貌或外形描述时不凭名字和画风编造参考图，等补全后再生成。
		if cast.ImageStatus == model.DramaMediaQueued {
			if _, err := r.s.repo.UpdateDramaCastIf(cast.ID, []string{model.DramaMediaQueued}, map[string]any{"image_status": ""}); err != nil {
				return nil, false, err
			}
		}
		return nil, true, nil
	}
	assets := r.settings.Assets
	// 造型以所属角色参考图识别身份，年龄、体态和服装按本次造型，仍使用作品的参考图方案。
	var baseImage *model.DramaCast
	operation := "text_to_image"
	if cast.ParentID != "" {
		base, baseErr := r.s.repo.DramaCast(r.project.ID, cast.ParentID)
		if baseErr != nil {
			return nil, false, baseErr
		}
		// 底图还没生成：等角色本体参考图就绪后再排造型，保证同一张脸。
		if base.ImageStatus != model.DramaMediaReady || base.ImageResourceID == "" {
			return nil, true, nil
		}
		baseImage = base
		operation = "image_to_image"
	}
	prompt := buildDramaCastImagePrompt(r.settings, r.meta, *cast)
	// 资产参考图统一横版 16:9，与作品画幅无关：场景要容纳完整空间，道具要留足展示余量。
	// 角色按参考图方案的画幅（内置方案均为 16:9，自定义方案可改）。画幅通过尺寸参数约束，
	// 不只靠提示词；模型给不出接近的尺寸时直接失败并说明原因，不退回模型默认的方图。
	ratio := r.castImageRatio(cast.Kind)
	request := r.imageRequest(cast.Kind)
	if request.Issue != "" {
		return nil, false, errors.New(request.Issue)
	}
	metadata := r.metadata(job)
	metadata["assetMode"], metadata["assetRatio"] = assets.Mode, ratio
	if assets.SourceSkillID != "" {
		metadata["assetSourceSkillId"], metadata["assetSourcePath"] = assets.SourceSkillID, assets.SourcePath
	}
	config := map[string]any{"count": "1"}
	request.apply(config)
	input := map[string]any{"config": config, "metadata": metadata}
	if baseImage != nil {
		ref, refErr := r.referenceImage(baseImage.ImageResourceID, "参考图1", "reference_image")
		if refErr != nil {
			return nil, false, refErr
		}
		input["referenceImages"] = []any{ref}
	}
	task, err := r.createTaskWith(job, r.settings.Models.imageFor(cast.Kind), "image", operation, prompt, input)
	return task, false, err
}

func dramaScriptTiming(settings DramaSettings, shots []production.ScriptShot, sourceFormat string, imported bool, profile dramaVideoProfile) ([]int64, []production.Segment, error) {
	format := production.NormalizeSourceFormat(sourceFormat)
	if !imported && format == production.SourceNovel {
		return settings.Storyboard.PlanEpisodeTiming(shots, settings.EpisodeSeconds, profile.Durations)
	}
	return settings.Storyboard.PlanWrittenTiming(shots, imported || format == production.SourceStoryboard, profile.Durations)
}

func dramaRenderSize(aspect string) (int, int) {
	switch aspect {
	case "16:9":
		return 1920, 1080
	case "1:1":
		return 1080, 1080
	case "3:4":
		return 1080, 1440
	case "4:3":
		return 1440, 1080
	}
	return 1080, 1920
}

func (s *Service) submitDramaTask(userID string, req CreateTaskRequest, job *model.DramaJob) (*model.Task, error) {
	if s.dramaTaskHook != nil {
		return s.dramaTaskHook(userID, req, nil)
	}
	task, order, err := s.prepareDramaTask(userID, req)
	if err != nil {
		return nil, err
	}
	return s.persistDramaTask(job, task, order)
}

func (s *Service) prepareDramaTask(userID string, req CreateTaskRequest) (*model.Task, *model.BillingOrder, error) {
	prepare := &creationTaskPreparation{}
	req.creationPrepare = prepare
	task, err := s.CreateTask(userID, req)
	if err != nil {
		return nil, nil, err
	}
	var input map[string]any
	if err := json.Unmarshal([]byte(task.InputJSON), &input); err != nil {
		return nil, nil, err
	}
	if err := s.protectTaskSecrets(input); err != nil {
		return nil, nil, err
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		return nil, nil, err
	}
	task.InputJSON = string(encoded)
	return task, prepare.Order, nil
}

func (s *Service) persistDramaTask(job *model.DramaJob, task *model.Task, order *model.BillingOrder) (*model.Task, error) {
	return s.commitDramaTask(job, task, order, bindDramaRunningTask, func(repo *repository.Repository) error {
		if job.RunWhilePaused {
			return nil
		}
		status, err := repo.DramaProductionStatusForUpdate(job.ProjectID)
		if err != nil {
			return err
		}
		if status != model.DramaStatusRunning {
			return repository.ErrDramaJobChanged
		}
		return nil
	})
}

func (s *Service) commitDramaTask(job *model.DramaJob, task *model.Task, order *model.BillingOrder, bind func(*repository.Repository, *model.DramaJob, string) error, admit func(*repository.Repository) error) (*model.Task, error) {
	policy, err := s.RuntimePolicy()
	if err != nil {
		return nil, err
	}
	if order != nil {
		task.BillingOrderID = order.ID
	}
	// 任务与计费预留、作业绑定在同一事务中提交，提交前不会唤醒 dispatcher。绑定只在作业仍是派发前
	// 读到的状态时生效；期间被取消或重试则整笔回滚，不留下已扣费却没人认领的任务。
	unlock := s.lockUserStorage(task.UserID)
	err = s.repo.Transaction(func(repo *repository.Repository) error {
		if err := admit(repo); err != nil {
			return err
		}
		if err := createTaskWithStorageQuotaRepository(repo, task, order, policy); err != nil {
			return err
		}
		return bind(repo, job, task.ID)
	})
	unlock()
	if errors.Is(err, repository.ErrActiveTaskLimit) {
		return nil, BadAuthRequest(fmt.Sprintf("同时排队或运行的任务最多 %d 个，请等待已有任务完成", policy.Task.ActiveTaskLimit))
	}
	if errors.Is(err, repository.ErrInsufficientCredits) {
		return nil, BadAuthRequest("积分不足，请先使用兑换码充值")
	}
	if errors.Is(err, repository.ErrLogicalModelUnavailable) {
		return nil, BadAuthRequest("所选模型已停用、归档或配置已更新，请重新选择")
	}
	if err != nil {
		return nil, err
	}
	s.recordActivity(task.UserID, "task", 1)
	_ = s.log(task.UserID, task.ID, "info", "短剧任务已进入队列并绑定作业", "")
	s.wakeTaskDispatcher()
	return taskForOutput(*task), nil
}
