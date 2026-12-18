//go:build linux && amd64 && integration

package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTwoViewsMilestone1(t *testing.T) {
	bin := os.Getenv("TWO_VIEWS_BIN")
	if bin == "" {
		bin = filepath.Join("..", "..", "bin", "two-views")
	}
	helper := os.Getenv("GOWAKU_WEBVIEW_HELPER")
	if helper == "" {
		helper = filepath.Join("..", "..", "bin", "cef-runtime", "gowaku-webview-helper")
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("harness binary missing at %s: %v", bin, err)
	}
	if _, err := os.Stat(helper); err != nil {
		t.Fatalf("helper binary missing at %s: %v", helper, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, bin, "-helper", helper, "-auto")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out

	err := cmd.Run()
	output := out.String()
	t.Logf("harness output:\n%s", output)
	if err != nil {
		t.Fatalf("harness exited with error: %v", err)
	}

	required := []string{
		`ACCEPT viewA-init title="View A Page 1"`,
		`ACCEPT viewB-init title="View B Page 1"`,
		`ACCEPT viewA-nav title="View A Page 2" viewB-title="View B Page 1"`,
		`ACCEPT viewA-html title="View A Inline HTML"`,
		`ACCEPT resized `,
		`ACCEPT viewA-closed`,
		`ACCEPT viewB-after-close title="View B Page 2"`,
		`ACCEPT exit code=0`,
	}
	for _, want := range required {
		if !strings.Contains(output, want) {
			t.Errorf("missing expected milestone output %q", want)
		}
	}

	// Verify zero leftover helper processes remain after exit.
	time.Sleep(1 * time.Second)
	leftover := findHelperProcesses(t)
	if len(leftover) > 0 {
		t.Fatalf("leftover gowaku-webview-helper processes after exit: %v", leftover)
	}
}

func findHelperProcesses(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatalf("read /proc: %v", err)
	}
	var found []string
	for _, e := range entries {
		if !e.IsDir() || e.Name()[0] < '0' || e.Name()[0] > '9' {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil || len(raw) == 0 {
			continue
		}
		cmdline := strings.ReplaceAll(string(raw), "\x00", " ")
		if strings.Contains(cmdline, "gowaku-webview-helper") {
			found = append(found, e.Name()+": "+strings.TrimSpace(cmdline))
		}
	}
	return found
}
