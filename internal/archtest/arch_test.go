// Package archtest_test verifies cross-cutting architectural invariants from
// ARCHITECTURE.md that static import rules alone cannot express.
package archtest_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	notifybuiltin "github.com/Zeptiny/Syncr/internal/adapters/notify/builtin"
	"github.com/Zeptiny/Syncr/internal/backend/builtin"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func walkGoFiles(t *testing.T, root string, includeTests bool, fn func(rel string, abs string)) {
	t.Helper()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "node_modules" || name == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		if !includeTests && strings.HasSuffix(p, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		fn(filepath.ToSlash(rel), p)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
}

// TestNoNolintDepguard enforces that layering rules are never suppressed with
// //nolint:depguard anywhere in cmd/ or internal/.
func TestNoNolintDepguard(t *testing.T) {
	root := repoRoot(t)
	re := regexp.MustCompile(`//\s*nolint:[^\n]*depguard`)
	for _, dir := range []string{"cmd", "internal"} {
		walkGoFiles(t, filepath.Join(root, dir), true, func(rel, abs string) {
			if strings.HasPrefix(dir+"/"+rel, "internal/archtest/") {
				return
			}
			data, err := os.ReadFile(abs)
			if err != nil {
				t.Fatalf("read %s: %v", abs, err)
			}
			if re.Match(data) {
				t.Errorf("%s/%s suppresses depguard with nolint", dir, rel)
			}
		})
	}
}

// TestNoAmbientTimeNowInAppAndController ensures use cases and controller
// subsystems take injected clocks rather than calling time.Now() directly.
// Assigning the function value `time.Now` as a default option is permitted.
func TestNoAmbientTimeNowInAppAndController(t *testing.T) {
	root := repoRoot(t)
	fset := token.NewFileSet()
	for _, dir := range []string{"internal/app", "internal/controller"} {
		walkGoFiles(t, filepath.Join(root, dir), false, func(rel, abs string) {
			f, err := parser.ParseFile(fset, abs, nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", abs, err)
			}
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				pkg, ok := sel.X.(*ast.Ident)
				if ok && pkg.Name == "time" && sel.Sel.Name == "Now" {
					pos := fset.Position(call.Pos())
					t.Errorf("%s/%s:%d calls ambient time.Now(); inject a clock instead", dir, rel, pos.Line)
				}
				return true
			})
		})
	}
}

// TestNoEnvLookupOutsideCmd ensures production code outside cmd/ does not read
// process environment variables directly, except for the documented injectable
// default factories in worker/paths, worker/proc and worker/service.
func TestNoEnvLookupOutsideCmd(t *testing.T) {
	root := repoRoot(t)
	allow := map[string]bool{
		"internal/worker/paths/paths.go":     true,
		"internal/worker/proc/proc.go":       true,
		"internal/worker/service/manager.go": true,
	}
	banned := map[string]bool{
		"Getenv":    true,
		"LookupEnv": true,
		"Environ":   true,
	}
	fset := token.NewFileSet()
	walkGoFiles(t, filepath.Join(root, "internal"), false, func(rel, abs string) {
		fullRel := "internal/" + rel
		// ftptest is a test-support package (enforced by depguard).
		if strings.HasPrefix(fullRel, "internal/worker/ftptest/") || allow[fullRel] {
			return
		}
		f, err := parser.ParseFile(fset, abs, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", abs, err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkg, ok := sel.X.(*ast.Ident)
			if ok && pkg.Name == "os" && banned[sel.Sel.Name] {
				pos := fset.Position(sel.Pos())
				t.Errorf("%s:%d references os.%s; read env in cmd/ and inject via config/constructors", fullRel, pos.Line, sel.Sel.Name)
			}
			return true
		})
	})
}

