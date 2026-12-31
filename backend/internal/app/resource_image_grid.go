package app

import (
	"context"
	"os"

	"yingce/backend/internal/imagegrid"
)

type ResourceImageGrid struct {
	Width   int        `json:"width"`
	Height  int        `json:"height"`
	Columns int        `json:"columns"`
	Cells   []gridCell `json:"cells"`
}

type gridCell struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

// 已保存的原图按工作区读取，只返回裁切坐标。创建子节点沿用画布现有分割操作。
func (s *Service) DetectResourceImageGrid(ctx context.Context, ownerKey, id string) (*ResourceImageGrid, error) {
	resource, err := s.Resource(ownerKey, id)
	if err != nil {
		return nil, err
	}
	if resource.Kind != "image" {
		return nil, BadAuthRequest("请选择图片资源")
	}
	select {
	case mediaRecoverySlots <- struct{}{}:
		defer func() { <-mediaRecoverySlots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	path, err := s.stageGridResource(ctx, resource)
	if err != nil {
		return nil, err
	}
	defer os.Remove(path)
	picture, err := decodeLocalImage(ctx, path)
	if err != nil {
		return nil, BadAuthRequest("无法解码原图或图片尺寸超过检测限制，请手动选择行列")
	}
	plan, detected := imagegrid.Detect(picture)
	if !detected {
		return nil, nil
	}
	result := &ResourceImageGrid{Width: picture.Bounds().Dx(), Height: picture.Bounds().Dy(), Columns: plan.Columns}
	for _, cell := range plan.Cells {
		result.Cells = append(result.Cells, gridCell{X: cell.Min.X, Y: cell.Min.Y, Width: cell.Dx(), Height: cell.Dy()})
	}
	return result, nil
}
