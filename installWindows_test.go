//go:build windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The Start menu shortcut is written with Windows' own Shell object. Tested in a temp
// folder, so the real Start menu and registry are never touched.
func TestCreateShortcut(t *testing.T) {
	lnk := filepath.Join(t.TempDir(), "Test.lnk")
	target := filepath.Join(os.Getenv("WINDIR"), "notepad.exe")
	if err := createShortcut(lnk, target, "test"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(lnk)
	if err != nil || fi.Size() == 0 {
		t.Fatalf("shortcut not written: %v", err)
	}
}

func TestCopyFile(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "a.bin"), filepath.Join(dir, "b.bin")
	os.WriteFile(src, []byte("app bytes"), 0o644)
	os.WriteFile(dst, []byte("old version"), 0o644) // installing over an older copy
	if err := copyFile(src, dst); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "app bytes" {
		t.Fatalf("got %q", b)
	}
	if _, err := os.Stat(dst + ".new"); err == nil {
		t.Fatal("temporary file left behind")
	}
}
