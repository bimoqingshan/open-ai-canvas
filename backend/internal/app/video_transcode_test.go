package app

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

// stsdBox 构造仅含 first-sample-entry fourcc 的最小 stsd box（置于 moov 切片内）。
func stsdBoxWithFourcc(fourcc string) []byte {
	b := make([]byte, 24)
	binary.BigEndian.PutUint32(b[0:4], 24)
	copy(b[4:8], "stsd")
	// body: version/flags(4) + entry_count(4)=1 + entry_size(4) + fourcc(4)
	binary.BigEndian.PutUint32(b[12:16], 1)
	binary.BigEndian.PutUint32(b[16:20], 8)
	copy(b[20:24], fourcc)
	return b
}

func TestCodecFromMoov(t *testing.T) {
	cases := []struct {
		fourcc string
		want   string
	}{
		{"hvc1", videoCodecH265},
		{"hev1", videoCodecH265},
		{"avc1", videoCodecH264},
		{"av01", videoCodecAV1},
		{"vp09", videoCodecVP9},
	}
	for _, c := range cases {
		if got := codecFromMoov(stsdBoxWithFourcc(c.fourcc)); got != c.want {
			t.Errorf("codecFromMoov(%s) = %q, want %q", c.fourcc, got, c.want)
		}
	}
	if got := codecFromMoov([]byte{0, 1, 2, 3}); got != "" {
		t.Errorf("garbage moov codec = %q, want empty", got)
	}
}

