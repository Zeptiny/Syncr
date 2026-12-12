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
	"slices"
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

// ambientClockAllowed are the functions of internal/app and
// internal/controller that may read the wall clock, with why: a context's
// deadline is wall-clock time, so comparing with it through an injected
// (possibly fake) clock would be wrong.
var ambientClockAllowed = map[string]string{
	"internal/controller/dispatch/probe.go:deadlineReached": "compares a context deadline (wall-clock time)",
}

// TestNoAmbientTimeNowInAppAndController ensures use cases and controller
// subsystems take injected clocks rather than reading the wall clock
// directly (time.Now, time.Since, time.Until). Assigning the function value
// `time.Now` as a default option is permitted.
func TestNoAmbientTimeNowInAppAndController(t *testing.T) {
	root := repoRoot(t)
	fset := token.NewFileSet()
	ambient := map[string]bool{"Now": true, "Since": true, "Until": true}
	for _, dir := range []string{"internal/app", "internal/controller"} {
		walkGoFiles(t, filepath.Join(root, dir), false, func(rel, abs string) {
			f, err := parser.ParseFile(fset, abs, nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", abs, err)
			}
			file := dir + "/" + rel
			for _, decl := range f.Decls {
				scope := ""
				if fn, ok := decl.(*ast.FuncDecl); ok {
					scope = fn.Name.Name
				}
				if _, ok := ambientClockAllowed[file+":"+scope]; ok && scope != "" {
					continue
				}
				ast.Inspect(decl, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					sel, ok := call.Fun.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					pkg, ok := sel.X.(*ast.Ident)
					if ok && pkg.Name == "time" && ambient[sel.Sel.Name] {
						pos := fset.Position(call.Pos())
						t.Errorf("%s:%d calls ambient time.%s(); inject a clock instead", file, pos.Line, sel.Sel.Name)
					}
					return true
				})
			}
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

	remoteHelp := objectKeys(t, root, "web/src/features/remotes/remote-type-help.ts", "remoteTypeHelp")
	backendIcons := objectKeys(t, root, "web/src/features/remotes/backend-icon.tsx", "icons")
	for _, bt := range builtin.Types() {
		id := bt.ID()
		if !remoteHelp[id] {
			t.Errorf("backend %q missing from web/src/features/remotes/remote-type-help.ts", id)
		}
		if !backendIcons[id] {
			t.Errorf("backend %q missing from web/src/features/remotes/backend-icon.tsx", id)
		}
	}

	channelHelp := objectKeys(t, root, "web/src/features/notifications/channel-help.ts", "channelHelp")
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
	// Build output exists only after a build: go test runs without it.
	buildOutputs := []string{"web/dist"}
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
		if !isRepoPath || slices.ContainsFunc(buildOutputs, func(b string) bool {
			return candidate == b || strings.HasPrefix(candidate, b+"/")
		}) {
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

// keyPattern matches the key of one object literal entry: an identifier or
// a quoted name, then a colon.
var keyPattern = regexp.MustCompile(`^\s*["']?([A-Za-z_$][\w$-]*)["']?\s*:`)

// objectKeys returns the keys of the object literal assigned to the
// constant name in the TypeScript file relPath: its own top-level entries
// only, so a key nested in a value, or written elsewhere in the file, does
// not count. Strings and comments are skipped.
func objectKeys(t *testing.T, root, relPath, name string) map[string]bool {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, relPath))
	if err != nil {
		t.Fatalf("read %s: %v", relPath, err)
	}
	src := string(data)
	decl := regexp.MustCompile(`(?m)^(?:export\s+)?const\s+` + regexp.QuoteMeta(name) + `\b[^=]*=\s*\{`)
	loc := decl.FindStringIndex(src)
	if loc == nil {
		t.Fatalf("%s: no object literal assigned to const %s", relPath, name)
	}
	body := src[loc[1]:]
	keys := map[string]bool{}
	var entry strings.Builder
	flush := func() {
		if m := keyPattern.FindStringSubmatch(entry.String()); m != nil {
			keys[m[1]] = true
		}
		entry.Reset()
	}
	depth := 0
	for i := 0; i < len(body); i++ {
		c := body[i]
		switch {
		case c == '"' || c == '\'' || c == '`':
			// A string: copied whole, escapes included.
			j := i + 1
			for ; j < len(body) && body[j] != c; j++ {
				if body[j] == '\\' {
					j++
				}
			}
			entry.WriteString(body[i:min(j+1, len(body))])
			i = j
			continue
		case c == '/' && strings.HasPrefix(body[i:], "//"):
			i += strings.IndexByte(body[i:]+"\n", '\n')
			continue
		case c == '/' && strings.HasPrefix(body[i:], "/*"):
			end := strings.Index(body[i+2:], "*/")
			if end < 0 {
				break
			}
			i += end + 3
			continue
		case c == '(' || c == '[' || c == '{':
			depth++
		case c == ')' || c == ']':
			depth--
		case c == '}':
			if depth == 0 {
				flush()
				return keys
			}
			depth--
		case c == ',' && depth == 0:
			flush()
			continue
		}
		entry.WriteByte(c)
	}
	t.Fatalf("%s: the object literal of %s does not end", relPath, name)
	return nil
}

// TestObjectKeys: only the named object's own active entries count, not a
// commented-out entry, a nested key, a key in a string, or another object.
func TestObjectKeys(t *testing.T) {
	root := t.TempDir()
	src := `import { x } from "y";

const other = { s3: 1 };

/** icons maps a backend to its icon. */
const icons: Record<string, LucideIcon> = {
  b2: Cloud, // "s3: is not a key" in a comment
  /* s3: Database, */
  // gcs: Cloud,
  "azure-blob": Box,
  sftp: { nested: Server, ftp: Server },
  webdav: pick("smb: Folder", 'it\'s'),
  local: HardDrive,
};

const after = { smb: 1 };
`
	if err := os.WriteFile(filepath.Join(root, "icons.tsx"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	got := objectKeys(t, root, "icons.tsx", "icons")
	want := map[string]bool{"b2": true, "azure-blob": true, "sftp": true, "webdav": true, "local": true}
	if len(got) != len(want) {
		t.Errorf("keys = %v, want %v", got, want)
	}
	for k := range want {
		if !got[k] {
			t.Errorf("keys = %v, missing %q", got, k)
		}
	}
}
