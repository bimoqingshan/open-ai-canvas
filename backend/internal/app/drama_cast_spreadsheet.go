package app

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	"yingce/backend/internal/assettable"
	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"

	"gorm.io/gorm"
)

const DramaSpreadsheetMaxBytes = 50 << 20

type DramaSpreadsheetImportOptions struct {
	DryRun          bool `json:"dryRun"`
	ReplaceExisting bool `json:"replaceExisting"`
}

type DramaSpreadsheetImportRow struct {
	Key       string   `json:"key"`
	Sheet     string   `json:"sheet"`
	Row       int      `json:"row"`
	Name      string   `json:"name"`
	Kind      string   `json:"kind"`
	State     string   `json:"state"`
	Aliases   []string `json:"aliases,omitempty"`
	ImageName string   `json:"imageName,omitempty"`
	Action    string   `json:"action"` // create | update | skip | error
	CastID    string   `json:"castId,omitempty"`
	Errors    []string `json:"errors,omitempty"`
}

type DramaSpreadsheetImportResult struct {
	DryRun    bool                        `json:"dryRun"`
	TotalRows int                         `json:"totalRows"`
	ValidRows int                         `json:"validRows"`
	ErrorRows int                         `json:"errorRows"`
	Imported  int                         `json:"imported"`
	Updated   int                         `json:"updated"`
	Skipped   int                         `json:"skipped"`
	Rows      []DramaSpreadsheetImportRow `json:"rows"`
}

// 图片需经过正常的上传、配额和对象存储流程。先上传再取得调度租约，避免在数据库事务内等待存储服务。
func (s *Service) ImportDramaCastSpreadsheet(ctx context.Context, userID, projectID string, reader io.ReaderAt, size int64, opts DramaSpreadsheetImportOptions) (DramaSpreadsheetImportResult, error) {
	var empty DramaSpreadsheetImportResult
	project, production, err := s.dramaForUser(userID, projectID)
	if err != nil {
		return empty, err
	}
	if production.UserID != userID {
		return empty, dramaLookupError(gorm.ErrRecordNotFound)
	}
	if size <= 0 || size > DramaSpreadsheetMaxBytes {
		return empty, BadAuthRequest("资产表格大小须在 1 字节至 50 MB 之间")
	}
	archive, err := zip.NewReader(reader, size)
	if err != nil {
		return empty, BadAuthRequest("无法读取 .xlsx 文件，请确认是标准 Excel 表格")
	}
	workbook, err := assettable.Parse(archive)
	if err != nil {
		return empty, BadAuthRequest(err.Error())
	}
	casts, err := s.repo.DramaCasts(project.ID)
	if err != nil {
		return empty, err
	}
	result := planDramaSpreadsheet(workbook.Rows, casts, opts)
	if opts.DryRun || result.ValidRows == result.Skipped {
		return result, nil
	}

	var uploads []model.Resource
	images := make(map[int]string)
	for i, row := range result.Rows {
		if row.Action != "create" && row.Action != "update" {
			continue
		}
		var resource *model.Resource
		resource, err = s.uploadDramaSpreadsheetImage(ctx, userID, workbook.Rows[i].Image)
		if err != nil {
			break
		}
		images[i] = resource.ID
		uploads = append(uploads, *resource)
	}
	if err == nil {
		err = s.applyDramaSpreadsheet(ctx, userID, project.ID, casts, images, &result)
	}
	if err != nil {
		if len(uploads) > 0 {
			if cleanupErr := s.cleanupDetachedUserResources(userID, uploads); cleanupErr != nil {
				err = errors.Join(err, fmt.Errorf("清理未采用的表格图片失败：%w", cleanupErr))
			}
		}
		return empty, dramaLookupError(err)
	}
	return result, nil
}

func (s *Service) uploadDramaSpreadsheetImage(ctx context.Context, userID string, image *zip.File) (*model.Resource, error) {
	r, err := image.Open()
	if err != nil {
		return nil, BadAuthRequest("无法打开表格中的图片")
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, assettable.MaxImageBytes+1))
	if err != nil || len(data) > assettable.MaxImageBytes {
		return nil, BadAuthRequest("表格中的图片损坏或超过 20 MB")
	}
	return s.uploadResourceFileWithPurposeContext(ctx, userID, "", "", path.Base(image.Name), int64(len(data)), "image", 0, 0, 0, bytes.NewReader(data))
}

func dramaSpreadsheetKey(kind, name string) string {
	return kind + "::" + strings.ToLower(strings.TrimSpace(name))
}

func indexSpreadsheetCasts(casts []model.DramaCast) map[string][]*model.DramaCast {
	index := make(map[string][]*model.DramaCast)
	for i := range casts {
		cast := &casts[i]
		if cast.ParentID == "" {
			key := dramaSpreadsheetKey(cast.Kind, cast.Name)
			index[key] = append(index[key], cast)
		}
	}
	return index
}

