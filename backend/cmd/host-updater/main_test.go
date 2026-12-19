package main

import "testing"

func TestAllowUnsignedMirrorDefaultsToFalse(t *testing.T) {
	t.Setenv("CANVAS_UPDATER_ALLOW_UNSIGNED_MIRROR", "")
	if got := envBool("CANVAS_UPDATER_ALLOW_UNSIGNED_MIRROR", false); got {
		t.Fatal("CANVAS_UPDATER_ALLOW_UNSIGNED_MIRROR must default to false")
	}
	t.Setenv("CANVAS_UPDATER_ALLOW_UNSIGNED_MIRROR", "true")
	if got := envBool("CANVAS_UPDATER_ALLOW_UNSIGNED_MIRROR", false); !got {
		t.Fatal("CANVAS_UPDATER_ALLOW_UNSIGNED_MIRROR=true should opt in explicitly")
	}
}