func TestProbeVideoCodecReadsRealFile(t *testing.T) {
	// 构造 ftyp + moov(含 hvc1 stsd) 的最小 mp4 文件，验证 probeVideoCodec 走文件读取路径。
	stsd := stsdBoxWithFourcc("hvc1")
	moov := make([]byte, 8+len(stsd))
	binary.BigEndian.PutUint32(moov[0:4], uint32(len(moov)))
	copy(moov[4:8], "moov")
	copy(moov[8:], stsd)
	full := make([]byte, 0, 16+len(moov))
	ftyp := make([]byte, 16)
	binary.BigEndian.PutUint32(ftyp[0:4], 16)
	copy(ftyp[4:8], "ftyp")
	copy(ftyp[8:12], "isom")
	full = append(full, ftyp...)
	full = append(full, moov...)

	path := filepath.Join(t.TempDir(), "clip.mp4")
	if err := os.WriteFile(path, full, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := probeVideoCodec(path); got != videoCodecH265 {
		t.Errorf("probeVideoCodec = %q, want h265", got)
	}
}

// TestBackfillRejudgesLegacyNoneVideos 覆盖修复：判定规则变更前（H.265/MPEG-4 Part 2
// 曾被误判可播）落 none 的存量本地视频，启动回填必须重新按 codec 判定——
// H.264 保持 none（幂等），MPEG-4 触发转码并最终落到 failed/ready 终态。
func TestBackfillRejudgesLegacyNoneVideos(t *testing.T) {
	service, db := newProjectAssetLinkTestService(t)
	dataDir := t.TempDir()
	service.dataDir = dataDir

	seedLegacy := func(id, fourcc string) {
		t.Helper()
		stsd := stsdBoxWithFourcc(fourcc)
		moov := make([]byte, 8+len(stsd))
		binary.BigEndian.PutUint32(moov[0:4], uint32(len(moov)))
		copy(moov[4:8], "moov")
		copy(moov[8:], stsd)
		ftyp := make([]byte, 16)
		binary.BigEndian.PutUint32(ftyp[0:4], 16)
		copy(ftyp[4:8], "ftyp")
		copy(ftyp[8:12], "isom")
		full := append(append([]byte{}, ftyp...), moov...)
		rel := filepath.Join("clips", id+".mp4")
		p := filepath.Join(dataDir, "resources", filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, full, 0o644); err != nil {
			t.Fatal(err)
		}
		res := model.Resource{
			ID: id, UserID: "user-1", Kind: "video", Status: model.ResourceStatusReady,
			Provider: "local", ObjectKey: rel, PlaybackStatus: model.PlaybackStatusNone,
		}
		if err := db.Create(&res).Error; err != nil {
			t.Fatal(err)
		}
	}
	seedLegacy("legacy-h264", "avc1")
	seedLegacy("legacy-mpeg4", "mp4v")

	service.BackfillPlaybackTranscodes()

	var h264 model.Resource
	if err := db.First(&h264, "id = ?", "legacy-h264").Error; err != nil {
		t.Fatal(err)
	}
	if h264.PlaybackStatus != model.PlaybackStatusNone {
		t.Fatalf("H.264 存量 none 行被错误改判为 %q", h264.PlaybackStatus)
	}

	// MPEG-4 行应被抢占转码。fake mp4 不含真实视频流，ffmpeg 解码必败 → failed；
	// 若某环境恰有同名 ready 副本则也接受。轮询直到终态，避免 goroutine 竞态。
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Log("无 ffmpeg，跳过 MPEG-4 终态断言")
		return
	}
	var mp4v model.Resource
	deadline := time.Now().Add(10 * time.Second)
	for {
		if err := db.First(&mp4v, "id = ?", "legacy-mpeg4").Error; err != nil {
			t.Fatal(err)
		}
		if mp4v.PlaybackStatus == model.PlaybackStatusFailed || mp4v.PlaybackStatus == model.PlaybackStatusReady {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("MPEG-4 存量行未达终态，停在 %q（error=%q）", mp4v.PlaybackStatus, mp4v.PlaybackError)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if mp4v.PlaybackStatus != model.PlaybackStatusFailed {
		t.Fatalf("fake mp4v 应转码失败落 failed，实际 %q", mp4v.PlaybackStatus)
	}
}

func TestBackfillPlaybackContinuesPastFailedBatch(t *testing.T) {
	s, db := newProjectAssetLinkTestService(t)
	s.dataDir = t.TempDir()
	created := time.Now().UTC()
	for i := 0; i < 23; i++ {
		res := model.Resource{ID: fmt.Sprintf("video-%02d", i), UserID: "user", Kind: "video", Provider: "local", Status: model.ResourceStatusReady, CreatedAt: created}
		if err := db.Create(&res).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Exec(`CREATE TRIGGER block_first_page BEFORE UPDATE ON resources
		WHEN OLD.id < 'video-20' AND NEW.playback_status = 'none'
		BEGIN SELECT RAISE(ABORT, 'blocked playback save'); END`).Error; err != nil {
		t.Fatal(err)
	}
	s.BackfillPlaybackTranscodes()
	var marked int64
	if err := db.Model(&model.Resource{}).Where("playback_status = ?", model.PlaybackStatusNone).Count(&marked).Error; err != nil || marked != 3 {
		t.Fatalf("videos marked after blocked page = %d, want 3, err=%v", marked, err)
	}
}

func newPlaybackTerminalFixture(t *testing.T) (*Service, *gorm.DB, string) {
	t.Helper()
	s, db := newProjectAssetLinkTestService(t)
	s.dataDir = t.TempDir()
	resource := model.Resource{ID: "video", UserID: "user", Kind: "video", Provider: "local", Status: model.ResourceStatusReady}
	if err := db.Create(&resource).Error; err != nil {
		t.Fatal(err)
	}
	if claimed, err := s.repo.ClaimPlaybackTranscodeWithLease(resource.ID, "worker", playbackLeaseTTL); err != nil || !claimed {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	dir := filepath.Join(s.dataDir, playbackDirName)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	return s, db, filepath.Join(dir, resource.ID+".mp4")
}

func TestPlaybackLeaseLogsOnlyDatabaseFailures(t *testing.T) {
	s, db, _ := newPlaybackTerminalFixture(t)
	// 只需通过可执行文件探测，租约冲突、抢占失败和停机分支都不应启动 ffmpeg。
	bin := t.TempDir()
	name := "ffmpeg"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if err := os.WriteFile(filepath.Join(bin, name), nil, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	resource := model.Resource{ID: "video", Kind: "video", Provider: "local", Status: model.ResourceStatusReady, ObjectKey: "private.mp4"}
	dir := filepath.Join(s.dataDir, "resources")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	moov := append([]byte{0, 0, 0, 32, 'm', 'o', 'o', 'v'}, stsdBoxWithFourcc("hvc1")...)
	if err := os.WriteFile(filepath.Join(dir, resource.ObjectKey), moov, 0o600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	s.maybeStartPlaybackTranscode(&resource)
	if strings.Contains(logs.String(), "playback transcode") || resource.PlaybackStatus != "" {
		t.Fatalf("an existing lease should be a quiet skip: %s", logs.String())
	}
	if err := s.repo.ReleasePlaybackTranscodeLease(resource.ID, "worker"); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TRIGGER block_claim BEFORE UPDATE ON resources WHEN NEW.playback_status = 'processing'
		BEGIN SELECT RAISE(ABORT, 'private database message'); END`).Error; err != nil {
		t.Fatal(err)
	}
	s.maybeStartPlaybackTranscode(&resource)
	if resource.PlaybackStatus != "" || !strings.Contains(logs.String(), "playback transcode claim failed: resource=video error_type=") {
		t.Fatalf("missing claim failure: %s", logs.String())
	}
	if err := db.Exec(`DROP TRIGGER block_claim`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TRIGGER block_release BEFORE UPDATE ON resources WHEN NEW.playback_status = ''
		BEGIN SELECT RAISE(ABORT, 'private database message'); END`).Error; err != nil {
		t.Fatal(err)
	}
	s.closePlaybackTranscodes()
	s.maybeStartPlaybackTranscode(&resource)
	if !strings.Contains(logs.String(), "playback transcode release failed: resource=video error_type=") || strings.Contains(logs.String(), "private") {
		t.Fatalf("missing release failure or leaked private details: %s", logs.String())
	}
}

func TestPlaybackTranscodePublishesRealH264(t *testing.T) {
	requireFFmpegTools(t)
	s, _, dst := newPlaybackTerminalFixture(t)
	src := filepath.Join(s.dataDir, "source.mp4")
	writeTestVideo(t, src, 96, 64, nil)
	s.runPlaybackTranscode(context.Background(), "user", "video", src, "worker")
	got, err := s.repo.Resource("video")
	if err != nil || got.PlaybackStatus != model.PlaybackStatusReady || got.PlaybackObjectKey != "video.mp4" || got.PlaybackLeaseOwner != "" {
		t.Fatalf("playback after ffmpeg: %+v, %v", got, err)
	}
	if probeVideoCodec(dst) != videoCodecH264 || probeVideoCodec(src) != videoCodecH264 {
		t.Fatal("expected both the playback copy and the original to remain readable")
	}
}

func TestPlaybackTranscodeChecksOutputBeforePublishing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("ffmpeg fixture uses a POSIX shell script")
	}
	bin := t.TempDir()
	script := "#!/bin/sh\nfor output; do :; done\ncp \"$TRANSCODE_OUTPUT\" \"$output\"\n"
	if err := os.WriteFile(filepath.Join(bin, "ffmpeg"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, codec := range []string{"empty", "hvc1", "avc1"} {
		t.Run(codec, func(t *testing.T) {
			s, _, dst := newPlaybackTerminalFixture(t)
			var output []byte
			if codec != "empty" {
				output = append([]byte{0, 0, 0, 32, 'm', 'o', 'o', 'v'}, stsdBoxWithFourcc(codec)...)
			}
			fixture := filepath.Join(s.dataDir, "output.mp4")
			if err := os.WriteFile(fixture, output, 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("TRANSCODE_OUTPUT", fixture)
			s.runPlaybackTranscode(context.Background(), "user", "video", "source.mp4", "worker")
			got, err := s.repo.Resource("video")
			if err != nil || got.PlaybackLeaseOwner != "" || got.Status != model.ResourceStatusReady {
				t.Fatalf("unexpected resource or lease after transcode: %+v, %v", got, err)
			}
			if files, err := filepath.Glob(dst + ".tmp.*"); err != nil || len(files) != 0 {
				t.Fatalf("leftover transcode files: %v, %v", files, err)
			}
			if codec == "avc1" {
				if got.PlaybackStatus != model.PlaybackStatusReady || got.PlaybackObjectKey != "video.mp4" || probeVideoCodec(dst) != videoCodecH264 {
					t.Fatalf("valid playback was not published: %+v", got)
				}
				return
			}
			if got.PlaybackStatus != model.PlaybackStatusFailed || got.PlaybackObjectKey != "" || !strings.Contains(got.PlaybackError, "H.264") {
				t.Fatalf("invalid playback was not rejected: %+v", got)
			}
			if _, err := os.Stat(dst); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("invalid playback file was published: %v", err)
			}
		})
	}
}

func TestPlaybackTerminalRetriesLookup(t *testing.T) {
	s, db, dst := newPlaybackTerminalFixture(t)
	moov := append([]byte{0, 0, 0, 32, 'm', 'o', 'o', 'v'}, stsdBoxWithFourcc("avc1")...)
	if err := os.WriteFile(dst, moov, 0o600); err != nil {
		t.Fatal(err)
	}
	failed := false
	if err := db.Callback().Query().After("gorm:query").Register("test:playback_lookup", func(tx *gorm.DB) {
		if !failed && tx.Statement.Table == "resources" && strings.Contains(tx.Statement.SQL.String(), "AND user_id =") {
			failed = true
			tx.AddError(errors.New("temporary lookup failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	s.runPlaybackTranscode(context.Background(), "user", "video", "", "worker")
	got, err := s.repo.Resource("video")
	if !failed || err != nil || got.PlaybackStatus != model.PlaybackStatusReady || got.PlaybackLeaseOwner != "" {
		t.Fatalf("playback should become ready after transient lookup failure: injected=%t got=%+v err=%v", failed, got, err)
	}
}

func TestPlaybackTerminalRetriesWriteWithoutRepeatingRename(t *testing.T) {
	s, db, dst := newPlaybackTerminalFixture(t)
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, []byte("transcoded"), 0o600); err != nil {
		t.Fatal(err)
	}
	writes := 0
	if err := db.Callback().Update().Before("gorm:update").Register("test:playback_save", func(tx *gorm.DB) {
		values, _ := tx.Statement.Dest.(map[string]any)
		if values["playback_status"] == model.PlaybackStatusReady {
			writes++
			if writes == 1 {
				tx.AddError(errors.New("temporary save failure"))
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	s.persistTerminalPlayback(context.Background(), "user", "video", "worker", tmp, nil)
	got, err := s.repo.Resource("video")
	if err != nil || writes != 2 || time.Since(started) < time.Second || got.PlaybackStatus != model.PlaybackStatusReady || got.PlaybackObjectKey != "video.mp4" {
		t.Fatalf("expected ready after one delayed retry: writes=%d got=%+v err=%v", writes, got, err)
	}
	if data, err := os.ReadFile(dst); err != nil || string(data) != "transcoded" {
		t.Fatalf("unexpected playback file: %q err=%v", data, err)
	}
}

func TestPlaybackTerminalCancellationReleasesLease(t *testing.T) {
	s, db, _ := newPlaybackTerminalFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	writes := 0
	if err := db.Callback().Update().Before("gorm:update").Register("test:cancel_save", func(tx *gorm.DB) {
		values, _ := tx.Statement.Dest.(map[string]any)
		if values["playback_status"] == model.PlaybackStatusFailed {
			writes++
			tx.AddError(errors.New("temporary save failure"))
			time.AfterFunc(20*time.Millisecond, cancel)
		}
	}); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	s.persistTerminalPlayback(ctx, "user", "video", "worker", "", errors.New("transcode failed"))
	got, err := s.repo.Resource("video")
	if err != nil || writes != 1 || time.Since(started) >= time.Second || got.PlaybackStatus != "" || got.PlaybackLeaseOwner != "" {
		t.Fatalf("cancellation should interrupt backoff and release lease: writes=%d got=%+v err=%v", writes, got, err)
	}
}

func TestPlaybackTerminalStaleOwnerCannotReplaceFile(t *testing.T) {
	s, _, dst := newPlaybackTerminalFixture(t)
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.persistTerminalPlayback(context.Background(), "user", "video", "old-worker", tmp, nil)
	got, err := s.repo.Resource("video")
	if err != nil || got.PlaybackLeaseOwner != "worker" || got.PlaybackStatus != model.PlaybackStatusProcessing {
		t.Fatalf("new owner's lease changed: got=%+v err=%v", got, err)
	}
	for _, path := range []string{tmp, dst} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stale owner left %s: %v", path, err)
		}
	}
}

type failingResourceSaver struct {
	failTimes int
	calls     int
}

func (s *failingResourceSaver) SaveResourcePlayback(*model.Resource) error {
	s.calls++
	if s.calls <= s.failTimes {
		return errors.New("db busy")
	}
	return nil
}

func TestPersistPlaybackResourceRetriesThenSucceeds(t *testing.T) {
	saver := &failingResourceSaver{failTimes: 2}
	if err := persistPlaybackResource(saver, &model.Resource{ID: "r1"}, "test"); err != nil {
		t.Fatal(err)
	}
	if saver.calls != playbackPersistAttempts {
		t.Fatalf("calls = %d, want %d", saver.calls, playbackPersistAttempts)
	}
}

func TestPersistPlaybackResourceReturnsAfterExhaustedRetries(t *testing.T) {
	saver := &failingResourceSaver{failTimes: 10}
	if err := persistPlaybackResource(saver, &model.Resource{ID: "r1"}, "test"); err == nil {
		t.Fatal("expected persist error")
	}
	if saver.calls != playbackPersistAttempts {
		t.Fatalf("calls = %d, want %d", saver.calls, playbackPersistAttempts)
	}
}

func TestBoxBodiesRejectsExtendedSizeOverflowWithoutPanic(t *testing.T) {
	// Crafted MP4 payload: a valid 8-byte box so pos > 0, followed by an extended-size box
	// claiming 0x7fffffffffffffff bytes (which previously overflowed pos+size into a negative int).
	prefix := make([]byte, 8)
	binary.BigEndian.PutUint32(prefix[0:4], 8)
	copy(prefix[4:8], "free")

	for _, rawSize := range []uint64{
		0x7fffffffffffffff,
		0x8000000000000000,
		0xffffffffffffffff,
		15, // smaller than 16-byte extended header
	} {
		ext := make([]byte, 16)
		binary.BigEndian.PutUint32(ext[0:4], 1)
		copy(ext[4:8], "moov")
		binary.BigEndian.PutUint64(ext[8:16], rawSize)
		payload := append(append([]byte{}, prefix...), ext...)
		if got := boxBodies(payload, "stsd"); len(got) != 0 {
			t.Fatalf("rawSize=0x%x returned %v, want empty", rawSize, got)
		}
		if got := codecFromMoov(payload); got != "" {
			t.Fatalf("codecFromMoov(rawSize=0x%x) = %q, want empty", rawSize, got)
		}
	}

	// Also verify 32-bit oversized box at non-zero offset does not overflow or panic.
	oversized32 := make([]byte, 8)
	binary.BigEndian.PutUint32(oversized32[0:4], 0xffffffff)
	copy(oversized32[4:8], "trak")
	payload32 := append(append([]byte{}, prefix...), oversized32...)
	if got := boxBodies(payload32, "stsd"); len(got) != 0 {
		t.Fatalf("oversized 32-bit box returned %v, want empty", got)
	}
}

func TestRenewPlaybackTranscodeLeaseRejectsExpiredLease(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&model.ResourceObject{}, &model.Resource{}); err != nil {
		t.Fatal(err)
	}
	repo := repository.New(db)

	if err := db.Create(&model.ResourceObject{
		ID:     "obj-1",
		Status: "ready",
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Resource{
		ID:       "res-1",
		UserID:   "user-1",
		ObjectID: "obj-1",
		Kind:     "video",
	}).Error; err != nil {
		t.Fatal(err)
	}

	claimed, err := repo.ClaimPlaybackTranscodeWithLease("res-1", "worker-1:token-1", 5*time.Minute)
	if err != nil || !claimed {
		t.Fatalf("expected initial claim to succeed, got claimed=%v err=%v", claimed, err)
	}

	// Expire the lease in DB without changing owner.
	expiredAt := time.Now().Add(-time.Minute)
	if err := db.Model(&model.ResourceObject{}).Where("id = ?", "obj-1").Update("playback_lease_expires_at", expiredAt).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Resource{}).Where("id = ?", "res-1").Update("playback_lease_expires_at", expiredAt).Error; err != nil {
		t.Fatal(err)
	}

	if err := repo.RenewPlaybackTranscodeLease("res-1", "worker-1:token-1", 10*time.Minute); !errors.Is(err, repository.ErrResourceObjectUnavailable) {
		t.Fatalf("expected ErrResourceObjectUnavailable when renewing expired lease, got %v", err)
	}
	var currentObj model.ResourceObject
	if err := db.First(&currentObj, "id = ?", "obj-1").Error; err != nil {
		t.Fatal(err)
	}
	if currentObj.PlaybackLeaseExpiresAt == nil || !currentObj.PlaybackLeaseExpiresAt.Before(time.Now()) {
		t.Fatalf("expected expired lease not to be extended, got %v", currentObj.PlaybackLeaseExpiresAt)
	}

	// A second worker can now reclaim the expired lease.
	reclaimed, err := repo.ClaimPlaybackTranscodeWithLease("res-1", "worker-2:token-2", 5*time.Minute)
	if err != nil || !reclaimed {
		t.Fatalf("expected second worker to reclaim expired lease, got reclaimed=%v err=%v", reclaimed, err)
	}

	// Processing rows with NULL playback_lease_expires_at can also be reclaimed.
	if err := db.Model(&model.ResourceObject{}).Where("id = ?", "obj-1").Update("playback_lease_expires_at", nil).Error; err != nil {
		t.Fatal(err)
	}
	reclaimedNull, err := repo.ClaimPlaybackTranscodeWithLease("res-1", "worker-3:token-3", 5*time.Minute)
	if err != nil || !reclaimedNull {
		t.Fatalf("expected claim to reclaim NULL lease expiry, got reclaimed=%v err=%v", reclaimedNull, err)
	}
}

func TestCleanupStalePlaybackTempFiles(t *testing.T) {
	dir := t.TempDir()
	oldTmp := filepath.Join(dir, "foo.mp4.tmp.old")
	freshTmp := filepath.Join(dir, "bar.mp4.tmp.new")
	finalFile := filepath.Join(dir, "baz.mp4")

	for _, p := range []string{oldTmp, freshTmp, finalFile} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	twoHoursAgo := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(oldTmp, twoHoursAgo, twoHoursAgo); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(finalFile, twoHoursAgo, twoHoursAgo); err != nil {
		t.Fatal(err)
	}

	cleanupStalePlaybackTempFiles(dir, time.Hour)

	if _, err := os.Stat(oldTmp); !os.IsNotExist(err) {
		t.Fatalf("expected old tmp file %s to be removed, err=%v", oldTmp, err)
	}
	if _, err := os.Stat(freshTmp); err != nil {
		t.Fatalf("expected fresh tmp file %s to remain, err=%v", freshTmp, err)
	}
	if _, err := os.Stat(finalFile); err != nil {
		t.Fatalf("expected final mp4 %s to remain, err=%v", finalFile, err)
	}
}
