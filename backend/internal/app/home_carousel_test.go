package app

import (
	"encoding/json"
	"strings"
	"testing"

	"yingce/backend/internal/database"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

func newHomeCarouselTestService(t *testing.T) (*Service, *model.User) {
	t.Helper()
	db := newSQLiteTestDB(t)
	if err := database.MigrateLinghuaSchema(db); err != nil {
		t.Fatal(err)
	}
	return &Service{repo: repository.New(db)}, &model.User{ID: "admin-hc", Role: model.UserRoleAdmin}
}

func validHomeCarouselSlide(id string) HomeCarouselSlide {
	return HomeCarouselSlide{
		ID:                id,
		Enabled:           true,
		Eyebrow:           "推荐",
		Title:             "主视觉",
		Description:       "简介文案",
		VideoURL:          "/home-banner/demo.mp4",
		PosterURL:         "/home-banner/demo.webp",
		AltText:           "封面图说明",
		DetailEnabled:     true,
		DetailTitle:       "详情标题",
		DetailContent:     json.RawMessage(`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"查看详情","marks":[{"type":"link","attrs":{"href":"https://example.com/guide"}}]}]}]}`),
		DetailButtonLabel: "了解详情",
		ActionLabel:       "开始创作",
		ActionURL:         "/create",
	}
}

func TestIsSafeCarouselURLPolicy(t *testing.T) {
	for _, allowed := range []string{
		"",
		"/create",
		"/linghua/guide?tab=1",
		"https://cdn.example.com/video.mp4",
		"HTTPS://cdn.example.com/poster.webp",
	} {
		if !isSafeCarouselURL(allowed) {
			t.Errorf("isSafeCarouselURL(%q) = false, want true", allowed)
		}
	}
	for _, rejected := range []string{
		"http://example.com/video.mp4",
		"HTTP://example.com/poster.webp",
		"//evil.example/a.png",
		"/foo\\bar",
		"/foo\r\nbar",
		"/foo\tbar",
		"https://user:pass@example.com/a.png",
		"https://:8080/a.png",
		"javascript:alert(1)",
		"data:text/html,hi",
	} {
		if isSafeCarouselURL(rejected) {
			t.Errorf("isSafeCarouselURL(%q) = true, want false", rejected)
		}
	}
}

func TestUpdateAdminHomeCarouselURLAndVideoOnlySlotRules(t *testing.T) {
	svc, admin := newHomeCarouselTestService(t)

	// Valid config saves cleanly.
	slide := validHomeCarouselSlide("s1")
	if _, err := svc.UpdateAdminHomeCarousel(admin, HomeCarouselConfig{
		AutoplayEnabled: true,
		IntervalMS:      6500,
		Slides:          []HomeCarouselSlide{slide},
		RegionRefs:      HomeCarouselRegionRefs{Primary: []string{"s1"}, Banner: []string{"s1"}, Support: []string{"s1"}},
	}); err != nil {
		t.Fatalf("valid carousel rejected: %v", err)
	}

	// Reject http:// URLs on action, video, and poster.
	for _, mutate := range []func(*HomeCarouselSlide){
		func(s *HomeCarouselSlide) { s.ActionURL = "http://example.com/action" },
		func(s *HomeCarouselSlide) { s.VideoURL = "http://example.com/video.mp4" },
		func(s *HomeCarouselSlide) { s.PosterURL = "http://example.com/poster.jpg" },
		func(s *HomeCarouselSlide) { s.ActionURL = "/bad\\path" },
	} {
		bad := validHomeCarouselSlide("s1")
		mutate(&bad)
		if _, err := svc.UpdateAdminHomeCarousel(admin, HomeCarouselConfig{
			IntervalMS: 6500,
			Slides:     []HomeCarouselSlide{bad},
			RegionRefs: HomeCarouselRegionRefs{Primary: []string{"s1"}},
		}); err == nil {
			t.Fatalf("expected invalid URL slide to be rejected: %+v", bad)
		}
	}

	// Video-only slide allowed in Primary, rejected in Banner and Support.
	videoOnly := validHomeCarouselSlide("video-only")
	videoOnly.PosterURL = ""
	if _, err := svc.UpdateAdminHomeCarousel(admin, HomeCarouselConfig{
		IntervalMS: 6500,
		Slides:     []HomeCarouselSlide{videoOnly},
		RegionRefs: HomeCarouselRegionRefs{Primary: []string{"video-only"}},
	}); err != nil {
		t.Fatalf("video-only primary slide rejected: %v", err)
	}
	if _, err := svc.UpdateAdminHomeCarousel(admin, HomeCarouselConfig{
		IntervalMS: 6500,
		Slides:     []HomeCarouselSlide{videoOnly},
		RegionRefs: HomeCarouselRegionRefs{Primary: []string{"video-only"}, Banner: []string{"video-only"}},
	}); err == nil {
		t.Fatal("video-only slide in banner slot should be rejected")
	}
	if _, err := svc.UpdateAdminHomeCarousel(admin, HomeCarouselConfig{
		IntervalMS: 6500,
		Slides:     []HomeCarouselSlide{videoOnly},
		RegionRefs: HomeCarouselRegionRefs{Primary: []string{"video-only"}, Support: []string{"video-only"}},
	}); err == nil {
		t.Fatal("video-only slide in support slot should be rejected")
	}
}

func TestUpdateAdminHomeCarouselFieldLimitsAndDetailContentValidation(t *testing.T) {
	svc, admin := newHomeCarouselTestService(t)
	submit := func(slide HomeCarouselSlide) error {
		_, err := svc.UpdateAdminHomeCarousel(admin, HomeCarouselConfig{
			IntervalMS: 6500,
			Slides:     []HomeCarouselSlide{slide},
			RegionRefs: HomeCarouselRegionRefs{Primary: []string{slide.ID}},
		})
		return err
	}

	// Text field rune caps.
	for _, tc := range []struct {
		name   string
		mutate func(*HomeCarouselSlide)
	}{
		{"title>200", func(s *HomeCarouselSlide) { s.Title = strings.Repeat("标", 201) }},
		{"description>1000", func(s *HomeCarouselSlide) { s.Description = strings.Repeat("描", 1001) }},
		{"altText>200", func(s *HomeCarouselSlide) { s.AltText = strings.Repeat("图", 201) }},
		{"detailTitle>200", func(s *HomeCarouselSlide) { s.DetailTitle = strings.Repeat("详", 201) }},
		{"detailButtonLabel>80", func(s *HomeCarouselSlide) { s.DetailButtonLabel = strings.Repeat("按", 81) }},
		{"actionLabel>80", func(s *HomeCarouselSlide) { s.ActionLabel = strings.Repeat("创", 81) }},
	} {
		s := validHomeCarouselSlide("s1")
		tc.mutate(&s)
		if err := submit(s); err == nil {
			t.Errorf("%s should be rejected", tc.name)
		}
	}

	// DetailContent validation.
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"array", `[]`},
		{"wrong root type", `{"type":"paragraph","content":[]}`},
		{"http link", `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"go","marks":[{"type":"link","attrs":{"href":"http://example.com"}}]}]}]}`},
		{"javascript link", `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"go","marks":[{"type":"link","attrs":{"href":"javascript:alert(1)"}}]}]}]}`},
		{"backslash relative link", `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"go","marks":[{"type":"link","attrs":{"href":"/a\\b"}}]}]}]}`},
		{"empty link href", `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"go","marks":[{"type":"link","attrs":{"href":""}}]}]}]}`},
		{"text > 4000 runes", `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"` + strings.Repeat("字", 4001) + `"}]}]}`},
		{"raw > 64KiB", `{"type":"doc","pad":"` + strings.Repeat("a", (64<<10)+10) + `","content":[]}`},
	} {
		s := validHomeCarouselSlide("s1")
		s.DetailContent = json.RawMessage(tc.raw)
		if err := submit(s); err == nil {
			t.Errorf("DetailContent %s should be rejected", tc.name)
		}
	}

	// Deep nesting (> 20 levels) rejected.
	deep := map[string]any{"type": "text", "text": "leaf"}
	for i := 0; i < 21; i++ {
		deep = map[string]any{"type": "blockquote", "content": []any{deep}}
	}
	deepRoot := map[string]any{"type": "doc", "content": []any{deep}}
	deepBytes, _ := json.Marshal(deepRoot)
	sDeep := validHomeCarouselSlide("s1")
	sDeep.DetailContent = deepBytes
	if err := submit(sDeep); err == nil {
		t.Fatal("DetailContent deeper than 20 levels should be rejected")
	}

	// Empty and null DetailContent accepted.
	for _, raw := range []json.RawMessage{nil, json.RawMessage(`null`)} {
		sEmpty := validHomeCarouselSlide("s1")
		sEmpty.DetailContent = raw
		if err := submit(sEmpty); err != nil {
			t.Fatalf("empty/null DetailContent rejected: %v", err)
		}
	}
}

