package app

import (
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"errors"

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
