package app

import (
	"archive/zip"
	"bytes"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	"yingce/backend/internal/model"

	"gorm.io/gorm"
)

func buildMinimalDramaSpreadsheet(t *testing.T, invalidScene bool) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	img.Set(0, 0, color.RGBA{R: 200, G: 80, B: 60, A: 255})
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	entries := map[string][]byte{
		"xl/workbook.xml":            []byte(`<?xml version="1.0"?><workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="角色资产" sheetId="1" r:id="rId1"/></sheets></workbook>`),
		"xl/_rels/workbook.xml.rels": []byte(`<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/></Relationships>`),
		"xl/worksheets/sheet1.xml": []byte(`<?xml version="1.0"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheetData>
			<row r="1"><c r="A1" t="inlineStr"><is><t>名称</t></is></c><c r="B1" t="inlineStr"><is><t>类型</t></is></c><c r="C1" t="inlineStr"><is><t>形态</t></is></c><c r="D1" t="inlineStr"><is><t>别名</t></is></c><c r="E1" t="inlineStr"><is><t>图片</t></is></c></row>
			<row r="2"><c r="A2" t="inlineStr"><is><t>阿宁</t></is></c><c r="B2" t="inlineStr"><is><t>角色</t></is></c><c r="C2" t="inlineStr"><is><t>风衣侦探</t></is></c><c r="D2" t="inlineStr"><is><t>宁姐</t></is></c><c r="E2"/></row>
			<row r="3"><c r="A3" t="inlineStr"><is><t>雨巷酒馆</t></is></c><c r="B3" t="inlineStr"><is><t>场景</t></is></c><c r="C3" t="inlineStr"><is><t>昏黄霓虹招牌</t></is></c><c r="D3" t="inlineStr"><is><t></t></is></c><c r="E3"/></row>
		</sheetData><drawing r:id="rIdDraw"/></worksheet>`),
		"xl/worksheets/_rels/sheet1.xml.rels": []byte(`<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rIdDraw" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/drawing" Target="../drawings/drawing1.xml"/></Relationships>`),
		"xl/drawings/drawing1.xml": []byte(`<?xml version="1.0"?><xdr:wsDr xmlns:xdr="http://schemas.openxmlformats.org/drawingml/2006/spreadsheetDrawing" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
			<xdr:twoCellAnchor><xdr:from><xdr:col>4</xdr:col><xdr:row>1</xdr:row></xdr:from><xdr:pic><xdr:blipFill><a:blip r:embed="rIdImg1"/></xdr:blipFill></xdr:pic></xdr:twoCellAnchor>
			<xdr:twoCellAnchor><xdr:from><xdr:col>4</xdr:col><xdr:row>2</xdr:row></xdr:from><xdr:pic><xdr:blipFill><a:blip r:embed="rIdImg2"/></xdr:blipFill></xdr:pic></xdr:twoCellAnchor>
		</xdr:wsDr>`),
		"xl/drawings/_rels/drawing1.xml.rels": []byte(`<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
			<Relationship Id="rIdImg1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/image" Target="../media/aning.png"/>
			<Relationship Id="rIdImg2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/image" Target="../media/alley.png"/>
		</Relationships>`),
		"xl/media/aning.png": pngBuf.Bytes(),
		"xl/media/alley.png": pngBuf.Bytes(),
	}
	if invalidScene {
		entries["xl/media/alley.png"] = []byte("not an image")
	}
	for name, data := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return zipBuf.Bytes()
}

