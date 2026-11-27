package grpcgen

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"path/filepath"
)

// constructibleTypes is the set of struct types in one Go package that
// also have a package-level New<Type> function, i.e. the types a
// constructor-kind server can instantiate.
//
// Example: constructibleTypes{"Settings": {}} for jni/provider/settings.
type constructibleTypes map[string]struct{}

// loadConstructibleTypes resolves goImport through the module graph of the
// working directory (go.mod and go.work, as the build compiling the
// generated code resolves it) and returns its constructible struct types.
// It replaced a guess at GOPATH and sibling checkout paths, which silently
// found nothing when the jni module lived elsewhere (e.g. a go.work
// replacement) and so dropped every constructor-kind server.
//
// Example: types, err := loadConstructibleTypes("github.com/AndroidGoLab/jni/provider/settings").
func loadConstructibleTypes(goImport string) (constructibleTypes, error) {
	ctx := build.Default
	// The typed jni packages may hold cgo files; their declarations count
	// whether or not this generator itself runs with cgo.
	ctx.CgoEnabled = true
	pkg, err := ctx.Import(goImport, ".", 0)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", goImport, err)
	}

	structs := map[string]bool{}
	funcs := map[string]bool{}
	fset := token.NewFileSet()
	for _, name := range append(append([]string(nil), pkg.GoFiles...), pkg.CgoFiles...) {
		file, err := parser.ParseFile(fset, filepath.Join(pkg.Dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", name, err)
		}
		collectTopLevelDecls(file, structs, funcs)
	}

	types := constructibleTypes{}
	for name := range structs {
		if funcs["New"+name] {
			types[name] = struct{}{}
		}
	}
	return types, nil
}

// collectTopLevelDecls adds file's struct type names to structs and its
// package-level (receiver-less) function names to funcs.
//
// Example: collectTopLevelDecls(file, structs, funcs) for each parsed file.
func collectTopLevelDecls(
	file *ast.File,
	structs map[string]bool,
	funcs map[string]bool,
) {
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil {
				funcs[d.Name.Name] = true
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				if _, isStruct := ts.Type.(*ast.StructType); isStruct {
					structs[ts.Name.Name] = true
				}
			}
		}
	}
}
