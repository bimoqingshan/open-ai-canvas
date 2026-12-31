package handler

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"yingce/backend/internal/model"
)

func TestDramaCastSpreadsheetRoute(t *testing.T) {
	router, svc, db, _ := newDiscoverHandlerTestRouter(t)
	registerDramaRoutes(router.Group("/api"), svc)
	for _, row := range []any{
		&model.User{ID: "owner", Username: "owner", Role: model.UserRoleUser, Status: model.UserStatusActive},
		&model.Project{ID: "target", UserID: "owner", Name: "短剧", Type: "short-drama"},
		&model.DramaProduction{ProjectID: "target", UserID: "owner", Status: model.DramaStatusDraft},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	cookie := testSessionCookie(t, db, "owner")
	var file bytes.Buffer
	archive := zip.NewWriter(&file)
	for name, xml := range map[string]string{
		"xl/workbook.xml":            `<workbook><sheets><sheet name="道具" id="sheet"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="sheet" Target="worksheets/sheet1.xml"/></Relationships>`,
		"xl/worksheets/sheet1.xml": `<worksheet><sheetData>
			<row r="1"><c r="A1"><v>名称</v></c><c r="B1"><v>类型</v></c><c r="C1"><v>形态</v></c><c r="D1"><v>图片</v></c></row>
			<row r="2"><c r="A2"><v>折扇</v></c><c r="B2"><v>道具</v></c><c r="C2"><v>竹骨白扇</v></c><c r="D2"><f>_xlfn.DISPIMG("fan",1)</f></c></row>
		</sheetData></worksheet>`,
		"xl/cellimages.xml":            `<cellImages><cellImage><pic><nvPicPr><cNvPr name="fan"/></nvPicPr><blipFill><blip embed="ref"/></blipFill></pic></cellImage></cellImages>`,
		"xl/_rels/cellimages.xml.rels": `<Relationships><Relationship Id="ref" Target="media/fan.png"/></Relationships>`,
	} {
		w, err := archive.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(xml)); err != nil {
			t.Fatal(err)
		}
	}
	picture, err := archive.Create("xl/media/fan.png")
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(picture, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		auth     bool
		preview  string
		status   int
		imported int
	}{
		{false, "true", http.StatusUnauthorized, 0},
		{true, "invalid", http.StatusBadRequest, 0},
		{true, "true", http.StatusOK, 0},
		{true, "false", http.StatusOK, 1},
	} {
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		if err := form.WriteField("dryRun", tc.preview); err != nil {
			t.Fatal(err)
		}
		part, err := form.CreateFormFile("file", "道具.xlsx")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(file.Bytes()); err != nil {
			t.Fatal(err)
		}
		if err := form.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/dramas/target/cast/spreadsheet-import", &body)
		req.Header.Set("Content-Type", form.FormDataContentType())
		if tc.auth {
			req.AddCookie(cookie)
		}
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != tc.status {
			t.Fatalf("expected %d, got %d: %s", tc.status, res.Code, res.Body)
		}
		if tc.status != http.StatusOK {
			continue
		}
		var response struct {
			Code int
			Data struct{ ValidRows, Imported int }
		}
		if err := json.Unmarshal(res.Body.Bytes(), &response); err != nil || response.Code != 0 || response.Data.ValidRows != 1 || response.Data.Imported != tc.imported {
			t.Fatalf("unexpected import response %s (%v)", res.Body, err)
		}
	}
}
