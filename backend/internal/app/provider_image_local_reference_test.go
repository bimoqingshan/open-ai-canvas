package app

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"yingce/backend/internal/model"
	"yingce/backend/internal/protocol"
)

func TestOpenAIImageLocalReferencesWithoutPublicURL(t *testing.T) {
	service, _, imageBytes := cloudAgentVisionFixture(t)
	t.Setenv("CANVAS_PUBLIC_BASE_URL", "")
	input := canvasGenerationInput{
		Mode: "image", Prompt: "Keep the character consistent with @图片1",
		Config:          providerConfig{InterfaceType: string(model.ChannelInterfaceOpenAIImage), Model: "test-image"},
		ReferenceImages: []providerMedia{{ID: "character", StorageKey: "resource:ref-one"}},
	}
	ctx := ensureOfficialProtocolAdapter(context.Background(), input.Config.InterfaceType)
	policy := providerMediaHydrationPolicyFor(ctx, input)
	if policy.requireURL {
		t.Fatal("local OpenAI image references must not require a public URL")
	}
	if err := service.hydrateGenerationMedia("user", &input, policy); err != nil {
		t.Fatal(err)
	}
	want := "data:image/png;base64," + base64.StdEncoding.EncodeToString(imageBytes)
	if input.ReferenceImages[0].DataURL != want || input.ReferenceImages[0].URL != "" {
		t.Fatal("reference did not hydrate from the authorized local resource")
	}
	adapter, ok := declarativeProtocolAdapterForContext(ctx, input.Config.InterfaceType)
	if !ok {
		t.Fatal("OpenAI image adapter is missing")
	}
	request, err := adapter.BuildCreate(ctx, protocol.RequestContext{Request: protocolRequestFromInput(input)})
	if err != nil {
		t.Fatal(err)
	}
	if request.Path != "/v1/images/edits" || request.ContentType != "multipart/form-data" || len(request.Files) != 1 || request.Files[0].Name != "image" || request.Files[0].Reference.DataURL != want {
		t.Fatal("image edit request did not retain inline image bytes as a multipart file")
	}
	foreign := canvasGenerationInput{ReferenceImages: []providerMedia{{StorageKey: "resource:ref-one"}}}
	if err := service.hydrateGenerationMedia("other-user", &foreign, policy); err == nil {
		t.Fatal("another user's reference resource was accepted")
	}
}

func TestMultipartInputMediaDoesNotResolveRelativeOrForwardProviderAuth(t *testing.T) {
	allowLoopbackProviderTest(t)
	var sawAuthHeader string
	var sawCustomHeader string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuthHeader = r.Header.Get("Authorization")
		sawCustomHeader = r.Header.Get("X-Channel-Secret")
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("png-bytes"))
	}))
	defer srv.Close()

	config := providerConfig{
		BaseURL: srv.URL,
		APIKey:  "sk-system-secret",
		Headers: []OutboundHeader{{Name: "X-Channel-Secret", Value: "top-secret"}},
	}
	spec := protocol.RequestSpec{
		ContentType: "multipart/form-data",
		Files: []protocol.RequestFilePart{
			{
				Name:      "image",
				Filename:  "ref.png",
				Reference: protocol.MediaReference{URL: "/v1/internal-admin"},
			},
		},
	}
	if _, _, err := protocolRequestBody(context.Background(), config, spec); err == nil {
		t.Fatal("expected relative reference URL in multipart upload to be rejected")
	}

	spec.Files[0].Reference.URL = srv.URL + "/public.png"
	ctx := context.WithValue(context.Background(), providerAnalyticsKey{}, providerAnalyticsContext{
		ChannelID: "ch-sys",
		ProxyURL:  "http://127.0.0.1:9",
	})
	ctx = context.WithValue(ctx, providerProxyURLKey{}, "http://127.0.0.1:9")
	bodyReader, contentType, err := protocolRequestBody(ctx, config, spec)
	if err != nil {
		t.Fatalf("protocolRequestBody() error = %v", err)
	}
	body, err := io.ReadAll(bodyReader)
	if err != nil {
		t.Fatalf("io.ReadAll() error = %v", err)
	}
	if !strings.Contains(contentType, "multipart/form-data") || !strings.Contains(string(body), "png-bytes") {
		t.Fatalf("unexpected multipart output: contentType=%q body=%q", contentType, string(body))
	}
	if sawAuthHeader != "" || sawCustomHeader != "" {
		t.Fatalf("provider credentials leaked on user input media fetch: auth=%q custom=%q", sawAuthHeader, sawCustomHeader)
	}
}
