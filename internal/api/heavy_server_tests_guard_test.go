// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// TestHeavyServerTestTableMatchesTheCallers keeps heavyServerTests and the tests that call parallelUnlessRace in step:
// a caller missing from the table would silently stay serial under race, and a table entry without a caller would
// run some other test in its place.
func TestHeavyServerTestTableMatchesTheCallers(t *testing.T) {
	callers := heavyServerTestCallers(t)
	listed := make(map[string]bool, len(heavyServerTests))
	for _, tt := range heavyServerTests {
		if listed[tt.name] {
			t.Errorf("the heavy test table lists %s twice", tt.name)
			continue
		}
		listed[tt.name] = true
		fnName := runtime.FuncForPC(reflect.ValueOf(tt.fn).Pointer()).Name()
		if !strings.HasSuffix(fnName, "."+tt.name) {
			t.Errorf("the heavy test table entry %s runs %s", tt.name, fnName)
		}
	}
	for name := range callers {
		if !listed[name] {
			t.Errorf("the heavy test table is missing %s, which calls parallelUnlessRace", name)
		}
	}
	for name := range listed {
		if !callers[name] {
			t.Errorf("the heavy test table lists %s, which does not call parallelUnlessRace", name)
		}
	}
}

// heavyServerTestCallers returns the functions in this package's test files, as built for this platform, whose body
// calls parallelUnlessRace.
func heavyServerTestCallers(t *testing.T) map[string]bool {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("reading the package directory: %v", err)
	}
	fset := token.NewFileSet()
	callers := make(map[string]bool)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, "_test.go") {
			continue
		}
		built, err := build.Default.MatchFile(".", name)
		if err != nil {
			t.Fatalf("matching build constraints of %s: %v", name, err)
		}
		if !built {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(".", name), nil, 0)
		if err != nil {
			t.Fatalf("parsing %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			if callsParallelUnlessRace(fn.Body) {
				callers[fn.Name.Name] = true
			}
		}
	}
	return callers
}

func callsParallelUnlessRace(body *ast.BlockStmt) bool {
	called := false
	ast.Inspect(body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		if name, ok := call.Fun.(*ast.Ident); ok && name.Name == "parallelUnlessRace" {
			called = true
		}
		return true
	})
	return called
}