// TestStorePortCoverageInStoretest verifies that every method declared on an
// internal/app/* *Repository port interface is exercised in
// internal/adapters/storetest.
func TestStorePortCoverageInStoretest(t *testing.T) {
	root := repoRoot(t)

	// Collect all method names referenced in internal/adapters/storetest/*.go.
	storetestRefs := make(map[string]bool)
	fset := token.NewFileSet()
	walkGoFiles(t, filepath.Join(root, "internal/adapters/storetest"), true, func(_, abs string) {
		f, err := parser.ParseFile(fset, abs, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", abs, err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				storetestRefs[sel.Sel.Name] = true
			}
			return true
		})
	})

	// Parse every *Repository interface in internal/app/* (non-test).
	walkGoFiles(t, filepath.Join(root, "internal/app"), false, func(rel, abs string) {
		f, err := parser.ParseFile(fset, abs, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", abs, err)
		}
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok || !strings.HasSuffix(ts.Name.Name, "Repository") {
					continue
				}
				iface, ok := ts.Type.(*ast.InterfaceType)
				if !ok {
					continue
				}
				for _, field := range iface.Methods.List {
					for _, name := range field.Names {
						if !storetestRefs[name.Name] {
							t.Errorf("internal/app/%s: %s.%s is not referenced in internal/adapters/storetest", rel, ts.Name.Name, name.Name)
						}
					}
				}
			}
		}
	})
}

// TestGoWebRegistryParity ensures every built-in Go backend type and
// notification channel has its matching frontend help/icon registration.
func TestGoWebRegistryParity(t *testing.T) {
	root := repoRoot(t)

	readMapKeys := func(relPath string) map[string]bool {
		data, err := os.ReadFile(filepath.Join(root, relPath))
		if err != nil {
			t.Fatalf("read %s: %v", relPath, err)
		}
		keys := make(map[string]bool)
		// Matches object literal property keys like `  s3: ...` or `  "s3": ...`.
		re := regexp.MustCompile(`(?m)^\s*["']?([a-z][a-z0-9_]*)["']?\s*:`)
		for _, m := range re.FindAllStringSubmatch(string(data), -1) {
			keys[m[1]] = true
		}
		return keys
	}

	remoteHelp := readMapKeys("web/src/features/remotes/remote-type-help.ts")
	backendIcons := readMapKeys("web/src/features/remotes/backend-icon.tsx")
	for _, bt := range builtin.Types() {
		id := bt.ID()
		if !remoteHelp[id] {
			t.Errorf("backend %q missing from web/src/features/remotes/remote-type-help.ts", id)
		}
		if !backendIcons[id] {
			t.Errorf("backend %q missing from web/src/features/remotes/backend-icon.tsx", id)
		}
	}

	channelHelp := readMapKeys("web/src/features/notifications/channel-help.ts")
	for _, ch := range notifybuiltin.Channels(notifybuiltin.Deps{}) {
		id := ch.ID()
		if !channelHelp[id] {
			t.Errorf("notification channel %q missing from web/src/features/notifications/channel-help.ts", id)
		}
	}
}

// TestArchitectureDocPathsExist verifies that every backticked repository path
// referenced in ARCHITECTURE.md resolves to a real file or directory on disk.
func TestArchitectureDocPathsExist(t *testing.T) {
	root := repoRoot(t)
	data, err := os.ReadFile(filepath.Join(root, "ARCHITECTURE.md"))
	if err != nil {
		t.Fatalf("read ARCHITECTURE.md: %v", err)
	}

	prefixes := []string{"cmd/", "internal/", "web/", "proto/", "docs/", "gen/"}
	exactFiles := map[string]bool{
		".golangci.yml": true,
		"buf.yaml":      true,
	}

	re := regexp.MustCompile("`([^`\n]+)`")
	checked := 0
	for _, m := range re.FindAllStringSubmatch(string(data), -1) {
		raw := strings.TrimSpace(m[1])
		// Skip commands or prose containing spaces.
		if strings.ContainsAny(raw, " \t") {
			continue
		}
		// Strip symbol suffix (file.go:Symbol) or anchor (file.md#section).
		candidate := raw
		if i := strings.IndexAny(candidate, ":#"); i >= 0 {
			candidate = candidate[:i]
		}
		// Skip patterns/placeholders like internal/app/* or <type>.
		if strings.ContainsAny(candidate, "*<>{}$") {
			continue
		}

		isRepoPath := exactFiles[candidate]
		for _, p := range prefixes {
			if strings.HasPrefix(candidate, p) {
				isRepoPath = true
				break
			}
		}
		if !isRepoPath {
			continue
		}
		checked++
		if _, err := os.Stat(filepath.Join(root, candidate)); err != nil {
			t.Errorf("ARCHITECTURE.md references missing path %q (from %q): %v", candidate, raw, err)
		}
	}
	if checked < 20 {
		t.Errorf("expected to verify at least 20 repo paths in ARCHITECTURE.md, checked %d", checked)
	}
}
