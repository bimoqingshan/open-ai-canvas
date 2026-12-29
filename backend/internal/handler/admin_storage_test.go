package handler

import (
	"encoding/json"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"yingce/backend/internal/assets"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
	"yingce/backend/internal/service"
)

func TestAdminResourceLocalDownload(t *testing.T) {
	router, db, cookie := profileHandlerFixture(t)
	dir := t.TempDir()
	svc := service.New(repository.New(db), dir)
	t.Cleanup(func() { _ = svc.Close() })
	RegisterAdminStorageRoutes(router.Group("/api"), svc)
	const body = "video bytes"
	const name = "镜头 01.mp4"
	resource := model.Resource{ID: "asset", UserID: "another-user", Status: model.ResourceStatusReady, Provider: "local", Kind: "video", MimeType: "video/mp4", ObjectKey: "video/" + name, Size: int64(len(body))}
	if err := db.Create(&resource).Error; err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "resources", filepath.FromSlash(resource.ObjectKey))
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	const fileURL = "/api/admin/resources/asset/file"
	const downloadURL = fileURL + "?download=1"
	const accessURL = downloadURL + "&access=1"
	for _, target := range []string{downloadURL, accessURL} {
		if got := profileRequest(router, http.MethodGet, target, "", ""); got.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous status = %d", got.Code)
		}
		if got := profileRequest(router, http.MethodGet, target, "", cookie); got.Code != http.StatusForbidden {
			t.Fatalf("member status = %d", got.Code)
		}
	}
	if err := db.Model(&model.User{}).Where("id = ?", "profile-user").Update("role", model.UserRoleAdmin).Error; err != nil {
		t.Fatal(err)
	}
	description := profileRequest(router, http.MethodGet, accessURL, "", cookie)
	var result struct {
		Data struct {
			Access assets.ResourceAccess
		}
	}
	if err := json.Unmarshal(description.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if description.Code != http.StatusOK || result.Data.Access.Delivery != assets.DeliveryLocal {
		t.Fatalf("description status = %d, delivery = %q", description.Code, result.Data.Access.Delivery)
	}
	download := profileRequest(router, http.MethodGet, downloadURL, "", cookie)
	if download.Code != http.StatusOK || download.Body.String() != body {
		t.Fatalf("download status = %d, body = %q", download.Code, download.Body.String())
	}
	disposition, params, err := mime.ParseMediaType(download.Header().Get("Content-Disposition"))
	if err != nil || disposition != "attachment" || params["filename"] != name {
		t.Fatalf("download Content-Disposition = %q", download.Header().Get("Content-Disposition"))
	}
	preview := profileRequest(router, http.MethodGet, fileURL, "", cookie)
	if preview.Code != http.StatusOK || preview.Body.String() != body || preview.Header().Get("Content-Disposition") != "" {
		t.Fatalf("preview status = %d, body = %q, Content-Disposition = %q", preview.Code, preview.Body.String(), preview.Header().Get("Content-Disposition"))
	}
}

func TestAdminS3MigrationRoutes(t *testing.T) {
	router, db, cookie := profileHandlerFixture(t)
	svc := service.New(repository.New(db), t.TempDir())
	t.Cleanup(func() { _ = svc.Close() })
	RegisterAdminStorageRoutes(router.Group("/api"), svc)
	const prefix = "/api/admin/storage/s3-migration/"
	for path, method := range map[string]string{"candidates": http.MethodGet, "verify": http.MethodPost, "switch": http.MethodPost} {
		if got := profileRequest(router, method, prefix+path, "{}", ""); got.Code != http.StatusUnauthorized {
			t.Fatalf("%s anonymous status = %d", path, got.Code)
		}
		if got := profileRequest(router, method, prefix+path, "{}", cookie); got.Code != http.StatusForbidden {
			t.Fatalf("%s member status = %d", path, got.Code)
		}
	}
	if err := db.Model(&model.User{}).Where("id = ?", "profile-user").Update("role", model.UserRoleAdmin).Error; err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"verify", "switch"} {
		if got := profileRequest(router, http.MethodPost, prefix+path, `{"bucket":"other"}`, cookie); got.Code != http.StatusBadRequest {
			t.Fatalf("%s with unexpected field status = %d", path, got.Code)
		}
	}
}
