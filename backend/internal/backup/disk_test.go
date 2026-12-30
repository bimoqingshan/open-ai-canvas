package backup

import (
	"errors"
	"io/fs"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSyncDirectory(t *testing.T) {
	directory := t.TempDir()
	if err := syncDirectory(directory); err != nil {
		t.Fatalf("sync existing directory: %v", err)
	}

	err := syncDirectory(filepath.Join(directory, "missing"))
	if runtime.GOOS == "windows" {
		// Windows 没有额外的目录同步步骤，路径不存在时也应返回成功。
		if err != nil {
			t.Fatalf("sync missing directory on Windows: %v", err)
		}
		return
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("sync missing directory: got %v, want fs.ErrNotExist", err)
	}
}