func TestCloneHomeCarouselConfigDeepCopiesDetailContent(t *testing.T) {
	orig := HomeCarouselConfig{
		Slides:     []HomeCarouselSlide{validHomeCarouselSlide("s1")},
		RegionRefs: HomeCarouselRegionRefs{Primary: []string{"s1"}},
	}
	cloned := cloneHomeCarouselConfig(orig)
	cloned.Slides[0].DetailContent[0] = 'X'
	if orig.Slides[0].DetailContent[0] == 'X' {
		t.Fatal("cloneHomeCarouselConfig did not deep-copy Slide.DetailContent")
	}
}

func TestHomeCarouselNormalizesLegacyJPGStaticPostersToWebP(t *testing.T) {
	svc, admin := newHomeCarouselTestService(t)

	// Default config uses .webp for canvas-basics cover.
	def, err := svc.PublicHomeCarousel()
	if err != nil {
		t.Fatalf("PublicHomeCarousel default failed: %v", err)
	}
	for _, slide := range def.Slides {
		if strings.HasSuffix(slide.PosterURL, ".jpg") {
			t.Fatalf("default slide %s still points to legacy .jpg: %s", slide.ID, slide.PosterURL)
		}
	}

	// Legacy .jpg paths persisted directly in DB are normalized when read.
	legacySlide := validHomeCarouselSlide("legacy")
	legacySlide.PosterURL = "/short-drama-styles/cyberpunk-neon.jpg"
	tutorialSlide := validHomeCarouselSlide("canvas-basics")
	tutorialSlide.PosterURL = "/tutorials/canvas-basics/cover.jpg"
	externalSlide := validHomeCarouselSlide("ext")
	externalSlide.PosterURL = "https://cdn.example.com/custom.jpg"
	raw, err := json.Marshal(HomeCarouselConfig{
		AutoplayEnabled: true,
		IntervalMS:      6500,
		Slides:          []HomeCarouselSlide{legacySlide, tutorialSlide, externalSlide},
		RegionRefs:      HomeCarouselRegionRefs{Primary: []string{"legacy"}, Banner: []string{"canvas-basics"}, Support: []string{"ext"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.repo.SaveHomeCarouselSetting(&model.HomeCarouselSetting{ID: "home", ConfigJSON: string(raw), UpdatedBy: admin.ID}); err != nil {
		t.Fatal(err)
	}
	svc.invalidateHomeCarouselConfigCache()

	loaded, err := svc.PublicHomeCarousel()
	if err != nil {
		t.Fatalf("PublicHomeCarousel legacy load failed: %v", err)
	}
	gotByID := map[string]string{}
	for _, s := range loaded.Slides {
		gotByID[s.ID] = s.PosterURL
	}
	if gotByID["legacy"] != "/short-drama-styles/cyberpunk-neon.webp" {
		t.Fatalf("legacy posterUrl = %q, want .webp", gotByID["legacy"])
	}
	if gotByID["canvas-basics"] != "/tutorials/canvas-basics/cover.webp" {
		t.Fatalf("canvas-basics posterUrl = %q, want .webp", gotByID["canvas-basics"])
	}
	if gotByID["ext"] != "https://cdn.example.com/custom.jpg" {
		t.Fatalf("external posterUrl = %q, want unchanged", gotByID["ext"])
	}
}
