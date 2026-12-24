//go:build ignore

// Generate a source inventory without executing a Manager or opening a store.
// A bare call only means the return is ignored. The separate field rows show
// legacy callers checking the most recent result under the same lock.
package main

import (
	"encoding/csv"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func main() {
	if len(os.Args) != 2 {
		panic("provide opening tree")
	}
	out := csv.NewWriter(os.Stdout)
	out.Write([]string{"tree", "file", "line", "function", "member", "access"})
	for _, version := range []struct{ name, root string }{{"old", os.Args[1]}, {"new", "."}} {
		set := token.NewFileSet()
		files, err := filepath.Glob(filepath.Join(version.root, "internal/jobs/*.go"))
		if err != nil || len(files) == 0 {
			panic(fmt.Errorf("jobs files missing: %v", err))
		}
		for _, path := range files {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			file, err := parser.ParseFile(set, path, nil, parser.SkipObjectResolution)
			if err != nil {
				panic(err)
			}
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				var nodes []ast.Node
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					if n == nil {
						nodes = nodes[:len(nodes)-1]
						return true
					}
					nodes = append(nodes, n)
					s, ok := n.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					name := s.Sel.Name
					parent := nodes[len(nodes)-2]
					action := ""
					switch name {
					case "persistLocked", "persistTrashLocked", "commitMetadataLocked", "recordMetadataResultLocked":
						if call, ok := parent.(*ast.CallExpr); !ok || call.Fun != s {
							panic("indirect persistence reference")
						}
						action = "consumed"
						if _, ok := nodes[len(nodes)-3].(*ast.ExprStmt); ok {
							action = "standalone"
						}
					case "lastPersistError", "lastPersistFailure":
						action = "read"
						if a, ok := parent.(*ast.AssignStmt); ok {
							for _, lhs := range a.Lhs {
								if lhs == s {
									action = "write"
								}
							}
						}
						if sel, ok := parent.(*ast.SelectorExpr); ok && sel.Sel.Name == "Store" {
							action = "write"
						}
					default:
						return true
					}
					out.Write([]string{version.name, filepath.Base(path), strconv.Itoa(set.Position(s.Sel.Pos()).Line), fn.Name.Name, name, action})
					return true
				})
			}
		}
	}
	out.Flush()
	if err := out.Error(); err != nil {
		panic(err)
	}
}
