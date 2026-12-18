//go:build (linux && amd64) || (darwin && arm64)

package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/bankai-tensei/gowaku"
	"github.com/bankai-tensei/gowaku/core"
	"github.com/bankai-tensei/gowaku/geom"
	"github.com/bankai-tensei/gowaku/layout"
	"github.com/bankai-tensei/gowaku/widgets/basic"
	"github.com/bankai-tensei/gowaku/widgets/control"

	webview "github.com/internetisalie/gowaku-webview"
)

var (
	helperFlag = flag.String("helper", "", "Path to gowaku-webview-helper binary")
	autoFlag   = flag.Bool("auto", false, "Run automated Milestone 1 two-view acceptance sequence and exit")
)

func startFixtureServer() (string, func()) {
	mux := http.NewServeMux()
	mux.HandleFunc("/a1", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html><head><title>View A Page 1</title></head><body style="background:#182230;color:#eef;font-family:sans-serif;padding:16px"><h2>View A - Page 1</h2><a href="/a2">Go to A2</a></body></html>`)
	})
	mux.HandleFunc("/a2", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html><head><title>View A Page 2</title></head><body style="background:#263850;color:#eef;font-family:sans-serif;padding:16px"><h2>View A - Page 2</h2><p>Navigated independently.</p></body></html>`)
	})
	mux.HandleFunc("/b1", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html><head><title>View B Page 1</title></head><body style="background:#1f2e1f;color:#efe;font-family:sans-serif;padding:16px"><h2>View B - Page 1</h2><p>Independent session B.</p></body></html>`)
	})
	mux.HandleFunc("/b2", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html><head><title>View B Page 2</title></head><body style="background:#2e472e;color:#efe;font-family:sans-serif;padding:16px"><h2>View B - Page 2</h2><p>Still alive after View A closed.</p></body></html>`)
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatalf("listen fixture server: %v", err)
	}
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	return "http://" + ln.Addr().String(), func() { _ = srv.Close() }
}

type app struct {
	core.StatefulBase
	baseURL    string
	helperPath string
}

type appState struct {
	core.StateBase
	ctrlA    *webview.Controller
	ctrlB    *webview.Controller
	aOpen    bool
	narrowA  bool
	titleA   string
	titleB   string
	mu       sync.Mutex
	autoDone bool
}

func (a app) CreateState() core.State {
	return &appState{aOpen: true}
}

func (s *appState) InitState() {
	w := s.Widget().(app)
	opts := []webview.Option{
		webview.WithTransport(webview.TransportSHMDirty),
		webview.WithPolicy(webview.LivePreviewPolicy(w.baseURL)),
	}
	if w.helperPath != "" {
		opts = append(opts, webview.WithHelperPath(w.helperPath))
	}
	s.ctrlA = webview.NewController(opts...)
	s.ctrlB = webview.NewController(opts...)

	if *autoFlag {
		go s.runAutoSequence(w.baseURL)
	}
}

func (s *appState) Dispose() {
	if s.ctrlA != nil {
		_ = s.ctrlA.Close()
	}
	if s.ctrlB != nil {
		_ = s.ctrlB.Close()
	}
	s.StateBase.Dispose()
}

