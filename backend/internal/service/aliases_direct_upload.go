package service

import "yingce/backend/internal/app"

const (
	UploadPurposeResource           = app.UploadPurposeResource
	UploadPurposeCommunityWorkVideo = app.UploadPurposeCommunityWorkVideo
)

type UploadSessionSpec = app.UploadSessionSpec
type DirectS3UploadInit = app.DirectS3UploadInit
type DirectS3CompletedPart = app.DirectS3CompletedPart
type DirectS3CompleteInput = app.DirectS3CompleteInput

var (
	NormalizeUploadPurpose     = app.NormalizeUploadPurpose
	IsResourceObjectWriteError = app.IsResourceObjectWriteError
	StorageWriteFailureError   = app.StorageWriteFailureError
)
