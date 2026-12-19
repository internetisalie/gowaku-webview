package runtime

import (
	"os"
	"regexp"
	"testing"
)

// TestDefaultHelperRelPathMatchesMakefile ties DefaultHelperRelPath to the helper
// paths the Makefile builds and packages into the runtime archive.
func TestDefaultHelperRelPathMatchesMakefile(t *testing.T) {
	mk, err := os.ReadFile("../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	find := func(re string) string {
		t.Helper()
		m := regexp.MustCompile(re).FindSubmatch(mk)
		if m == nil {
			t.Fatalf("Makefile has no line matching %s", re)
		}
		return string(m[1])
	}
	app := find(`(?m)^HELPER_APP := \$\(OUT_DIR\)/(\S+)$`)
	macBin := find(`(?m)^HELPER_BIN := \$\(HELPER_APP\)/(\S+)$`)
	linuxBin := find(`(?m)^HELPER_BIN := \$\(OUT_DIR\)/(\S+)$`)

	if got, want := DefaultHelperRelPath("darwin"), app+"/"+macBin; got != want {
		t.Errorf("DefaultHelperRelPath(darwin) = %q, Makefile builds %q", got, want)
	}
	if got, want := DefaultHelperRelPath("linux"), linuxBin; got != want {
		t.Errorf("DefaultHelperRelPath(linux) = %q, Makefile builds %q", got, want)
	}
}