func newSpreadsheetImportProject(t *testing.T) (*Service, *gorm.DB, string) {
	t.Helper()
	// 回滚会走完整的资源引用扫描，包括灵画侧的官方素材和社区表。
	svc, db, _ := newResourceDeletionTestService(t)
	const projectID = "drama-sheet"
	for _, row := range []any{
		&model.User{ID: "usr-drama", Username: "drama", Email: "drama@example.invalid", Role: model.UserRoleUser, Status: model.UserStatusActive},
		&model.Project{ID: projectID, UserID: "usr-drama", Name: "短剧表格测试", Type: "short-drama"},
		&model.DramaProduction{ProjectID: projectID, UserID: "usr-drama", Status: model.DramaStatusDraft},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	return svc, db, projectID
}

func TestImportDramaCastSpreadsheetPreviewImportAndOwnership(t *testing.T) {
	svc, db, projectID := newSpreadsheetImportProject(t)
	const ownerID = "usr-drama"
	const otherID = "usr-sheet-other"
	raw := buildMinimalDramaSpreadsheet(t, false)

	for _, dryRun := range []bool{false, true} {
		if _, err := svc.ImportDramaCastSpreadsheet(t.Context(), otherID, projectID, bytes.NewReader(raw), int64(len(raw)), DramaSpreadsheetImportOptions{DryRun: dryRun}); err == nil {
			t.Fatal("expected non-owner import to fail")
		}
	}

	preview, err := svc.ImportDramaCastSpreadsheet(t.Context(), ownerID, projectID, bytes.NewReader(raw), int64(len(raw)), DramaSpreadsheetImportOptions{DryRun: true})
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if preview.TotalRows != 2 || preview.ValidRows != 2 || preview.ErrorRows != 0 || preview.Imported != 0 {
		t.Fatalf("preview = %+v", preview)
	}
	casts, err := svc.repo.DramaCasts(projectID)
	if err != nil || len(casts) != 0 {
		t.Fatalf("dry-run should not write casts, got %d (%v)", len(casts), err)
	}
	var count int64
	if err := db.Model(&model.Resource{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("dry-run wrote %d resources (%v)", count, err)
	}

	imported, err := svc.ImportDramaCastSpreadsheet(t.Context(), ownerID, projectID, bytes.NewReader(raw), int64(len(raw)), DramaSpreadsheetImportOptions{})
	if err != nil {
		t.Fatalf("import failed: %v", err)
	}
	if imported.Imported != 2 || imported.Updated != 0 || imported.Skipped != 0 {
		t.Fatalf("imported = %+v", imported)
	}
	casts, err = svc.repo.DramaCasts(projectID)
	if err != nil || len(casts) != 2 {
		t.Fatalf("casts after import = %d (%v)", len(casts), err)
	}
	for _, c := range casts {
		if c.ImageResourceID == "" || c.ImageStatus != model.DramaMediaReady || !c.Locked {
			t.Fatalf("expected locked ready image on imported cast, got %+v", c)
		}
	}

	sceneID := imported.Rows[1].CastID
	previous, err := svc.repo.DramaCast(projectID, sceneID)
	if err != nil {
		t.Fatal(err)
	}
	// 旧版作品可能只有当前参考图，没有任何版本记录。
	if err := db.Where("owner_id = ?", sceneID).Delete(&model.DramaTake{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.repo.UpdateDramaCastFields(sceneID, map[string]any{"aliases_json": `["老店"]`, "appearance": "原形态"}); err != nil {
		t.Fatal(err)
	}
	skipped, err := svc.ImportDramaCastSpreadsheet(t.Context(), ownerID, projectID, bytes.NewReader(raw), int64(len(raw)), DramaSpreadsheetImportOptions{})
	if err != nil || skipped.Skipped != 2 || skipped.Imported != 0 {
		t.Fatalf("re-import skip = %+v err=%v", skipped, err)
	}
	if err := db.Model(&model.Resource{}).Count(&count).Error; err != nil || count != 2 {
		t.Fatalf("skip should leave 2 resources, got %d (%v)", count, err)
	}
	replaced, err := svc.ImportDramaCastSpreadsheet(t.Context(), ownerID, projectID, bytes.NewReader(raw), int64(len(raw)), DramaSpreadsheetImportOptions{ReplaceExisting: true})
	if err != nil || replaced.Updated != 2 || replaced.Imported != 0 {
		t.Fatalf("re-import replace = %+v err=%v", replaced, err)
	}
	scene, err := svc.repo.DramaCast(projectID, sceneID)
	if err != nil || scene.AliasesJSON != `["老店"]` || scene.Appearance != "昏黄霓虹招牌" || scene.ImageVersion != 2 {
		t.Fatalf("scene after replacement = %+v, err=%v", scene, err)
	}
	takes, err := svc.repo.DramaTakes(projectID, sceneID, "cast", 10)
	if err != nil || len(takes) != 2 || takes[0].ResourceID != scene.ImageResourceID || takes[1].ResourceID != previous.ImageResourceID {
		t.Fatalf("versions after replacement = %+v, err=%v", takes, err)
	}
}

func TestImportDramaCastSpreadsheetInvalidRowsAndBusyTarget(t *testing.T) {
	svc, db, project := newSpreadsheetImportProject(t)
	raw := buildMinimalDramaSpreadsheet(t, true)
	for _, dryRun := range []bool{true, false} {
		result, err := svc.ImportDramaCastSpreadsheet(t.Context(), "usr-drama", project, bytes.NewReader(raw), int64(len(raw)), DramaSpreadsheetImportOptions{DryRun: dryRun})
		if err != nil || result.ValidRows != 1 || result.ErrorRows != 1 || result.Rows[1].Row != 3 || result.Rows[1].Action != "error" || len(result.Rows[1].Errors) == 0 {
			t.Fatalf("invalid image not reported: %+v (%v)", result, err)
		}
	}
	casts, err := svc.repo.DramaCasts(project)
	if err != nil || len(casts) != 1 || casts[0].Name != "阿宁" {
		t.Fatalf("expected only the valid row to be imported: %+v (%v)", casts, err)
	}
	if err := db.Create(&model.DramaJob{ID: "busy", ProjectID: project, CastID: casts[0].ID, Kind: model.DramaJobCastImage, Status: model.DramaJobRunning}).Error; err != nil {
		t.Fatal(err)
	}
	raw = buildMinimalDramaSpreadsheet(t, false)
	if _, err := svc.ImportDramaCastSpreadsheet(t.Context(), "usr-drama", project, bytes.NewReader(raw), int64(len(raw)), DramaSpreadsheetImportOptions{ReplaceExisting: true}); err == nil || !strings.Contains(err.Error(), "正在生成") {
		t.Fatalf("expected a busy cast conflict: %v", err)
	}
	var count int64
	if err := db.Model(&model.Resource{}).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("busy target should retain only the original resource, got %d (%v)", count, err)
	}
}

func TestImportDramaCastSpreadsheetRollsBackBatchOnVersionFailure(t *testing.T) {
	svc, db, project := newSpreadsheetImportProject(t)
	if err := db.Exec(`CREATE TRIGGER reject_second_take BEFORE INSERT ON drama_takes WHEN (SELECT COUNT(*) FROM drama_takes) = 1 BEGIN SELECT RAISE(ABORT, 'second take failed'); END;`).Error; err != nil {
		t.Fatal(err)
	}
	raw := buildMinimalDramaSpreadsheet(t, false)
	if _, err := svc.ImportDramaCastSpreadsheet(t.Context(), "usr-drama", project, bytes.NewReader(raw), int64(len(raw)), DramaSpreadsheetImportOptions{}); err == nil || !strings.Contains(err.Error(), "second take failed") {
		t.Fatalf("missing injected database failure: %v", err)
	}
	for _, table := range []any{&model.DramaCast{}, &model.DramaTake{}, &model.Resource{}} {
		var count int64
		if err := db.Model(table).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("rollback left %d %T rows (%v)", count, table, err)
		}
	}
}
