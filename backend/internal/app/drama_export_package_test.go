package app

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestPrepareDramaAssetPackageBatchesQueriesAndPreservesManifest(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatal(err)
	}
	conn, _ := db.DB()
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = conn.Close() })
	if err := db.AutoMigrate(
		&model.Project{},
		&model.DramaProduction{},
		&model.DramaCast{},
		&model.DramaEpisode{},
		&model.DramaSegment{},
		&model.DramaShot{},
		&model.DramaTake{},
		&model.Resource{},
	); err != nil {
		t.Fatal(err)
	}

	svc := &Service{repo: repository.New(db), dataDir: t.TempDir()}
	if err := os.MkdirAll(filepath.Join(svc.dataDir, "resources"), 0o700); err != nil {
		t.Fatal(err)
	}
	createRes := func(id, kind, mime, objKey string) {
		t.Helper()
		res := model.Resource{
			ID: id, UserID: "owner", Kind: kind, Status: model.ResourceStatusReady,
			Provider: "local", ObjectKey: objKey, MimeType: mime, Size: 5,
		}
		if err := db.Create(&res).Error; err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(svc.dataDir, "resources", objKey), []byte("hello"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := db.Create(&model.Project{ID: "proj-1", UserID: "owner", Name: "批次测试剧"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.DramaProduction{ProjectID: "proj-1", UserID: "owner", SettingsJSON: `{"aspectRatio":"9:16"}`}).Error; err != nil {
		t.Fatal(err)
	}

	// Seed 5 casts (including a look with ParentID + upload prompt vs generated prompt).
	createRes("img-c1", "image", "image/png", "img-c1.png")
	createRes("aud-c1", "audio", "audio/mpeg", "aud-c1.mp3")
	createRes("img-c2", "image", "image/png", "img-c2.png")
	createRes("img-c3", "image", "image/jpeg", "img-c3.jpg")
	for _, cast := range []model.DramaCast{
		{ID: "c1", ProjectID: "proj-1", Kind: "character", Name: "主角", Position: 1, ImageResourceID: "img-c1", VoiceSampleResourceID: "aud-c1", Role: "男主"},
		{ID: "c2", ProjectID: "proj-1", Kind: "character", Name: "主角战损", ParentID: "c1", LookName: "战损装", Position: 2, ImageResourceID: "img-c2"},
		{ID: "c3", ProjectID: "proj-1", Kind: "scene", Name: "古宅", Position: 1, ImageResourceID: "img-c3"},
		{ID: "c4", ProjectID: "proj-1", Kind: "prop", Name: "玉佩", Position: 1},
	} {
		if err := db.Create(&cast).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, take := range []model.DramaTake{
		{ID: "t1-old", ProjectID: "proj-1", OwnerID: "c1", Kind: "cast", Version: 1, ResourceID: "img-c1", Prompt: "旧提示词"},
		{ID: "t1-new", ProjectID: "proj-1", OwnerID: "c1", Kind: "cast", Version: 2, ResourceID: "img-c1", Prompt: "最新生成提示词"},
		{ID: "t2-up", ProjectID: "proj-1", OwnerID: "c2", Kind: "cast", Version: 1, ResourceID: "img-c2", Prompt: dramaTakeUploadPrompt},
		{ID: "t3-gen", ProjectID: "proj-1", OwnerID: "c3", Kind: "cast", Version: 1, ResourceID: "img-c3", Prompt: "古宅雾景"},
	} {
		if err := db.Create(&take).Error; err != nil {
			t.Fatal(err)
		}
	}

	// Seed 8 episodes * 3 segments = 24 segments + final videos to make N+1 obvious if present.
	episodeIDs := make([]string, 0, 8)
	for ep := 8; ep >= 1; ep-- {
		epID := fmt.Sprintf("ep-%02d", ep)
		episodeIDs = append(episodeIDs, epID)
		finalResID := fmt.Sprintf("final-%02d", ep)
		createRes(finalResID, "video", "video/mp4", finalResID+".mp4")
		if err := db.Create(&model.DramaEpisode{
			ID: epID, ProjectID: "proj-1", Number: ep, Title: fmt.Sprintf("第%d集标题", ep),
			Synopsis: "简介", FinalResourceID: finalResID,
		}).Error; err != nil {
			t.Fatal(err)
		}
		for seg := 0; seg < 3; seg++ {
			vidID := fmt.Sprintf("seg-%02d-%d", ep, seg)
			createRes(vidID, "video", "video/mp4", vidID+".mp4")
			status := model.DramaMediaReady
			if seg == 1 {
				status = model.DramaMediaStale
			}
			if err := db.Create(&model.DramaSegment{
				ID: fmt.Sprintf("s-%02d-%d", ep, seg), ProjectID: "proj-1", EpisodeID: epID,
				SegmentIndex: seg, VideoStatus: status, VideoResourceID: vidID,
				VideoSeconds: 4, VideoPrompt: fmt.Sprintf("段提示词-%d-%d", ep, seg),
			}).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Create(&model.DramaShot{
				ID: fmt.Sprintf("h-%02d-%d", ep, seg), ProjectID: "proj-1", EpisodeID: epID,
				Position: seg*10 + 1, SegmentIndex: seg, SegmentTitle: fmt.Sprintf("剧情段%d", seg+1),
				Scene: "室内", Speaker: "主角", Dialogue: "台词", DurationMs: 2000,
			}).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	// Episode without shots for error check.
	if err := db.Create(&model.DramaEpisode{ID: "ep-empty", ProjectID: "proj-1", Number: 9, Title: "空集"}).Error; err != nil {
		t.Fatal(err)
	}

	var queryCount int
	if err := db.Callback().Query().After("gorm:query").Register("test:count_drama_export_queries", func(tx *gorm.DB) {
		queryCount++
	}); err != nil {
		t.Fatal(err)
	}

	archive, err := svc.PrepareDramaAssetPackage("owner", "proj-1", DramaAssetPackageRequest{
		EpisodeIDs: episodeIDs,
		Media:      true,
		Prompts:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Expected queries: ProjectForUser, DramaProduction, DramaCasts, DramaEpisodesByIDs,
	// DramaShotsByEpisodeIDs, DramaSegmentsByEpisodeIDs, DramaTakesByCastIDs, ResourcesForUserIDs = 8.
	if queryCount > 10 {
		t.Fatalf("PrepareDramaAssetPackage executed %d queries for 4 casts and 8 episodes (24 segments); N+1 regression", queryCount)
	}

	var buf bytes.Buffer
	if err := svc.WriteDramaArchive(context.Background(), "owner", archive, &buf); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if len(zr.File) == 0 || !strings.HasSuffix(zr.File[0].Name, "/"+dramaAssetManifestFile) {
		t.Fatalf("manifest should be first entry in archive")
	}
	rc, err := zr.File[0].Open()
	if err != nil {
		t.Fatal(err)
	}
	rawManifest, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatal(err)
	}
	var manifest dramaAssetManifest
	if err := json.Unmarshal(rawManifest, &manifest); err != nil {
		t.Fatal(err)
	}
	if len(manifest.Cast) != 4 || len(manifest.Episodes) != 8 {
		t.Fatalf("manifest counts = (%d casts, %d episodes), want (4, 8)", len(manifest.Cast), len(manifest.Episodes))
	}
	// Check cast prompts and look name mapping.
	if manifest.Cast[0].ImagePrompt != "最新生成提示词" || manifest.Cast[0].VoiceSample == "" {
		t.Fatalf("unexpected cast[0]: %+v", manifest.Cast[0])
	}
	if manifest.Cast[1].Name != "主角" || manifest.Cast[1].LookName != "战损装" || manifest.Cast[1].ImagePrompt != "" {
		t.Fatalf("unexpected look cast[1]: %+v", manifest.Cast[1])
	}
	// Check episodes are sorted ascending by Number.
	for i, ep := range manifest.Episodes {
		if ep.Number != i+1 || len(ep.Segments) != 3 || len(ep.Shots) != 3 || ep.Final == "" {
			t.Fatalf("unexpected episode[%d]: %+v", i, ep)
		}
		for sIdx, seg := range ep.Segments {
			if seg.Video == "" {
				t.Fatalf("episode %d segment %d missing video path", ep.Number, sIdx)
			}
		}
	}

	// Verify exact error messages for missing episode and episode without shots.
	_, err = svc.PrepareDramaAssetPackage("owner", "proj-1", DramaAssetPackageRequest{EpisodeIDs: []string{"missing"}, Prompts: true})
	var appErr *AppError
	if !errors.As(err, &appErr) || appErr.Status != 404 || appErr.Message != "所选剧集不存在" {
		t.Fatalf("missing episode error = %v, want 404 所选剧集不存在", err)
	}
	_, err = svc.PrepareDramaAssetPackage("owner", "proj-1", DramaAssetPackageRequest{EpisodeIDs: []string{"ep-empty"}, Prompts: true})
	if !errors.As(err, &appErr) || appErr.Status != 400 || !strings.Contains(appErr.Message, "第 9 集还没有拆解分镜，不能打包") {
		t.Fatalf("empty shots error = %v, want 400 第 9 集还没有拆解分镜，不能打包", err)
	}
}
