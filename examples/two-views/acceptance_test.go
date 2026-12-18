//go:build (linux && amd64 && integration) || (darwin && arm64 && integration)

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

	webview "github.com/internetisalie/gowaku-webview"
	"github.com/internetisalie/gowaku-webview/internal/proto"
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
	runTwoViewsAcceptance(t, bin, helper)
}

func TestHiDPIScalingAndInput(t *testing.T) {
	helper := os.Getenv("GOWAKU_WEBVIEW_HELPER")
	if helper == "" {
		helper = filepath.Join("..", "..", "bin", "cef-runtime", "gowaku-webview-helper")
	}
	if _, err := os.Stat(helper); err != nil {
		t.Fatalf("helper binary missing at %s: %v", helper, err)
	}

	ctrl := webview.NewController(
		webview.WithHelperPath(helper),
		webview.WithScale(2.0),
		webview.WithPolicy(webview.InteractiveArtifactPolicy()),
	)
	defer ctrl.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	const logW, logH = 300, 200
	if err := ctrl.Start(ctx, logW, logH, 2.0); err != nil {
		t.Fatalf("Start at scale 2.0: %v", err)
	}

	html := `<!doctype html><html><head><title>DPR-INIT</title></head>
<body style="margin:0;padding:0">
<button id="btn" style="position:fixed;left:40px;top:40px;width:120px;height:60px"
  onclick="document.title='CLICKED-DPR-'+window.devicePixelRatio">Click</button>
<script>document.title='DPR-'+window.devicePixelRatio;</script>
</body></html>`
	if err := ctrl.LoadHTML(html, ""); err != nil {
		t.Fatalf("LoadHTML: %v", err)
	}

	waitFor := func(desc string, cond func() bool) {
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			if cond() {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("timeout waiting for %s (title=%q frame=%v)", desc, ctrl.Title(), ctrl.Frame() != nil)
	}

	// Verify 2x physical frame dimensions and window.devicePixelRatio == 2.
	waitFor("2x physical frame and DPR=2", func() bool {
		f := ctrl.Frame()
		return ctrl.Title() == "DPR-2" && f != nil && f.Rect.Dx() == logW*2 && f.Rect.Dy() == logH*2
	})
	t.Logf("2x frame verified: %dx%d title=%q", ctrl.Frame().Rect.Dx(), ctrl.Frame().Rect.Dy(), ctrl.Title())

	// Click logical (80, 65) inside the 40..160 x 40..100 button (physical 160, 130).
	_ = ctrl.SendFocus(true)
	_ = ctrl.SendMouse(proto.MouseDown, proto.MouseButtonLeft, 80, 65, 0, 1)
	_ = ctrl.SendMouse(proto.MouseUp, proto.MouseButtonLeft, 80, 65, 0, 1)

	waitFor("logical click hit button at 2x scale", func() bool {
		return ctrl.Title() == "CLICKED-DPR-2"
	})
	t.Logf("logical click at 2x scale verified: title=%q", ctrl.Title())

	// Dynamically change display scale from 2.0 -> 1.0 (simulating moving to a non-Retina display).
	if err := ctrl.Resize(logW, logH, 1.0); err != nil {
		t.Fatalf("Resize to scale 1.0: %v", err)
	}
	waitFor("1x physical frame after display scale change", func() bool {
		f := ctrl.Frame()
		return f != nil && f.Rect.Dx() == logW && f.Rect.Dy() == logH
	})
	t.Logf("dynamic scale 2.0->1.0 verified: %dx%d", ctrl.Frame().Rect.Dx(), ctrl.Frame().Rect.Dy())
}

func TestPackagedBundle(t *testing.T) {
	archive := os.Getenv("BUNDLE_ARCHIVE")
	if archive == "" {
		t.Skip("BUNDLE_ARCHIVE not set")
	}
	tmp := t.TempDir()
	untar := exec.Command("tar", "-xzf", archive, "-C", tmp)
	if out, err := untar.CombinedOutput(); err != nil {
		t.Fatalf("extract bundle %s: %v\n%s", archive, err, string(out))
	}

	entries, err := os.ReadDir(tmp)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected single root directory in bundle, got %v (err=%v)", entries, err)
	}
	root := filepath.Join(tmp, entries[0].Name())
	bin := filepath.Join(root, "two-views")
	helper := filepath.Join(root, "cef-runtime", "gowaku-webview-helper")
	if _, err := os.Stat(helper); err != nil {
		helper = filepath.Join(root, "cef-runtime", "GowakuWebViewHelper.app", "Contents", "MacOS", "GowakuWebViewHelper")
	}

	// Verify bundle runs from an isolated directory with no compiler/CEF_DIR env.
	runTwoViewsAcceptance(t, bin, helper)
}

func runTwoViewsAcceptance(t *testing.T, bin, helper string) {
	t.Helper()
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
		return nil // non-Linux (/proc absent)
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
