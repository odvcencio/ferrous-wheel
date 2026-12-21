package policy

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckDeniedProcessCallUsesSourceLine(t *testing.T) {
	source := []byte("package main\nimport e \"os/exec\"\nfunc main() {\n    let command = e.Command(\"sh\")\n    command.Run()\n}\n")
	diagnostics, err := Check(source, "agent.fw", Config{DenyProcess: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(diagnostics) != 1 || diagnostics[0].Line != 4 || diagnostics[0].Kind != "process" ||
		!strings.Contains(diagnostics[0].Error(), "agent.fw:4:") ||
		!strings.Contains(diagnostics[0].Message, "e.Command") {
		t.Fatalf("wrong process diagnostic: %+v", diagnostics)
	}
}

func TestCheckImportAllowlistAndNetworkCalls(t *testing.T) {
	t.Run("import allowlist", func(t *testing.T) {
		source := []byte("package main\nimport (\n    \"fmt\"\n    \"os/exec\"\n)\nfunc main() { fmt.Println(\"ok\") }\n")
		diagnostics, err := Check(source, "agent.fw", Config{AllowedImports: []string{"fmt"}})
		if err != nil {
			t.Fatal(err)
		}
		if len(diagnostics) != 1 || diagnostics[0].Kind != "import" || diagnostics[0].Line != 4 {
			t.Fatalf("wrong import diagnostic: %+v", diagnostics)
		}
	})
	t.Run("network call", func(t *testing.T) {
		source := []byte("package main\nimport h \"net/http\"\nfunc main() {\n    h.Get(\"https://example.test\")\n}\n")
		diagnostics, err := Check(source, "agent.fw", Config{DenyNetwork: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(diagnostics) != 1 || diagnostics[0].Kind != "network" || diagnostics[0].Line != 4 {
			t.Fatalf("wrong network diagnostic: %+v", diagnostics)
		}
	})
	t.Run("URL parsing stays available", func(t *testing.T) {
		source := []byte("package main\nimport \"net/url\"\nfunc main() { url.Parse(\"https://example.test\") }\n")
		diagnostics, err := Check(source, "agent.fw", Config{DenyNetwork: true})
		if err != nil || len(diagnostics) != 0 {
			t.Fatalf("URL parser denied: diagnostics=%+v err=%v", diagnostics, err)
		}
	})
}

func TestCheckFileRootsFailClosedOnDynamicPaths(t *testing.T) {
	root := t.TempDir()
	traversal := root + string(filepath.Separator) + ".." + string(filepath.Separator) + "outside"
	source := []byte(fmt.Sprintf("package main\nimport \"os\"\nfunc main() {\n    os.ReadFile(%q)\n    os.ReadFile(%q)\n    let name = %q\n    os.WriteFile(name, nil, 0600)\n}\n",
		filepath.Join(root, "report"), traversal, filepath.Join(root, "other")))
	diagnostics, err := Check(source, "files.fw", Config{FileRoots: []string{root}})
	if err != nil {
		t.Fatal(err)
	}
	if len(diagnostics) != 2 || diagnostics[0].Line != 5 || diagnostics[1].Line != 7 ||
		diagnostics[0].Kind != "filesystem" || diagnostics[1].Kind != "filesystem" ||
		!strings.Contains(diagnostics[1].Message, "literal") {
		t.Fatalf("wrong filesystem diagnostics: %+v", diagnostics)
	}
}

func TestCheckRejectsIndirectFileCallAndDotImport(t *testing.T) {
	source := []byte("package main\nimport . \"os\"\nfunc main() {\n    let read = ReadFile\n    read(\"/outside\")\n}\n")
	diagnostics, err := Check(source, "files.fw", Config{FileRoots: []string{t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	if len(diagnostics) != 1 || diagnostics[0].Kind != "import" || diagnostics[0].Line != 2 {
		t.Fatalf("dot import escaped policy: %+v", diagnostics)
	}
}

func TestParseConfigRejectsUnknownFieldsAndRelativeRoots(t *testing.T) {
	if _, err := ParseConfig([]byte(`{"denyProces":true}`)); err == nil {
		t.Fatal("accepted misspelled policy field")
	}
	if _, err := ParseConfig([]byte(`{"fileRoots":["relative"]}`)); err == nil {
		t.Fatal("accepted relative filesystem root")
	}
	config, err := ParseConfig([]byte(fmt.Sprintf(`{"allowedImports":[],"denyProcess":true,"fileRoots":[%q]}`, t.TempDir())))
	if err != nil || config.AllowedImports == nil || config.FileRoots == nil || !config.DenyProcess {
		t.Fatalf("lost explicit empty allowlist or policy fields: config=%+v err=%v", config, err)
	}
}

func TestParseConfigRejectsNullAndDuplicateRules(t *testing.T) {
	for _, data := range []string{
		`{"denyProcess":true,"denyProcess":false}`,
		`{"allowedImports":null}`,
		`{"fileRoots":null}`,
	} {
		if _, err := ParseConfig([]byte(data)); err == nil {
			t.Fatalf("accepted policy that could silently disable a rule: %s", data)
		}
	}
}

func TestCheckLegacyFileCallAndRawSystemImport(t *testing.T) {
	root := t.TempDir()
	source := []byte(fmt.Sprintf("package main\nimport io \"io/ioutil\"\nfunc main() { io.ReadFile(%q) }\n", filepath.Join(root, "..", "outside")))
	diagnostics, err := Check(source, "legacy.fw", Config{FileRoots: []string{root}})
	if err != nil || len(diagnostics) != 1 || diagnostics[0].Kind != "filesystem" || diagnostics[0].Line != 3 {
		t.Fatalf("legacy file call escaped roots: diagnostics=%+v err=%v", diagnostics, err)
	}
	source = []byte("package main\nimport \"syscall\"\nfunc main() { syscall.Getpid() }\n")
	diagnostics, err = Check(source, "raw.fw", Config{FileRoots: []string{root}})
	if err != nil || len(diagnostics) != 1 || diagnostics[0].Kind != "filesystem" || diagnostics[0].Line != 2 {
		t.Fatalf("raw system import escaped roots: diagnostics=%+v err=%v", diagnostics, err)
	}
	diagnostics, err = Check(source, "raw.fw", Config{DenyNetwork: true})
	if err != nil || len(diagnostics) != 1 || diagnostics[0].Kind != "network" || diagnostics[0].Line != 2 {
		t.Fatalf("raw system import escaped network rule: diagnostics=%+v err=%v", diagnostics, err)
	}
}

func TestCheckWithoutRestrictionsAllowsSource(t *testing.T) {
	source := []byte("package main\nimport \"os/exec\"\nfunc main() { exec.Command(\"sh\") }\n")
	diagnostics, err := Check(source, "agent.fw", Config{})
	if err != nil || len(diagnostics) != 0 {
		t.Fatalf("zero policy restricted source: diagnostics=%+v err=%v", diagnostics, err)
	}
}

func TestCheckProcessEntrypointsAndImportFallback(t *testing.T) {
	for _, test := range []struct {
		name   string
		source string
		line   int
	}{
		{"os.StartProcess", "package main\nimport \"os\"\nfunc main() { os.StartProcess(\"x\", nil, nil) }\n", 3},
		{"ops.Run", "package main\nimport \"m31labs.dev/ferrous-wheel/ops\"\nfunc main() { ops.Run(nil, ops.Spec{}) }\n", 3},
		{"indirect exec reference", "package main\nimport e \"os/exec\"\nfunc main() { let start = e.Command }\n", 3},
		{"raw syscall import", "package main\nimport \"syscall\"\nfunc main() { syscall.Getpid() }\n", 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			diagnostics, err := Check([]byte(test.source), "agent.fw", Config{DenyProcess: true})
			if err != nil || len(diagnostics) != 1 || diagnostics[0].Kind != "process" || diagnostics[0].Line != test.line {
				t.Fatalf("process entrypoint escaped policy: diagnostics=%+v err=%v", diagnostics, err)
			}
		})
	}
}

func TestCheckFileRootChecksBothRenamePathsAndHelpers(t *testing.T) {
	root := t.TempDir()
	inside := filepath.Join(root, "input")
	outside := filepath.Join(root, "..", "outside")
	for _, test := range []struct {
		name       string
		importLine string
		call       string
	}{
		{"rename destination", `"os"`, fmt.Sprintf("os.Rename(%q, %q)", inside, outside)},
		{"readlink", `"os"`, fmt.Sprintf("os.Readlink(%q)", outside)},
		{"copyfs destination", `"os"`, fmt.Sprintf("os.CopyFS(%q, nil)", outside)},
		{"open in root", `"os"`, fmt.Sprintf("os.OpenInRoot(%q, \"file\")", outside)},
		{"filepath walk", `"path/filepath"`, fmt.Sprintf("filepath.Walk(%q, nil)", outside)},
		{"hostfs root", `"m31labs.dev/ferrous-wheel/hostfs"`, fmt.Sprintf("hostfs.Open(%q)", outside)},
		{"ops append", `"m31labs.dev/ferrous-wheel/ops"`, fmt.Sprintf("ops.AppendFile(%q, nil, 0600)", outside)},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := []byte("package main\nimport " + test.importLine + "\nfunc main() { " + test.call + " }\n")
			diagnostics, err := Check(source, "paths.fw", Config{FileRoots: []string{root}})
			if err != nil || len(diagnostics) != 1 || diagnostics[0].Kind != "filesystem" || diagnostics[0].Line != 3 {
				t.Fatalf("file helper escaped roots: diagnostics=%+v err=%v", diagnostics, err)
			}
		})
	}
}

func TestCheckRejectsBadSourceAndConfig(t *testing.T) {
	if _, err := Check(nil, "", Config{DenyProcess: true}); err == nil {
		t.Fatal("accepted missing source filename")
	}
	if _, err := Check([]byte("package main"), "file.fw", Config{FileRoots: []string{"relative"}}); err == nil {
		t.Fatal("accepted relative root in programmatic policy")
	}
	if _, err := Check([]byte("package main\nfunc main( {\n"), "broken.fw", Config{DenyProcess: true}); err == nil {
		t.Fatal("accepted malformed source")
	}
}

func TestCheckScriptingConstructsAndAutoImports(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(filepath.Dir(root), "outside.txt")
	inside := filepath.Join(root, "ok.txt")

	t.Run("shell command denied by DenyProcess", func(t *testing.T) {
		src := []byte("#!/usr/bin/env ferrous-wheel\nlet out = $`echo hi`?\nfmt.Println(out)\n")
		diags, err := Check(src, "script.fw", Config{DenyProcess: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(diags) != 1 || diags[0].Kind != "process" || diags[0].Line != 2 {
			t.Fatalf("expected process denial on line 2, got %+v", diags)
		}
	})

	t.Run("shell command denied by AllowedImports", func(t *testing.T) {
		src := []byte("let out = $`echo hi`?\nfmt.Println(out)\n")
		diags, err := Check(src, "script.fw", Config{AllowedImports: []string{"fmt"}})
		if err != nil {
			t.Fatal(err)
		}
		if len(diags) != 5 || !strings.Contains(diags[len(diags)-1].Message, "os/exec") {
			t.Fatalf("expected all implicit shell imports to be denied, got %+v", diags)
		}
	})

	t.Run("script auto-imported os/http/exec checked", func(t *testing.T) {
		src := []byte(fmt.Sprintf("let _ = os.ReadFile(%q)\nlet (_, _) = http.Get(\"https://example.test\")\nlet _ = exec.Command(\"sh\")\n", outside))
		diags, err := Check(src, "script.fw", Config{
			DenyProcess: true,
			DenyNetwork: true,
			FileRoots:   []string{root},
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(diags) != 3 {
			t.Fatalf("expected 3 policy diagnostics, got %+v", diags)
		}
		if diags[0].Kind != "filesystem" || diags[1].Kind != "network" || diags[2].Kind != "process" {
			t.Fatalf("unexpected diagnostic kinds: %+v", diags)
		}
	})

	t.Run("script auto-import checked by AllowedImports", func(t *testing.T) {
		src := []byte(fmt.Sprintf("let _ = os.ReadFile(%q)\n", inside))
		diags, err := Check(src, "script.fw", Config{AllowedImports: []string{"fmt"}})
		if err != nil {
			t.Fatal(err)
		}
		if len(diags) != 1 || diags[0].Kind != "import" || !strings.Contains(diags[0].Message, `"os"`) {
			t.Fatalf("expected implicit os import denial, got %+v", diags)
		}
	})

	t.Run("interpolated os call fails closed under FileRoots", func(t *testing.T) {
		src := []byte(fmt.Sprintf("fmt.Println(f\"{os.Getenv(\"HOME\")}\")\n"))
		diags, err := Check(src, "script.fw", Config{FileRoots: []string{root}})
		if err != nil {
			t.Fatal(err)
		}
		if len(diags) != 1 || diags[0].Kind != "filesystem" {
			t.Fatalf("expected interpolated filesystem denial, got %+v", diags)
		}
	})

	t.Run("mmap_block checked against FileRoots and AllowedImports", func(t *testing.T) {
		src := []byte(fmt.Sprintf("package main\nfunc main() {\n\tmmap file %q as data []byte {\n\t\t_ = data\n\t}\n}\n", outside))
		diags, err := Check(src, "mmap.fw", Config{FileRoots: []string{root}})
		if err != nil {
			t.Fatal(err)
		}
		var sawPath, sawSyscall bool
		for _, d := range diags {
			if d.Kind == "filesystem" && strings.Contains(d.Message, "outside allowed roots") {
				sawPath = true
			}
			if d.Kind == "filesystem" && strings.Contains(d.Message, `"syscall"`) {
				sawSyscall = true
			}
		}
		if !sawPath || !sawSyscall {
			t.Fatalf("expected outside path and raw syscall denial for mmap, got %+v", diags)
		}

		insideSrc := []byte(fmt.Sprintf("package main\nfunc main() {\n\tmmap file %q as data []byte {\n\t\t_ = data\n\t}\n}\n", inside))
		diags, err = Check(insideSrc, "mmap.fw", Config{FileRoots: []string{root}})
		if err != nil {
			t.Fatal(err)
		}
		if len(diags) != 1 || diags[0].Kind != "filesystem" || !strings.Contains(diags[0].Message, `"syscall"`) {
			t.Fatalf("expected raw syscall denial for inside mmap under FileRoots, got %+v", diags)
		}
		diags, err = Check(insideSrc, "mmap.fw", Config{DenyProcess: true})
		if err != nil || len(diags) != 1 || diags[0].Kind != "process" {
			t.Fatalf("expected DenyProcess to reject implicit syscall from mmap, got diags=%+v err=%v", diags, err)
		}
	})

	t.Run("script auto-import web denied by DenyNetwork", func(t *testing.T) {
		src := []byte("let app = web.New()\nlet _ = app\n")
		diags, err := Check(src, "web_script.fw", Config{DenyNetwork: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(diags) != 1 || diags[0].Kind != "network" || diags[0].Line != 1 {
			t.Fatalf("expected network denial on line 1, got %+v", diags)
		}
	})

	t.Run("shell command pipeline denied by DenyProcess", func(t *testing.T) {
		src := []byte("let out = ($`echo a` | $`cat`)?\n_ = out\n")
		diags, err := Check(src, "pipe.fw", Config{DenyProcess: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(diags) != 2 || diags[0].Kind != "process" || diags[1].Kind != "process" {
			t.Fatalf("expected 2 process denials on command pipeline stages, got %+v", diags)
		}
	})

	t.Run("hardening regressions", func(t *testing.T) {
		// 1. fstring interpolation with explicit exec import is checked.
		srcExec := []byte("package main\nimport \"os/exec\"\nfunc main() { _ = f\"{exec.Command(\\\"sh\\\")}\" }\n")
		diags, err := Check(srcExec, "interp.fw", Config{DenyProcess: true})
		if err != nil || len(diags) != 1 || diags[0].Kind != "process" || !strings.Contains(diags[0].Message, "exec.Command") {
			t.Fatalf("expected interpolated exec.Command denied, got diags=%+v err=%v", diags, err)
		}

		// 2. Interpolated exec auto-import denied by DenyProcess even without explicit import.
		srcAutoExec := []byte("let _ = f\"{exec.Command(\\\"sh\\\")}\"\n")
		diags, err = Check(srcAutoExec, "autointerp.fw", Config{DenyProcess: true})
		if err != nil || len(diags) == 0 || diags[0].Kind != "process" {
			t.Fatalf("expected interpolated auto exec denied by DenyProcess, got diags=%+v err=%v", diags, err)
		}

		// 3. ops.Output and ops.JSON denied by DenyProcess.
		for _, method := range []string{"Output", "JSON"} {
			srcOps := []byte(fmt.Sprintf("package main\nimport \"m31labs.dev/ferrous-wheel/ops\"\nfunc main() { ops.%s(\"id\") }\n", method))
			diags, err = Check(srcOps, "ops.fw", Config{DenyProcess: true})
			if err != nil || len(diags) != 1 || diags[0].Kind != "process" {
				t.Fatalf("expected ops.%s denied, got diags=%+v err=%v", method, diags, err)
			}
		}

		// 4. plugin and runtime/cgo denied as raw/process imports; net/textproto denied by DenyNetwork.
		for _, imp := range []string{"plugin", "runtime/cgo"} {
			srcImp := []byte(fmt.Sprintf("package main\nimport _ %q\nfunc main() {}\n", imp))
			diags, err = Check(srcImp, "imp.fw", Config{FileRoots: []string{root}})
			if err != nil || len(diags) != 1 || diags[0].Kind != "filesystem" {
				t.Fatalf("expected %s denied under FileRoots, got diags=%+v err=%v", imp, diags, err)
			}
			diags, err = Check(srcImp, "imp.fw", Config{DenyProcess: true})
			if err != nil || len(diags) != 1 || diags[0].Kind != "process" {
				t.Fatalf("expected %s denied under DenyProcess, got diags=%+v err=%v", imp, diags, err)
			}
		}
		srcTP := []byte("package main\nimport _ \"net/textproto\"\nfunc main() {}\n")
		diags, err = Check(srcTP, "tp.fw", Config{DenyNetwork: true})
		if err != nil || len(diags) != 1 || diags[0].Kind != "network" {
			t.Fatalf("expected net/textproto denied, got diags=%+v err=%v", diags, err)
		}

		// 5. http.Dir and http.ServeFile checked against FileRoots.
		srcHTTP := []byte(fmt.Sprintf("package main\nimport \"net/http\"\nfunc main() {\n\t_ = http.Dir(%q)\n\thttp.ServeFile(nil, nil, %q)\n}\n", outside, outside))
		diags, err = Check(srcHTTP, "http.fw", Config{FileRoots: []string{root}})
		if err != nil || len(diags) != 2 || diags[0].Kind != "filesystem" || diags[1].Kind != "filesystem" {
			t.Fatalf("expected http.Dir and http.ServeFile denied, got diags=%+v err=%v", diags, err)
		}

		// 6. Non-clean literal path inside root is rejected.
		dirty := root + string(filepath.Separator) + "sub" + string(filepath.Separator) + ".." + string(filepath.Separator) + "ok.txt"
		srcDirty := []byte(fmt.Sprintf("package main\nimport \"os\"\nfunc main() { os.ReadFile(%q) }\n", dirty))
		diags, err = Check(srcDirty, "dirty.fw", Config{FileRoots: []string{root}})
		if err != nil || len(diags) != 1 || !strings.Contains(diags[0].Message, "clean") {
			t.Fatalf("expected non-clean literal path rejected, got diags=%+v err=%v", diags, err)
		}

		// 7. //go:linkname and //go:embed rejected.
		srcLink := []byte("package main\n//go:linkname evil runtime.exit\nfunc main() {}\n")
		diags, err = Check(srcLink, "link.fw", Config{DenyProcess: true})
		if err != nil || len(diags) != 1 || !strings.Contains(diags[0].Message, "linkname") {
			t.Fatalf("expected //go:linkname rejected, got diags=%+v err=%v", diags, err)
		}
		srcEmbed := []byte("package main\n//go:embed secret.txt\nfunc main() {}\n")
		diags, err = Check(srcEmbed, "embed.fw", Config{FileRoots: []string{root}})
		if err != nil || len(diags) != 1 || !strings.Contains(diags[0].Message, "embed") {
			t.Fatalf("expected //go:embed rejected under FileRoots, got diags=%+v err=%v", diags, err)
		}

		// 8. Method-based web router .Static(...) checked against FileRoots.
		srcStatic := []byte(fmt.Sprintf("package main\nimport \"m31labs.dev/ferrous-wheel/web\"\nfunc main() {\n\tapp := web.New()\n\tapp.Static(\"/assets\", %q)\n}\n", outside))
		diags, err = Check(srcStatic, "static.fw", Config{FileRoots: []string{root}})
		if err != nil || len(diags) != 1 || diags[0].Kind != "filesystem" {
			t.Fatalf("expected app.Static outside root rejected, got diags=%+v err=%v", diags, err)
		}

		// 9. Implicit construct import prevents unimported syscall.Exec inside mmap_block.
		srcMmapCall := []byte(fmt.Sprintf("package main\nfunc main() {\n\tmmap file %q as data []byte {\n\t\tsyscall.Exec(\"/bin/sh\", nil, nil)\n\t}\n}\n", inside))
		diags, err = Check(srcMmapCall, "mmap_exec.fw", Config{DenyProcess: true})
		if err != nil || len(diags) == 0 || diags[0].Kind != "process" {
			t.Fatalf("expected syscall.Exec inside mmap_block denied, got diags=%+v err=%v", diags, err)
		}

		// 10. Implicit fmt and os imports from fn main() -> error checked against AllowedImports.
		srcFallible := []byte("package main\nfn main() -> error { return nil }\n")
		diags, err = Check(srcFallible, "fallible.fw", Config{AllowedImports: []string{}})
		if err != nil || len(diags) != 2 {
			t.Fatalf("expected implicit fmt and os imports from fn main() -> error checked, got diags=%+v err=%v", diags, err)
		}
	})
}

func ExampleCheck() {
	source := []byte("package main\nimport \"os/exec\"\nfunc main() {\n    exec.Command(\"sh\")\n}\n")
	diagnostics, err := Check(source, "agent.fw", Config{DenyProcess: true})
	if err != nil {
		panic(err)
	}
	fmt.Println(diagnostics[0])
	// Output: agent.fw:4:5: policy: process call exec.Command is denied
}