func planDramaSpreadsheet(rows []assettable.Row, casts []model.DramaCast, opts DramaSpreadsheetImportOptions) DramaSpreadsheetImportResult {
	index := indexSpreadsheetCasts(casts)
	result := DramaSpreadsheetImportResult{DryRun: opts.DryRun, TotalRows: len(rows), Rows: make([]DramaSpreadsheetImportRow, 0, len(rows))}
	seen := make(map[string]bool)
	for _, row := range rows {
		item := DramaSpreadsheetImportRow{
			Key: row.Key, Sheet: row.Sheet, Row: row.Row, Name: row.Name, Kind: row.Category,
			State: row.State, Aliases: row.Aliases, Errors: row.Errors,
		}
		if row.Image != nil {
			item.ImageName = path.Base(row.Image.Name)
		}
		key := dramaSpreadsheetKey(item.Kind, item.Name)
		matches := index[key]
		if seen[key] {
			item.Errors = append(item.Errors, "表格内存在重复的同名同类型设定")
		}
		if len(matches) > 1 && opts.ReplaceExisting {
			item.Errors = append(item.Errors, "作品内有多个同名同类型设定，无法确定要更新哪一项")
		}
		switch {
		case len(item.Errors) > 0:
			item.Action = "error"
			result.ErrorRows++
		case len(matches) == 0:
			item.Action = "create"
		case !opts.ReplaceExisting:
			item.Action = "skip"
			result.Skipped++
		default:
			item.Action = "update"
			item.CastID = matches[0].ID
		}
		if item.Action != "error" {
			seen[key] = true
			result.ValidRows++
		}
		result.Rows = append(result.Rows, item)
	}
	return result
}

func (s *Service) applyDramaSpreadsheet(ctx context.Context, userID, projectID string, before []model.DramaCast, images map[int]string, result *DramaSpreadsheetImportResult) error {
	release, err := s.lockDramaSchedule(projectID)
	if err != nil {
		return err
	}
	defer release()
	return s.repo.WithContext(ctx).Transaction(func(repo *repository.Repository) error {
		if err := repo.LockDramaCastImportTarget(userID, projectID); err != nil {
			return err
		}
		production, err := repo.DramaProduction(projectID)
		if err != nil {
			return err
		}
		if production.UserID != userID {
			return gorm.ErrRecordNotFound
		}
		casts, err := repo.DramaCastsForUpdate(projectID)
		if err != nil {
			return err
		}
		jobs, err := repo.DramaJobsByStatus(projectID, model.DramaJobQueued, model.DramaJobRunning)
		if err != nil {
			return err
		}
		busy := make(map[string]bool)
		for _, job := range jobs {
			if job.Kind == model.DramaJobCastImage {
				busy[job.CastID] = true
			}
		}
		position := 0
		for _, cast := range casts {
			if cast.ParentID == "" {
				position = max(position, cast.Position+1)
			}
		}
		original, current := indexSpreadsheetCasts(before), indexSpreadsheetCasts(casts)
		for i := range result.Rows {
			imageID, ok := images[i]
			if !ok {
				continue
			}
			row := &result.Rows[i]
			key := dramaSpreadsheetKey(row.Kind, row.Name)
			matches := current[key]
			// 上传期间允许其他操作编辑设定，但不能按过时的匹配结果覆盖它。
			if len(matches) != len(original[key]) || (len(matches) == 1 && (matches[0].ID != row.CastID || !matches[0].UpdatedAt.Equal(original[key][0].UpdatedAt))) {
				return dramaCastImportConflict("上传期间目标设定已改变，请重新选择表格预览")
			}
			var target *model.DramaCast
			if len(matches) == 1 {
				target = matches[0]
				if busy[target.ID] || target.ImageStatus == model.DramaMediaQueued || target.ImageStatus == model.DramaMediaRunning {
					return dramaCastImportConflict("目标设定正在生成，请完成后再导入")
				}
			}
			if err := writeDramaSpreadsheetRow(repo, userID, projectID, imageID, position, target, row); err != nil {
				return err
			}
			if target == nil {
				position++
				result.Imported++
			} else {
				result.Updated++
			}
		}
		return repo.TouchDramaProduction(projectID)
	})
}

func writeDramaSpreadsheetRow(repo *repository.Repository, userID, projectID, imageID string, position int, target *model.DramaCast, row *DramaSpreadsheetImportRow) error {
	now := time.Now()
	cast := model.DramaCast{
		ID: newID(), ProjectID: projectID, Kind: row.Kind, Name: row.Name, Appearance: row.State,
		AliasesJSON: "[]", ImageResourceID: imageID, ImageStatus: model.DramaMediaReady, ImageVersion: 1,
		Locked: true, Position: position, Revision: 1, CreatedAt: now, UpdatedAt: now,
	}
	if err := validateDramaImportMedia(repo, userID, cast); err != nil {
		return err
	}
	if len(row.Aliases) > 0 {
		encoded, err := json.Marshal(row.Aliases)
		if err != nil {
			return err
		}
		cast.AliasesJSON = string(encoded)
	}
	if target == nil {
		if err := repo.CreateDramaCasts([]model.DramaCast{cast}); err != nil {
			return err
		}
		row.CastID = cast.ID
	} else {
		if err := repo.PreserveDramaCastImage(*target); err != nil {
			return err
		}
		fields := map[string]any{"image_resource_id": imageID, "image_status": model.DramaMediaReady, "image_version": target.ImageVersion + 1, "locked": true}
		if target.Appearance != row.State {
			fields["appearance"] = row.State
		}
		if len(row.Aliases) > 0 && target.AliasesJSON != cast.AliasesJSON {
			fields["aliases_json"] = cast.AliasesJSON
		}
		if err := repo.UpdateDramaCastFields(target.ID, fields); err != nil {
			return err
		}
	}
	return repo.CreateDramaTake(&model.DramaTake{
		ID: newID(), ProjectID: projectID, OwnerID: row.CastID, Kind: "cast",
		ResourceID: imageID, Prompt: dramaTakeUploadPrompt, CreatedAt: now,
	})
}
