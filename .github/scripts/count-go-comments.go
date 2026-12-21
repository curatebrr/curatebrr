// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"strings"
)

func main() {
	if err := countComments(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func countComments() error {
	files, err := exec.Command("git", "ls-files", "-z", "--", "*.go").Output()
	if err != nil {
		return err
	}
	counts := map[string]int{}
	for _, path := range strings.Split(strings.TrimSuffix(string(files), "\x00"), "\x00") {
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ParseComments)
		if err != nil {
			return err
		}
		docs := map[*ast.CommentGroup]bool{file.Doc: true}
		ast.Inspect(file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.FuncDecl:
				if node.Name.IsExported() {
					docs[node.Doc] = true
				}
			case *ast.GenDecl:
				for _, spec := range node.Specs {
					switch spec := spec.(type) {
					case *ast.TypeSpec:
						if spec.Name.IsExported() {
							docs[node.Doc], docs[spec.Doc] = true, true
						}
					case *ast.ValueSpec:
						for _, name := range spec.Names {
							if name.IsExported() {
								docs[node.Doc], docs[spec.Doc] = true, true
							}
						}
					}
				}
			case *ast.Field:
				for _, name := range node.Names {
					if name.IsExported() {
						docs[node.Doc], docs[node.Comment] = true, true
					}
				}
			}
			return true
		})
		counts[path] = 0
		for _, group := range file.Comments {
			if docs[group] {
				continue
			}
			for _, comment := range group.List {
				if strings.Contains(comment.Text, "SPDX-") || strings.Contains(comment.Text, "Copyright") {
					continue
				}
				for _, line := range strings.Split(comment.Text, "\n") {
					line = strings.TrimSpace(strings.TrimSuffix(strings.TrimLeft(strings.TrimSpace(line), "/*"), "*/"))
					if line != "" && !strings.HasPrefix(line, "go:") && !strings.HasPrefix(line, "nolint") && !strings.HasPrefix(line, "+build") {
						counts[path]++
					}
				}
			}
		}
	}
	return json.NewEncoder(os.Stdout).Encode(counts)
}
