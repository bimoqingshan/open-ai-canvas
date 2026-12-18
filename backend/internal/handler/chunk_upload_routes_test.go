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
}
