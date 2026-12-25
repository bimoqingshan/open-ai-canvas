package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"yingce/backend/internal/auth"
	"yingce/backend/internal/model"
	"yingce/backend/internal/platform"
	"yingce/backend/internal/repository"
	"yingce/backend/internal/service"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestChunkedUploadRoutesAreRegistered(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	group := router.Group("/api")
	RegisterChunkedUploadRoutes(group, &service.Service{})
	wanted := map[string]bool{
		"POST /api/resources/uploads":                  false,
		"PUT /api/resources/uploads/:id/chunks/:index": false,
		"POST /api/resources/uploads/:id/complete":     false,
	}
	for _, route := range router.Routes() {
		key := route.Method + " " + route.Path
		if _, exists := wanted[key]; exists {
			wanted[key] = true
		}
	}
	for route, found := range wanted {
		if !found {
			t.Errorf("route %s is not registered", route)
		}
	}
	ShutdownChunkUploadSessions()
}

func TestShutdownChunkUploadSessionsWaitsForDetachedCleanup(t *testing.T) {
	ensureChunkSessionReaper()
	var cleaned atomic.Bool
	entered := make(chan struct{})
	release := make(chan struct{})

	sess := &chunkedUploadSession{
		ID:        "expired-shutdown-session",
		CreatedAt: time.Now().Add(-2 * chunkUploadTTL),
		release: func() error {
			close(entered)
			<-release
			cleaned.Store(true)
			return nil
		},
	}
	chunkUploadSessions.Lock()
	chunkUploadSessions.m[sess.ID] = sess
	chunkUploadSessions.Unlock()

	if got := takeChunkSession(sess.ID); got != nil {
		t.Fatalf("expected expired session to be detached, got %+v", got)
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("detached cleanup did not start")
	}

	shutdownDone := make(chan struct{})
	go func() {
		ShutdownChunkUploadSessions()
		close(shutdownDone)
	}()

	select {
	case <-shutdownDone:
		t.Fatal("ShutdownChunkUploadSessions returned before in-flight cleanup finished")
	case <-time.After(30 * time.Millisecond):
	}

	close(release)
	select {
	case <-shutdownDone:
	case <-time.After(2 * time.Second):
		t.Fatal("ShutdownChunkUploadSessions did not finish after cleanup completed")
	}
	if !cleaned.Load() {
		t.Fatal("detached cleanup did not complete")
	}
}

