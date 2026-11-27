package grpcgen

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"path"
	"strconv"
)

// pruneUnusedImports removes imports that src never references through a
// selector (pkg.Name). Generated files reference every import that way,
// so this drops exactly the packages a template imports for method shapes
// the file does not contain.
//
// Example: a server whose methods all return errors without a prefix
// loses the "fmt" import the template always emits.
func pruneUnusedImports(src []byte) ([]byte, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "", src, parser.ParseComments)
	if err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	used := selectorPackages(file)
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.IMPORT {
			continue
		}
		kept := gen.Specs[:0]
		for _, spec := range gen.Specs {
			name, err := importName(spec.(*ast.ImportSpec))
			if err != nil {
				return nil, err
			}
			if used[name] {
				kept = append(kept, spec)
			}
		}
		gen.Specs = kept
	}
	var buf bytes.Buffer
	if err := format.Node(&buf, fset, file); err != nil {
		return nil, fmt.Errorf("print: %w", err)
	}
	return buf.Bytes(), nil
}

// selectorPackages returns the identifiers used as the X of a selector
// expression, which include every referenced package name.
//
// Example: a file calling jnistatus.FromError yields "jnistatus".
func selectorPackages(file *ast.File) map[string]bool {
	used := make(map[string]bool)
	ast.Inspect(file,
		// collect records the identifier qualifying each selector.
		//
		// Example: status.Errorf records "status".
		func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if id, ok := sel.X.(*ast.Ident); ok {
				used[id.Name] = true
			}
			return true
		},
	)
	return used
}

// importName returns the name an import is referenced by: its explicit
// name, or the last element of its path (the convention every generated
// import follows).
//
// Example: `pb "x/proto/battery"` yields "pb"; "google.golang.org/grpc/codes"
// yields "codes".
func importName(spec *ast.ImportSpec) (string, error) {
	if spec.Name != nil {
		return spec.Name.Name, nil
	}
	p, err := strconv.Unquote(spec.Path.Value)
	if err != nil {
		return "", fmt.Errorf("import path %s: %w", spec.Path.Value, err)
	}
	return path.Base(p), nil
}
