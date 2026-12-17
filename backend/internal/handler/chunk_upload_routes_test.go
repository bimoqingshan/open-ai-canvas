package handler

import (
	"sync/atomic"
	"testing"
	"time"

	"yingce/backend/internal/service"

	"github.com/gin-gonic/gin"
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