func (s *appState) runAutoSequence(baseURL string) {
	waitFor := func(desc string, timeout time.Duration, cond func() bool) {
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			if cond() {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		fmt.Fprintf(os.Stderr, "TIMEOUT waiting for %s (A: title=%q url=%q frame=%v pid=%d | B: title=%q url=%q frame=%v pid=%d)\n",
			desc, s.ctrlA.Title(), s.ctrlA.URL(), s.ctrlA.Frame() != nil, s.ctrlA.PID(),
			s.ctrlB.Title(), s.ctrlB.URL(), s.ctrlB.Frame() != nil, s.ctrlB.PID())
		s.shutdownAndExit(1)
	}

	// 1. Wait for both views to load their initial pages and produce frames.
	waitFor("View A initial title & frame", 20*time.Second, func() bool {
		return s.ctrlA.Title() == "View A Page 1" && s.ctrlA.Frame() != nil
	})
	fmt.Printf("ACCEPT viewA-init title=%q frame=%dx%d pid=%d\n", s.ctrlA.Title(), s.ctrlA.Frame().Rect.Dx(), s.ctrlA.Frame().Rect.Dy(), s.ctrlA.PID())

	waitFor("View B initial title & frame", 20*time.Second, func() bool {
		return s.ctrlB.Title() == "View B Page 1" && s.ctrlB.Frame() != nil
	})
	fmt.Printf("ACCEPT viewB-init title=%q frame=%dx%d pid=%d\n", s.ctrlB.Title(), s.ctrlB.Frame().Rect.Dx(), s.ctrlB.Frame().Rect.Dy(), s.ctrlB.PID())

	// 2. Navigate View A to /a2 and verify View B stays on /b1.
	if err := s.ctrlA.LoadURL(baseURL + "/a2"); err != nil {
		fmt.Fprintf(os.Stderr, "LoadURL A2 failed: %v\n", err)
		s.shutdownAndExit(1)
	}
	waitFor("View A navigated to Page 2", 15*time.Second, func() bool {
		return s.ctrlA.Title() == "View A Page 2"
	})
	if s.ctrlB.Title() != "View B Page 1" {
		fmt.Fprintf(os.Stderr, "View B title unexpectedly changed to %q\n", s.ctrlB.Title())
		s.shutdownAndExit(1)
	}
	fmt.Printf("ACCEPT viewA-nav title=%q viewB-title=%q\n", s.ctrlA.Title(), s.ctrlB.Title())

	// 3. Load caller-provided HTML into View A.
	if err := s.ctrlA.LoadHTML(`<!doctype html><html><head><title>View A Inline HTML</title></head><body><h1>Inline</h1></body></html>`, ""); err != nil {
		fmt.Fprintf(os.Stderr, "LoadHTML A failed: %v\n", err)
		s.shutdownAndExit(1)
	}
	waitFor("View A inline HTML title", 15*time.Second, func() bool {
		return s.ctrlA.Title() == "View A Inline HTML"
	})
	fmt.Printf("ACCEPT viewA-html title=%q\n", s.ctrlA.Title())

	// 4. Resize both views by toggling the split ratio.
	oldAW := s.ctrlA.Frame().Rect.Dx()
	oldBW := s.ctrlB.Frame().Rect.Dx()
	gowaku.Post(func() {
		if s.Mounted() {
			s.SetState(func() { s.narrowA = true })
		}
	})
	waitFor("Both views resized", 15*time.Second, func() bool {
		fa, fb := s.ctrlA.Frame(), s.ctrlB.Frame()
		return fa != nil && fb != nil && fa.Rect.Dx() != oldAW && fb.Rect.Dx() != oldBW
	})
	fmt.Printf("ACCEPT resized viewA=%dx%d viewB=%dx%d\n",
		s.ctrlA.Frame().Rect.Dx(), s.ctrlA.Frame().Rect.Dy(),
		s.ctrlB.Frame().Rect.Dx(), s.ctrlB.Frame().Rect.Dy())

	// 5. Close View A and verify View B continues navigating and resizing.
	if err := s.ctrlA.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "Close A error: %v\n", err)
	}
	gowaku.Post(func() {
		if s.Mounted() {
			s.SetState(func() { s.aOpen = false })
		}
	})
	fmt.Println("ACCEPT viewA-closed")

	if err := s.ctrlB.LoadURL(baseURL + "/b2"); err != nil {
		fmt.Fprintf(os.Stderr, "LoadURL B2 failed: %v\n", err)
		s.shutdownAndExit(1)
	}
	waitFor("View B navigated to Page 2 after View A closed", 15*time.Second, func() bool {
		return s.ctrlB.Title() == "View B Page 2" && s.ctrlB.Frame() != nil && s.ctrlB.Frame().Rect.Dx() > oldBW
	})
	fmt.Printf("ACCEPT viewB-after-close title=%q frame=%dx%d\n",
		s.ctrlB.Title(), s.ctrlB.Frame().Rect.Dx(), s.ctrlB.Frame().Rect.Dy())

	// 6. Close View B cleanly and exit.
	s.shutdownAndExit(0)
}

func (s *appState) shutdownAndExit(code int) {
	if s.ctrlA != nil {
		_ = s.ctrlA.Close()
	}
	if s.ctrlB != nil {
		_ = s.ctrlB.Close()
	}
	fmt.Printf("ACCEPT exit code=%d\n", code)
	os.Exit(code)
}