func TestChunkedUploadSessionPersistsAcrossReplicasAndSurvivesShutdown(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.User{}, &model.AuthSession{}, &model.SystemSetting{}, &model.Resource{}, &model.UploadReservation{}, &model.UserDailyUploadUsage{}, &model.UserStorageGrant{}, &model.UserStorageState{}, &model.StorageLocation{}, &model.UserOSSSetting{}, &model.UserDailyActivity{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.User{ID: "chunk-ha-user", Username: "chunk-ha-user", Status: model.UserStatusActive}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.AuthSession{ID: "chunk-ha-sess", UserID: "chunk-ha-user", TokenHash: auth.HashToken("ha-token"), ExpiresAt: time.Now().Add(time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	policy := platform.DefaultRuntimePolicy()
	data, _ := json.Marshal(policy)
	if err := db.Create(&model.SystemSetting{Key: "runtime_policy", ValueJSON: string(data)}).Error; err != nil {
		t.Fatal(err)
	}

	sharedDataDir := t.TempDir()
	svc := service.New(repository.New(db), sharedDataDir)
	previous := runtimeService
	ConfigureRuntime(svc)
	t.Cleanup(func() {
		ShutdownChunkUploadSessions()
		runtimeService = previous
	})

	gin.SetMode(gin.TestMode)
	router := gin.New()
	RegisterChunkedUploadRoutes(router.Group("/api"), svc)

	doReq := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if strings.HasPrefix(body, "{") {
			req.Header.Set("Content-Type", "application/json")
		}
		req.AddCookie(&http.Cookie{Name: service.SessionCookieName, Value: "chunk-ha-sess.ha-token"})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	payload := "hello-multi-replica-chunk-upload"
	initResp := doReq("POST", "/api/resources/uploads", `{"fileName":"replica.txt","mimeType":"text/plain","kind":"file","size":32}`)
	if initResp.Code != 200 {
		t.Fatalf("init status=%d body=%s", initResp.Code, initResp.Body.String())
	}
	var initBody struct {
		Data struct {
			UploadID string `json:"uploadId"`
		} `json:"data"`
	}
	if err := json.Unmarshal(initResp.Body.Bytes(), &initBody); err != nil || initBody.Data.UploadID == "" {
		t.Fatalf("decode init body: %v body=%s", err, initResp.Body.String())
	}

	sharedMetaPath := filepath.Join(sharedDataDir, "chunk-uploads", initBody.Data.UploadID, "session.json")
	if _, statErr := os.Stat(sharedMetaPath); statErr != nil {
		t.Fatalf("expected persisted session.json at %s: %v", sharedMetaPath, statErr)
	}

	// Simulate routing to another replica or restarting process memory map.
	chunkUploadSessions.Lock()
	delete(chunkUploadSessions.m, initBody.Data.UploadID)
	chunkUploadSessions.Unlock()

	putResp := doReq("PUT", "/api/resources/uploads/"+initBody.Data.UploadID+"/chunks/0", payload)
	if putResp.Code != 200 {
		t.Fatalf("put chunk after replica hop status=%d body=%s", putResp.Code, putResp.Body.String())
	}

	// Also register a non-shared local /tmp session and verify ShutdownChunkUploadSessions
	// cleans local /tmp sessions while preserving shared dataDir sessions.
	localTmpDir := t.TempDir()
	localMarker := filepath.Join(localTmpDir, "local.tmp")
	if err := os.WriteFile(localMarker, []byte("tmp"), 0o600); err != nil {
		t.Fatal(err)
	}
	chunkUploadSessions.Lock()
	chunkUploadSessions.m["deadbeeflocal"] = &chunkedUploadSession{
		ID:        "deadbeeflocal",
		shared:    false,
		Dir:       localTmpDir,
		CreatedAt: time.Now(),
	}
	delete(chunkUploadSessions.m, initBody.Data.UploadID)
	chunkUploadSessions.Unlock()

	ShutdownChunkUploadSessions()
	if _, err := os.Stat(localTmpDir); !os.IsNotExist(err) {
		t.Fatalf("expected non-shared /tmp session dir to be removed on shutdown, err=%v", err)
	}
	if _, err := os.Stat(sharedMetaPath); err != nil {
		t.Fatalf("expected shared session.json to survive replica shutdown, err=%v", err)
	}

	// Complete on surviving/rehydrated replica after clearing in-memory cache again.
	completeResp := doReq("POST", "/api/resources/uploads/"+initBody.Data.UploadID+"/complete", `{}`)
	if completeResp.Code != 200 {
		t.Fatalf("complete status=%d body=%s", completeResp.Code, completeResp.Body.String())
	}

	// Verify sweepExpiredSharedChunkDirs skips active locked session without data race or dir deletion.
	activeID := "abcdef123456"
	activeDir := filepath.Join(sharedDataDir, "chunk-uploads", activeID)
	if err := os.MkdirAll(activeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	metaBytes, _ := json.Marshal(persistedChunkUploadSession{
		ID: activeID, UserID: "chunk-ha-user", Mode: chunkUploadModeServerChunks,
		CreatedAt: time.Now().Add(-2 * chunkUploadTTL),
	})
	if err := os.WriteFile(filepath.Join(activeDir, "session.json"), metaBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	activeSess := &chunkedUploadSession{ID: activeID, UserID: "chunk-ha-user", Dir: activeDir, CreatedAt: time.Now().Add(-2 * chunkUploadTTL)}
	chunkUploadSessions.Lock()
	chunkUploadSessions.m[activeID] = activeSess
	chunkUploadSessions.Unlock()

	activeSess.mu.Lock()
	sweepExpiredSharedChunkDirs(svc)
	if _, err := os.Stat(activeDir); err != nil {
		activeSess.mu.Unlock()
		t.Fatalf("sweepExpiredSharedChunkDirs deleted locked active session dir: %v", err)
	}
	if activeSess.closed {
		activeSess.mu.Unlock()
		t.Fatal("sweepExpiredSharedChunkDirs mutated closed on locked active session")
	}
	activeSess.mu.Unlock()

	// Once unlocked, sweep cleans it up.
	sweepExpiredSharedChunkDirs(svc)
	if _, err := os.Stat(activeDir); !os.IsNotExist(err) {
		t.Fatalf("expected unlocked expired shared dir to be swept, err=%v", err)
	}

	// Verify /complete recovers Ready resource via X-Idempotency-Key even after session deletion.
	initIdemReq := httptest.NewRequest("POST", "/api/resources/uploads", strings.NewReader(`{"fileName":"idem.txt","mimeType":"text/plain","kind":"file","size":5}`))
	initIdemReq.Header.Set("Content-Type", "application/json")
	initIdemReq.Header.Set("X-Idempotency-Key", "retry-after-complete-key")
	initIdemReq.AddCookie(&http.Cookie{Name: service.SessionCookieName, Value: "chunk-ha-sess.ha-token"})
	initIdemW := httptest.NewRecorder()
	router.ServeHTTP(initIdemW, initIdemReq)
	if initIdemW.Code != 200 {
		t.Fatalf("init idem status=%d body=%s", initIdemW.Code, initIdemW.Body.String())
	}
	var idemInit struct {
		Data struct {
			UploadID string `json:"uploadId"`
		} `json:"data"`
	}
	_ = json.Unmarshal(initIdemW.Body.Bytes(), &idemInit)
	if put := doReq("PUT", "/api/resources/uploads/"+idemInit.Data.UploadID+"/chunks/0", "hello"); put.Code != 200 {
		t.Fatalf("put idem chunk status=%d body=%s", put.Code, put.Body.String())
	}
	if comp := doReq("POST", "/api/resources/uploads/"+idemInit.Data.UploadID+"/complete", `{}`); comp.Code != 200 {
		t.Fatalf("complete idem status=%d body=%s", comp.Code, comp.Body.String())
	}
	retryReq := httptest.NewRequest("POST", "/api/resources/uploads/"+idemInit.Data.UploadID+"/complete", strings.NewReader(`{"idempotencyKey":"retry-after-complete-key"}`))
	retryReq.Header.Set("Content-Type", "application/json")
	retryReq.AddCookie(&http.Cookie{Name: service.SessionCookieName, Value: "chunk-ha-sess.ha-token"})
	retryW := httptest.NewRecorder()
	router.ServeHTTP(retryW, retryReq)
	if retryW.Code != 200 {
		t.Fatalf("expected idempotent retry after complete to return 200, got %d body=%s", retryW.Code, retryW.Body.String())
	}
}

func TestAcquireChunkPutSlotBoundsPerUserConcurrency(t *testing.T) {
	owner := "chunk-slot-test-user"
	releases := make([]func(), 0, chunkUploadMaxConcurrentPutsPerUser)
	for i := 0; i < chunkUploadMaxConcurrentPutsPerUser; i++ {
		release, ok := acquireChunkPutSlot(owner)
		if !ok {
			t.Fatalf("expected slot %d to be acquired", i)
		}
		releases = append(releases, release)
	}
	if _, ok := acquireChunkPutSlot(owner); ok {
		t.Fatal("expected concurrency cap to reject extra in-flight chunk PUT")
	}
	// Another user must remain unaffected.
	otherRelease, ok := acquireChunkPutSlot("other-chunk-slot-user")
	if !ok {
		t.Fatal("expected separate user to acquire chunk PUT slot")
	}
	otherRelease()

	// Releasing twice must be idempotent and only free one slot.
	releases[0]()
	releases[0]()
	if extra, ok := acquireChunkPutSlot(owner); !ok {
		t.Fatal("expected slot to become available after release")
	} else {
		extra()
	}
	for _, release := range releases[1:] {
		release()
	}
	chunkUploadPutInFlight.Lock()
	remaining := chunkUploadPutInFlight.m[owner]
	chunkUploadPutInFlight.Unlock()
	if remaining != 0 {
		t.Fatalf("expected map entry cleaned up, remaining=%d", remaining)
	}
}

func TestDirectUploadFallbackCleansNonCommunityReservationsAndProtectsCommunityRateLimit(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(
		&model.User{},
		&model.AuthSession{},
		&model.SystemSetting{},
		&model.CanvasProject{},
		&model.CommunityWork{},
		&model.Resource{},
		&model.DirectUploadSession{},
		&model.UploadReservation{},
		&model.UserDailyUploadUsage{},
		&model.UserStorageGrant{},
		&model.UserStorageState{},
		&model.StorageLocation{},
		&model.UserOSSSetting{},
		&model.UserDailyActivity{},
	); err != nil {
		t.Fatal(err)
	}
	userID := "fallback-rl-user"
	projectID := "fallback-rl-canvas"
	if err := db.Create(&model.User{ID: userID, Username: userID, Status: model.UserStatusActive}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.AuthSession{ID: "fallback-rl-sess", UserID: userID, TokenHash: auth.HashToken("fb-token"), ExpiresAt: time.Now().Add(time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.CanvasProject{ID: projectID, UserID: userID, Title: "测试画布"}).Error; err != nil {
		t.Fatal(err)
	}
	policy := platform.DefaultRuntimePolicy()
	policy.Request.CommunityWorkUploadPerDay = 2
	policy.Request.ResourceUploadPerMinute = 50
	data, _ := json.Marshal(policy)
	if err := db.Create(&model.SystemSetting{Key: "runtime_policy", ValueJSON: string(data)}).Error; err != nil {
		t.Fatal(err)
	}

	svc := service.New(repository.New(db), t.TempDir())
	previous := runtimeService
	ConfigureRuntime(svc)
	t.Cleanup(func() {
		ShutdownChunkUploadSessions()
		runtimeService = previous
	})

	gin.SetMode(gin.TestMode)
	router := gin.New()
	RegisterChunkedUploadRoutes(router.Group("/api"), svc)

	doPost := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/resources/uploads", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: service.SessionCookieName, Value: "fallback-rl-sess.fb-token"})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	seedDirectSession := func(id, purpose, kind string, size int64) {
		t.Helper()
		now := time.Now()
		if err := db.Create(&model.UploadReservation{
			ID: id, UserID: userID, Size: size, Day: now.UTC().Format("2006-01-02"), ExpiresAt: now.Add(time.Hour),
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.DirectUploadSession{
			ID: id, UserID: userID, Purpose: purpose, Kind: kind, Size: size, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}).Error; err != nil {
			t.Fatal(err)
		}
		chunkUploadSessions.Lock()
		chunkUploadSessions.m[id] = &chunkedUploadSession{ID: id, UserID: userID, Mode: chunkUploadModeDirectS3, Purpose: purpose, CreatedAt: now}
		chunkUploadSessions.Unlock()
	}

	// 1. 普通封面直传会话降级到 server-chunks 时，旧的预留会话和内存会话必须被清理。
	seedDirectSession("cover-direct-1", service.UploadPurposeResource, "image", 3<<20)
	coverResp1 := doPost(`{"fileName":"cover1.png","mimeType":"image/png","kind":"image","size":3145728,"purpose":"resource","directPreferred":false,"fallbackFromUploadId":"cover-direct-1"}`)
	if coverResp1.Code != http.StatusOK {
		t.Fatalf("cover fallback 1 status=%d body=%s", coverResp1.Code, coverResp1.Body.String())
	}
	var oldDirectCount, oldResCount int64
	db.Model(&model.DirectUploadSession{}).Where("id = ?", "cover-direct-1").Count(&oldDirectCount)
	db.Model(&model.UploadReservation{}).Where("id = ?", "cover-direct-1").Count(&oldResCount)
	if oldDirectCount != 0 || oldResCount != 0 {
		t.Fatalf("expected cover-direct-1 cleaned up, direct=%d reservation=%d", oldDirectCount, oldResCount)
	}
	chunkUploadSessions.Lock()
	_, stillInMem := chunkUploadSessions.m["cover-direct-1"]
	chunkUploadSessions.Unlock()
	if stillInMem {
		t.Fatal("expected cover-direct-1 detached from in-memory session map")
	}

	// 2. 清理掉 cover fallback 产生的新会话后，验证另一张封面直传降级同样不会占位导致社区视频 429。
	db.Where("user_id = ?", userID).Delete(&model.UploadReservation{})
	db.Where("user_id = ?", userID).Delete(&model.DirectUploadSession{})
	seedDirectSession("cover-direct-2", service.UploadPurposeResource, "image", 3<<20)
	if w := doPost(`{"fileName":"cover2.png","mimeType":"image/png","kind":"image","size":3145728,"purpose":"resource","directPreferred":false,"fallbackFromUploadId":"cover-direct-2"}`); w.Code != http.StatusOK {
		t.Fatalf("cover fallback 2 status=%d body=%s", w.Code, w.Body.String())
	}
	var activeRes int64
	db.Model(&model.UploadReservation{}).Where("user_id = ?", userID).Count(&activeRes)
	if activeRes != 1 {
		t.Fatalf("expected only 1 active reservation after cover fallback, got %d", activeRes)
	}

	// 3. 当预留校验失败（如视频 <30s 或并发槽已满）时，不得消耗社区作品日上传限流计数。
	db.Where("user_id = ?", userID).Delete(&model.UploadReservation{})
	db.Where("user_id = ?", userID).Delete(&model.DirectUploadSession{})
	for i := 0; i < 3; i++ {
		w := doPost(`{"fileName":"short.mp4","mimeType":"video/mp4","kind":"video","size":4194304,"durationMs":5000,"purpose":"community_work_video","canvasProjectId":"` + projectID + `","directPreferred":false}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("short video attempt %d status=%d body=%s", i, w.Code, w.Body.String())
		}
	}
	// 占满 2 个并发槽，触发 ErrUploadSessionLimit (429 同时进行中的上传过多)。
	seedDirectSession("blocker-1", service.UploadPurposeResource, "image", 3<<20)
	seedDirectSession("blocker-2", service.UploadPurposeResource, "image", 3<<20)
	for i := 0; i < 2; i++ {
		w := doPost(`{"fileName":"work.mp4","mimeType":"video/mp4","kind":"video","size":4194304,"durationMs":45000,"purpose":"community_work_video","canvasProjectId":"` + projectID + `","directPreferred":false}`)
		if w.Code != http.StatusTooManyRequests || !strings.Contains(w.Body.String(), "同时进行中的上传过多") {
			t.Fatalf("blocked video attempt %d status=%d body=%s", i, w.Code, w.Body.String())
		}
	}
	// 释放占槽会话后，用户应仍保有完整的 2 次社区视频日上传额度，第 3 次返回限流且回滚预留。
	db.Where("user_id = ?", userID).Delete(&model.UploadReservation{})
	db.Where("user_id = ?", userID).Delete(&model.DirectUploadSession{})
	for i := 0; i < 2; i++ {
		w := doPost(`{"fileName":"ok.mp4","mimeType":"video/mp4","kind":"video","size":4194304,"durationMs":45000,"purpose":"community_work_video","canvasProjectId":"` + projectID + `","directPreferred":false}`)
		if w.Code != http.StatusOK {
			t.Fatalf("valid community video %d status=%d body=%s", i, w.Code, w.Body.String())
		}
		db.Where("user_id = ?", userID).Delete(&model.UploadReservation{})
	}
	limited := doPost(`{"fileName":"third.mp4","mimeType":"video/mp4","kind":"video","size":4194304,"durationMs":45000,"purpose":"community_work_video","canvasProjectId":"` + projectID + `","directPreferred":false}`)
	if limited.Code != http.StatusTooManyRequests || !strings.Contains(limited.Body.String(), "请求次数已达上限") {
		t.Fatalf("expected 3rd valid community video to hit daily rate limit, status=%d body=%s", limited.Code, limited.Body.String())
	}
	var afterLimited int64
	db.Model(&model.UploadReservation{}).Where("user_id = ?", userID).Count(&afterLimited)
	if afterLimited != 0 {
		t.Fatalf("expected reservation rolled back when daily rate limit rejects request, got %d", afterLimited)
	}
}
