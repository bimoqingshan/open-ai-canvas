package main

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestParseSocketMode(t *testing.T) {
	if mode, err := parseSocketMode("", defaultSocketMode); err != nil || mode != 0o660 {
		t.Fatalf("default mode = %o, err = %v", mode, err)
	}
	if mode, err := parseSocketMode("0600", defaultSocketMode); err != nil || mode != 0o600 {
		t.Fatalf("0600 mode = %o, err = %v", mode, err)
	}
	if mode, err := parseSocketMode("660", defaultSocketMode); err != nil || mode != 0o660 {
		t.Fatalf("660 mode = %o, err = %v", mode, err)
	}
	for _, invalid := range []string{"0", "999", "01777", "abc"} {
		if _, err := parseSocketMode(invalid, defaultSocketMode); err == nil {
			t.Errorf("parseSocketMode(%q) should fail", invalid)
		}
	}
}

func TestResolveSocketGID(t *testing.T) {
	gid, apply, err := resolveSocketGID("", true)
	if err != nil || !apply || gid != defaultSocketGID {
		t.Fatalf("root default = (%d, %v, %v)", gid, apply, err)
	}
	gid, apply, err = resolveSocketGID("", false)
	if err != nil || apply || gid != -1 {
		t.Fatalf("non-root default = (%d, %v, %v)", gid, apply, err)
	}
	gid, apply, err = resolveSocketGID("1001", false)
	if err != nil || !apply || gid != 1001 {
		t.Fatalf("explicit = (%d, %v, %v)", gid, apply, err)
	}
	for _, invalid := range []string{"-1", "abc"} {
		if _, _, err := resolveSocketGID(invalid, true); err == nil {
			t.Errorf("resolveSocketGID(%q) should fail", invalid)
		}
	}
}

func TestConfigureSocketPermissionsTightensModeTo0660(t *testing.T) {
	socketDir, err := os.MkdirTemp("/tmp", "hu-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	socketPath := filepath.Join(socketDir, "updater.sock")
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	if err := configureSocketPermissions(socketPath, defaultSocketMode, -1, false); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(socketPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o660 {
		t.Fatalf("socket perm = %o, want 0660", info.Mode().Perm())
	}
}
