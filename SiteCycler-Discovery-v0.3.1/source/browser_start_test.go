package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestBrowserReattachExistingManagedProfile(t *testing.T) {
	if testing.Short() {
		t.Skip("requires real Chromium")
	}
	chrome, err := exec.LookPath("chromium")
	if err != nil {
		t.Skip("chromium not installed")
	}
	t.Setenv("SITE_CYCLER_CHROME", chrome)
	t.Setenv("SITE_CYCLER_HEADLESS", "1")
	profile := filepath.Join(t.TempDir(), "chrome-profile")
	a := &Browser{}
	if err := a.Start(profile); err != nil {
		t.Fatal(err)
	}
	defer a.Stop()
	if a.Port <= 0 || a.Target == "" {
		t.Fatalf("incomplete first connection: %+v", a)
	}
	raw, err := os.ReadFile(filepath.Join(profile, "DevToolsActivePort"))
	if err != nil || len(raw) == 0 {
		t.Fatalf("Chrome didn't publish endpoint file: %v", err)
	}
	b := &Browser{}
	if err := b.Start(profile); err != nil {
		t.Fatalf("failed to reattach: %v", err)
	}
	if b.Port != a.Port || b.Target == "" {
		t.Fatalf("unexpected reattached browser state")
	}
}

func TestChromeEarlyExitDoesNotLeaveBrokenBrowserState(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable test")
	}
	t.Setenv("SITE_CYCLER_CHROME", "/bin/true")
	t.Setenv("SITE_CYCLER_HEADLESS", "1")
	b := &Browser{}
	err := b.Start(filepath.Join(t.TempDir(), "chrome-profile"))
	if err == nil || !strings.Contains(err.Error(), "Chrome") {
		t.Fatalf("expected meaningful startup failure, got %v", err)
	}
	if b.Port != 0 || b.Target != "" {
		t.Fatal("failed start left debugger state as ready")
	}
}
