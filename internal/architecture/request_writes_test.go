// SPDX-License-Identifier: GPL-2.0-or-later

package architecture_test

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRequestWriteBoundaries(t *testing.T) {
	pkg, err := build.ImportDir("../requests", 0)
	require.NoError(t, err)
	allowed := map[string][]string{
		"ReserveApprovalActions": {"*approvedWriter.write"},
		"RecordApprovalActions":  {"*approvedWriter.write"},
		"Send":                   {"sendArr"},
		"sendArr":                {"arrClient.send", "getArr"},
		"getArr":                 {"*requestReads.readArr", "lidarrRelease"},
		"send":                   {"directWriter.write", "*approvedWriter.write"},
		"RoundTrip":              {"*Service.musicBrainz"},
		"Do":                     {},
		"write": {
			"requestOperation.write", "requestOperation.fulfill", "requestOperation.attachMovie",
			"requestOperation.fulfillSeries", "requestOperation.monitorSeries", "requestOperation.monitorMissing",
			"requestOperation.searchSeriesGaps", "requestOperation.appendTags",
			"*Service.fulfillArtist", "*Service.fulfillRelease", "*Service.submitCollection",
		},
		"direct":           {"*Service.submit", "*Service.submitSeries", "*Service.submitCollection", "*Service.reconcileSeries", "*Service.fulfillArtist", "*Service.fulfillRelease", "*Service.applyWaitingMusic"},
		"directWriter":     {"*Service.direct"},
		"approvedWriter":   {"*Service.runApproval"},
		"requestOperation": {"*Service.direct", "*Service.runApproval"},
	}
	files := token.NewFileSet()
	for _, name := range pkg.GoFiles {
		file, err := parser.ParseFile(files, filepath.Join(pkg.Dir, name), nil, 0)
		require.NoError(t, err)
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			caller := fn.Name.Name
			if fn.Recv != nil {
				caller = types.ExprString(fn.Recv.List[0].Type) + "." + caller
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				var symbol string
				switch n := node.(type) {
				case *ast.SelectorExpr:
					symbol = n.Sel.Name
				case *ast.Ident:
					if n.Name == "sendArr" || n.Name == "getArr" {
						symbol = n.Name
					}
				case *ast.CompositeLit:
					if n.Type != nil {
						symbol = types.ExprString(n.Type)
					}
				}
				if callers, ok := allowed[symbol]; ok {
					require.Contains(t, callers, caller, "%s: %s must not bypass request writers via %s", files.Position(node.Pos()), caller, symbol)
				}
				return true
			})
		}
	}
}
