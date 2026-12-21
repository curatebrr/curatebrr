// SPDX-License-Identifier: GPL-2.0-or-later

package architecture_test

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Check method sets across the repository, including external types that could
// implement Service by embedding it and promoting its private method.
func TestAuthHasOnePrivateImplementation(t *testing.T) {
	const module = "github.com/curatebrr/curatebrr"
	const authPath = module + "/internal/auth"
	cmd := exec.CommandContext(t.Context(), "go", "list", "-export", "-deps", "-json", "./...")
	cmd.Dir = "../.."
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	require.NoError(t, err, stderr.String())
	type listedPackage struct {
		ImportPath string
		Dir        string
		Export     string
		GoFiles    []string
		Imports    []string
	}
	packages := make(map[string]listedPackage)
	var application []listedPackage
	decoder := json.NewDecoder(bytes.NewReader(output))
	for {
		var pkg listedPackage
		err := decoder.Decode(&pkg)
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		packages[pkg.ImportPath] = pkg
		if strings.HasPrefix(pkg.ImportPath, module+"/") && len(pkg.GoFiles) > 0 {
			application = append(application, pkg)
		}
		if !strings.HasPrefix(pkg.ImportPath, module+"/") || pkg.ImportPath == authPath {
			continue
		}
		for _, imported := range pkg.Imports {
			require.False(t, strings.HasPrefix(imported, authPath+"/"), "%s imports auth internals %s", pkg.ImportPath, imported)
		}
	}
	fset := token.NewFileSet()
	compiledImports := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		return os.Open(packages[path].Export)
	})
	checked := make(map[string]*types.Package)
	imports := checkedImporter{checked: checked, fallback: compiledImports}
	// go list -deps emits dependencies first, so all callers see the same checked
	// auth package identity and method sets, even for unexported concrete types.
	for _, source := range application {
		var files []*ast.File
		for _, filename := range source.GoFiles {
			file, err := parser.ParseFile(fset, filepath.Join(source.Dir, filename), nil, 0)
			require.NoError(t, err)
			files = append(files, file)
		}
		config := types.Config{Importer: imports}
		pkg, err := config.Check(source.ImportPath, fset, files, nil)
		require.NoError(t, err)
		checked[source.ImportPath] = pkg
	}
	service, ok := checked[authPath].Scope().Lookup("Service").Type().Underlying().(*types.Interface)
	require.True(t, ok, "auth.Service must remain an interface")
	service.Complete()
	sealed := false
	for i := 0; i < service.NumMethods(); i++ {
		sealed = sealed || !service.Method(i).Exported()
	}
	require.True(t, sealed, "auth.Service must keep its implementation methods private")
	var implementations []string
	for _, pkg := range checked {
		for _, name := range pkg.Scope().Names() {
			object, ok := pkg.Scope().Lookup(name).(*types.TypeName)
			if !ok || object.IsAlias() {
				continue
			}
			named, ok := object.Type().(*types.Named)
			if !ok {
				continue
			}
			if _, isInterface := named.Underlying().(*types.Interface); isInterface {
				continue
			}
			if types.Implements(named, service) || types.Implements(types.NewPointer(named), service) {
				require.Equal(t, authPath, pkg.Path(), "implementation outside auth")
				require.False(t, object.Exported(), "auth implementation must stay private")
				implementations = append(implementations, pkg.Path()+"."+name)
			}
		}
	}
	require.Len(t, implementations, 1)
	t.Logf("auth.Service has exactly one private implementation: %v; all production imports checked", implementations)
}

type checkedImporter struct {
	checked  map[string]*types.Package
	fallback types.Importer
}

func (i checkedImporter) Import(path string) (*types.Package, error) {
	if pkg, ok := i.checked[path]; ok {
		return pkg, nil
	}
	return i.fallback.Import(path)
}
