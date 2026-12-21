package ferrouswheel

import (
	"strings"
	"testing"
)

func TestTCBProofBucketsAndPureFile(t *testing.T) {
	source := []byte("package main\nfunc pure(x int) int { return x + 1 }\n")
	proof := &ProofReport{
		Items: []ProofItem{
			{Kind: "theorem", Name: "t1", Status: ProofProved},
			{Kind: "theorem", Name: "t2", Status: ProofBounded},
			{Kind: "ensures", Name: "f1", Status: ProofRuntime},
		},
		ErasedRequires: map[string]bool{"helper": true},
	}
	rep, err := BuildTCBReport(source, proof, "unbounded-Z", 1)
	if err != nil {
		t.Fatalf("BuildTCBReport: %v", err)
	}
	if rep.Summary.Proved != 1 || rep.Summary.Bounded != 1 || rep.Summary.RuntimeGuarded != 1 ||
		rep.Summary.ErasedRequires != 1 || rep.Summary.OverflowRisks != 1 || rep.Summary.Effects != 0 {
		t.Fatalf("unexpected TCB summary: %+v", rep.Summary)
	}
	txt := rep.FormatText()
	for _, want := range []string{"TCB Report", "overflow-mode: unbounded-Z", "proved: 1", "bounded: 1", "runtime-guarded: 1", "Erased requires: helper", "Assumptions:"} {
		if !strings.Contains(txt, want) {
			t.Errorf("missing %q in TCB report:\n%s", want, txt)
		}
	}
}

func TestTCBEffectsAndAliases(t *testing.T) {
	source := []byte(`package main
import (
	e "os/exec"
	"net/http"
	"os"
	"unsafe"
	"reflect"
	"github.com/example/pkg"
)
func f() {
	_ = e.Command("ls")
	_, _ = http.Get("https://example.com")
	_, _ = os.Open("/tmp/x")
	_ = ops.Run("echo", "hi")
	$` + "`echo hi`" + `
}
`)
	rep, err := BuildTCBReport(source, nil, "bv64", 0)
	if err != nil {
		t.Fatalf("BuildTCBReport: %v", err)
	}
	seen := map[string]bool{}
	for _, eff := range rep.Effects {
		seen[eff.Category] = true
		if eff.Line < 2 || eff.Col < 1 {
			t.Fatalf("bad effect location: %+v", eff)
		}
	}
	for _, cat := range []string{"process", "network", "filesystem", "external_import", "unsafe", "reflect", "raw_shell"} {
		if !seen[cat] {
			t.Errorf("missing effect category %q in %+v", cat, rep.Effects)
		}
	}
	txt := rep.FormatText()
	if !strings.Contains(txt, "Unverified effects:") || !strings.Contains(txt, "raw_shell") {
		t.Fatalf("unexpected TCB text:\n%s", txt)
	}
}

func TestTCBExplicitFWPackagesDotAndBlankImportsAndAutoImports(t *testing.T) {
	source := []byte(`package main
import (
	"m31labs.dev/ferrous-wheel/ops"
	"m31labs.dev/ferrous-wheel/hostfs"
	"m31labs.dev/ferrous-wheel/web"
	. "os/exec"
	_ "net/http/pprof"
)
func f() {
	_ = filepath.Join("a", "b")
	_, _ = net.Dial("tcp", "127.0.0.1:80")
	_ = os.Setenv("K", "V")
	_ = ops.Run
	_ = hostfs.ReadFile
	_ = web.New
	_ = Command("ls")
}
`)
	rep, err := BuildTCBReport(source, nil, "unbounded-Z", 0)
	if err != nil {
		t.Fatalf("BuildTCBReport: %v", err)
	}
	seen := map[string]bool{}
	for _, eff := range rep.Effects {
		seen[eff.Category] = true
	}
	for _, cat := range []string{"process", "filesystem", "network", "external_import"} {
		if !seen[cat] {
			t.Errorf("missing effect category %q in %+v", cat, rep.Effects)
		}
	}
}