func (s *appState) Build(core.BuildContext) core.Widget {
	w := s.Widget().(app)

	toolbar := basic.Row{
		Children: []core.Widget{
			control.Button{Label: "A -> /a2", OnPress: func() { _ = s.ctrlA.LoadURL(w.baseURL + "/a2") }},
			control.Button{Label: "A Back", OnPress: func() { _ = s.ctrlA.Back() }},
			control.Button{Label: "A HTML", OnPress: func() {
				_ = s.ctrlA.LoadHTML(`<!doctype html><html><head><title>Custom HTML</title></head><body><h1>Loaded from Go</h1></body></html>`, "")
			}},
			control.Button{Label: "B -> /b2", OnPress: func() { _ = s.ctrlB.LoadURL(w.baseURL + "/b2") }},
			control.Button{Label: "Resize Split", OnPress: func() { s.SetState(func() { s.narrowA = !s.narrowA }) }},
			control.Button{Label: "Close A", OnPress: func() {
				if s.aOpen {
					go func() { _ = s.ctrlA.Close() }()
					s.SetState(func() { s.aOpen = false })
				}
			}},
		},
	}

	viewB := webview.WebView{
		Controller: s.ctrlB,
		URL:        w.baseURL + "/b1",
		Label:      "WebView B",
		OnError: func(err error) {
			fmt.Fprintf(os.Stderr, "ERROR viewB: %v\n", err)
		},
		OnEvent: func(ev webview.Event) {
			fmt.Printf("EVENT viewB kind=%d title=%q url=%q err=%q\n", ev.Kind, ev.Title, ev.URL, ev.LoadError.Text)
			if ev.Kind == webview.EventTitle {
				s.SetState(func() { s.titleB = ev.Title })
			}
		},
	}

	var body core.Widget
	if s.aOpen {
		viewA := webview.WebView{
			Controller: s.ctrlA,
			URL:        w.baseURL + "/a1",
			Label:      "WebView A",
			OnError: func(err error) {
				fmt.Fprintf(os.Stderr, "ERROR viewA: %v\n", err)
			},
			OnEvent: func(ev webview.Event) {
				fmt.Printf("EVENT viewA kind=%d title=%q url=%q err=%q\n", ev.Kind, ev.Title, ev.URL, ev.LoadError.Text)
				if ev.Kind == webview.EventTitle {
					s.SetState(func() { s.titleA = ev.Title })
				}
			},
		}
		flexA, flexB := 1, 1
		if s.narrowA {
			flexA, flexB = 1, 2
		}
		body = basic.Row{
			Cross: layout.CrossStretch,
			Children: []core.Widget{
				basic.Expanded{Flex: flexA, Child: viewA},
				basic.SizedBox{Width: 8},
				basic.Expanded{Flex: flexB, Child: viewB},
			},
		}
	} else {
		body = viewB
	}

	return basic.Container{
		Color:   geom.Hex(0x11161d),
		Padding: geom.All(8),
		Child: basic.Column{
			Cross: layout.CrossStretch,
			Children: []core.Widget{
				basic.SizedBox{Height: 36, Child: toolbar},
				basic.SizedBox{Height: 8},
				basic.Expanded{Child: body},
			},
		},
	}
}

func main() {
	flag.Parse()
	helperPath := *helperFlag
	if helperPath == "" {
		if env := os.Getenv("GOWAKU_WEBVIEW_HELPER"); env != "" {
			helperPath = env
		} else {
			var candidates []string
			if exe, err := os.Executable(); err == nil {
				dir := filepath.Dir(exe)
				candidates = append(candidates,
					filepath.Join(dir, "cef-runtime", "gowaku-webview-helper"),
					filepath.Join(dir, "GowakuWebViewHelper.app", "Contents", "MacOS", "GowakuWebViewHelper"),
					filepath.Join(dir, "cef-runtime", "GowakuWebViewHelper.app", "Contents", "MacOS", "GowakuWebViewHelper"),
				)
			}
			if wd, err := os.Getwd(); err == nil {
				candidates = append(candidates,
					filepath.Join(wd, "bin", "cef-runtime", "gowaku-webview-helper"),
					filepath.Join(wd, "bin", "cef-runtime", "GowakuWebViewHelper.app", "Contents", "MacOS", "GowakuWebViewHelper"),
					filepath.Join(wd, "..", "..", "bin", "cef-runtime", "gowaku-webview-helper"),
					filepath.Join(wd, "..", "..", "bin", "cef-runtime", "GowakuWebViewHelper.app", "Contents", "MacOS", "GowakuWebViewHelper"),
				)
			}
			for _, cand := range candidates {
				if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() {
					helperPath = cand
					break
				}
			}
		}
	}

	baseURL, stopSrv := startFixtureServer()
	defer stopSrv()

	if err := gowaku.Run(gowaku.App{
		Title:  "Gowaku WebView Two-Views Harness",
		Width:  960,
		Height: 540,
		Home:   app{baseURL: baseURL, helperPath: helperPath},
	}); err != nil {
		log.Fatal(err)
	}
}
