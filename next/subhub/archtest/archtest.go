// Package archtest checks the structure of a Go module from one of its tests: the size of files, structs and nested
// blocks, which package may import which, and who may open connections or start processes. Only _test.go files may
// import it.
package archtest

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The limits of production files.
const (
	MaxFileLines    = 380
	MaxStructFields = 32
	MaxNesting      = 3
)

// Module describes the module of the current directory.
type Module struct {
	ImportPrefix string // import path of the module with a trailing slash
	SharedPrefix string // the same of the shared core; empty for the core itself
	// Layers is the allowlist of imports within the module and Shared the one of imports from the shared core, by
	// package path below the prefix. Every package with internal imports must be in Layers. A path that ends in "/**"
	// stands for all packages below it.
	Layers map[string][]string
	Shared map[string][]string
	// Facades are packages whose subpackages only they and their subpackages may import, tests included.
	Facades []string
	// TestOnly are the import paths of test support, with the packages below them. Only _test.go files and other test
	// support may import it.
	TestOnly []string
	SkipDirs []string       // names of further directories without Go code of this module
	FileMax  map[string]int // stricter line limits by package
}

var skippedDirs = []string{"node_modules", "web", "dist", "vendor", "testdata"}

// File is one Go file of the module.
type File struct {
	Path string // relative, with slashes
	Pkg  string // directory of Path
	Test bool
	Src  []byte
	AST  *ast.File

	fset *token.FileSet
}

// Walk visits every Go file of the module.
func (m Module) Walk(t *testing.T, visit func(f File)) {
	t.Helper()
	fset := token.NewFileSet()
	checked := 0
	err := filepath.WalkDir(".", func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if name != "." && (strings.HasPrefix(name, ".") || slices.Contains(skippedDirs, name) || slices.Contains(m.SkipDirs, name)) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(file, ".go") {
			return nil
		}
		src, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		af, err := parser.ParseFile(fset, file, src, 0)
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(file)
		f := File{Path: rel, Pkg: path.Dir(rel), Test: strings.HasSuffix(rel, "_test.go"), Src: src, AST: af, fset: fset}
		if !f.Test {
			checked++
		}
		visit(f)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked == 0 {
		t.Fatal("the architecture guard inspected no production file")
	}
}

// CheckStructure reports everything that breaks the limits or the layers.
func (m Module) CheckStructure(t *testing.T) {
	t.Helper()
	graph := make(map[string][]string)
	m.Walk(t, func(f File) {
		for _, violation := range m.importViolations(f) {
			t.Errorf("%s %s", f.Path, violation)
		}
		if f.Test {
			return
		}
		limit := MaxFileLines
		if own, ok := m.FileMax[f.Pkg]; ok {
			limit = own
		}
		if lines := countLines(f.Src); lines > limit {
			t.Errorf("%s has %d lines (must be <= %d)", f.Path, lines, limit)
		}
		for _, violation := range shapeViolations(f.fset, f.AST) {
			t.Errorf("%s:%s", f.Path, violation)
		}
		for _, dep := range f.imports() {
			if own, ok := strings.CutPrefix(dep, m.ImportPrefix); ok && own != f.Pkg {
				graph[f.Pkg] = append(graph[f.Pkg], own)
			}
		}
	})
	if cycle := findCycle(graph); cycle != nil {
		t.Errorf("import cycle: %s", strings.Join(cycle, " -> "))
	}
}

func (f File) imports() []string {
	out := make([]string, 0, len(f.AST.Imports))
	for _, imp := range f.AST.Imports {
		if dep, err := strconv.Unquote(imp.Path.Value); err == nil {
			out = append(out, dep)
		}
	}
	return out
}

func (m Module) importViolations(f File) []string {
	var out []string
	for _, dep := range f.imports() {
		own, internal := strings.CutPrefix(dep, m.ImportPrefix)
		for _, facade := range m.Facades {
			if internal && within(own, facade) && own != facade && !within(f.Pkg, facade) {
				out = append(out, "imports "+own+" directly; use "+facade)
			}
		}
		if f.Test || own == f.Pkg {
			continue
		}
		if m.testSupport(dep) && !m.testSupport(m.ImportPrefix+f.Pkg) {
			out = append(out, "imports the test support "+dep+"; only _test.go files may")
		}
		shared, isShared := "", false
		if m.SharedPrefix != "" {
			shared, isShared = strings.CutPrefix(dep, m.SharedPrefix)
		}
		switch {
		case internal:
			out = append(out, layerViolation(m.Layers, f.Pkg, own)...)
		case isShared:
			out = append(out, layerViolation(m.Shared, f.Pkg, shared)...)
		}
	}
	return out
}

func (m Module) testSupport(importPath string) bool {
	return slices.ContainsFunc(m.TestOnly, func(stub string) bool { return within(importPath, stub) })
}

func within(pkg, root string) bool { return pkg == root || strings.HasPrefix(pkg, root+"/") }

func matches(pattern, pkg string) bool {
	root, wild := strings.CutSuffix(pattern, "/**")
	if wild {
		return strings.HasPrefix(pkg, root+"/")
	}
	return pattern == pkg
}

func layerViolation(layers map[string][]string, pkg, dep string) []string {
	allowed, known := layers[pkg]
	for pattern, deps := range layers {
		if !known && matches(pattern, pkg) {
			allowed, known = deps, true
		}
	}
	if !known {
		return []string{"imports " + dep + ", but package " + pkg + " is not registered in the architecture guard"}
	}
	if slices.ContainsFunc(allowed, func(pattern string) bool { return matches(pattern, dep) }) {
		return nil
	}
	return []string{"imports " + dep + ", allowed are " + strings.Join(allowed, ", ")}
}

// findCycle returns the packages of an import cycle, or nil.
func findCycle(graph map[string][]string) []string {
	done := make(map[string]bool, len(graph))
	var visit func(pkg string, stack []string) []string
	visit = func(pkg string, stack []string) []string {
		if i := slices.Index(stack, pkg); i >= 0 {
			return append(slices.Clone(stack[i:]), pkg)
		}
		if done[pkg] {
			return nil
		}
		for _, dep := range graph[pkg] {
			if cycle := visit(dep, append(slices.Clone(stack), pkg)); cycle != nil {
				return cycle
			}
		}
		done[pkg] = true
		return nil
	}
	for pkg := range graph {
		if cycle := visit(pkg, nil); cycle != nil {
			return cycle
		}
	}
	return nil
}

func countLines(src []byte) int {
	trimmed := bytes.TrimRight(src, "\r\n")
	if len(trimmed) == 0 {
		return 0
	}
	return bytes.Count(trimmed, []byte{'\n'}) + 1
}
