package app

import (
	"errors"
	"testing"
	"time"

	"yingce/backend/internal/kernel"
	"yingce/backend/internal/model"
)

func requireTransferQuotaError(t *testing.T, err error) {
	t.Helper()
	var appErr *kernel.AppError
	if !errors.As(err, &appErr) || appErr.Status != 403 || appErr.Reason != "transfer_quota_exceeded" {
		t.Fatalf("expected HTTP 403 transfer_quota_exceeded, got %#v", err)
	}
}

func TestCanvasTransferInternalPrepareCountsPendingUploads(t *testing.T) {
	svc, _ := canvasTransferTestService(t)
	exported, err := svc.CreateCanvasTransferExport("alice", CanvasTransferExportRequest{CanvasIDs: []string{"source-canvas"}, Mode: "internal"})
	if err != nil {
		t.Fatal(err)
	}
	limit := gigabytes(defaultRuntimePolicy().Resource.StoredFileGB)
	day := time.Now().UTC().Format("2006-01-02")
	if err := svc.repo.Create(&model.UploadReservation{ID: "pending", UserID: "bob", Size: limit, Day: day, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	_, err = svc.PrepareCanvasTransferImport("bob", CanvasTransferImportRequest{RequestID: "pending-prepare", Manifest: exported.Manifest})
	requireTransferQuotaError(t, err)
	if stored, err := svc.repo.UserStoredFileBytes("bob"); err != nil || stored != 0 {
		t.Fatalf("failed prepare retained pinned files: stored=%d, err=%v", stored, err)
	}
	if err := svc.repo.ReleaseUploadSession("bob", "pending"); err != nil {
		t.Fatal(err)
	}
	svc.addPendingStorage("bob", limit)
	_, err = svc.PrepareCanvasTransferImport("bob", CanvasTransferImportRequest{RequestID: "pending-clone", Manifest: exported.Manifest})
	requireTransferQuotaError(t, err)
}

func TestCanvasTransferInternalCommitCountsPendingUploadsAndRollsBack(t *testing.T) {
	for _, test := range []struct {
		name    string
		pending func(limit, fileBytes int64) int64
	}{
		{name: "pending exceeds capacity", pending: func(limit, _ int64) int64 { return limit }},
		{name: "pending fills exact capacity", pending: func(limit, fileBytes int64) int64 { return limit - fileBytes }},
	} {
		t.Run(test.name, func(t *testing.T) {
			svc, _ := canvasTransferTestService(t)
			exported, err := svc.CreateCanvasTransferExport("alice", CanvasTransferExportRequest{CanvasIDs: []string{"source-canvas"}, Mode: "internal"})
			if err != nil {
				t.Fatal(err)
			}
			prepared, err := svc.PrepareCanvasTransferImport("bob", CanvasTransferImportRequest{RequestID: "pending-commit", Manifest: exported.Manifest})
			if err != nil {
				t.Fatal(err)
			}
			source, err := svc.repo.ResourceForUser("alice", "transfer-file")
			if err != nil {
				t.Fatal(err)
			}
			limit := gigabytes(defaultRuntimePolicy().Resource.StoredFileGB)
			pendingSize := test.pending(limit, source.Size)
			day := time.Now().UTC().Format("2006-01-02")
			if err := svc.repo.Create(&model.UploadReservation{ID: "competing", UserID: "bob", Size: pendingSize, Day: day, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
				t.Fatal(err)
			}
			_, err = svc.CommitCanvasTransferImport("bob", prepared.ID)
			requireTransferQuotaError(t, err)
			resources, err := svc.repo.Resources("bob", 10)
			if err != nil || len(resources) != 0 {
				t.Fatalf("cloned resources survived rejection: %+v err=%v", resources, err)
			}
			pending, err := svc.repo.UserPendingUploadReservationBytes("bob")
			if err != nil || pending != pendingSize {
				t.Fatalf("pending after rejection=%d want=%d err=%v", pending, pendingSize, err)
			}
			if err := svc.repo.ReleaseUploadSession("bob", "competing"); err != nil {
				t.Fatal(err)
			}
			result, err := svc.CommitCanvasTransferImport("bob", prepared.ID)
			if err != nil || result.Status != "succeeded" {
				t.Fatalf("retry after releasing capacity: status=%s, err=%v", result.Status, err)
			}
		})
	}
}
