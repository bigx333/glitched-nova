// Command phonetypes type-checks the phone app for Android and iOS on any
// computer, without an NDK or Xcode. It is no build: it finds code that the
// phone app calls and its build tags leave out, as main_mobile.go's. It also names
// packages that the phone app must not contain, as those of the hub.
//
//	go run ./scripts/phonetypes
package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// notOnPhones are the packages, with those below them, that belong to the hub or
// the desktop. ci.yml looks for the same.
var notOnPhones = []string{
	"glitched-nova/internal/daemon",
	"glitched-nova/internal/browse/sysweb",
	"glitched-nova/internal/browsermcp",
	"github.com/creack/pty",
}

type pkg struct {
	Name, Dir         string
	ImportPath        string
	GoFiles, CgoFiles []string
	Imports           []string
	ImportMap         map[string]string
}
type imp struct {
	m    map[string]string
	done map[string]*types.Package
}

func (i imp) Import(p string) (*types.Package, error) {
	if q, ok := i.m[p]; ok {
		p = q
	}
	if p == "unsafe" {
		return types.Unsafe, nil
	}
	if d := i.done[p]; d != nil {
		return d, nil
	}
	return nil, fmt.Errorf("no package %s", p)
}

func main() {
	bad := 0
	for _, goos := range []string{"android", "ios"} {
		n, err := check(goos, "./cmd/nova")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		bad += n
	}
	if bad > 0 {
		os.Exit(1)
	}
}

// forbidden reports whether the phone app must not contain the package path.
func forbidden(path string) bool {
	return slices.ContainsFunc(notOnPhones, func(p string) bool { return path == p || strings.HasPrefix(path, p+"/") })
}

// check returns how many errors the app's own packages have for goos.
func check(goos, app string) (int, error) {
	// Dependencies come before what imports them. The tags are those of a
	// release that MyGo builds.
	cmd := exec.Command("go", "list", "-tags=mygo_noinspector,mygo_nodownload", "-deps", "-json=Name,Dir,ImportPath,GoFiles,CgoFiles,Imports,ImportMap", app)
	cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH=arm64", "CGO_ENABLED=1")
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return 0, err
	}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	dec := json.NewDecoder(out)
	fs := token.NewFileSet()
	done := map[string]*types.Package{}
	bad := 0
	for {
		var p pkg
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			return 0, err
		}
		if p.ImportPath == "unsafe" {
			continue
		}
		own := strings.HasPrefix(p.ImportPath, "glitched-nova")
		if !forbidden(p.ImportPath) {
			for _, q := range p.Imports {
				if forbidden(q) {
					fmt.Printf("%s: %s imports %s, which must not be in the phone app\n", goos, p.ImportPath, q)
					bad++
				}
			}
		}
		var files []*ast.File
		for _, f := range append(p.GoFiles, p.CgoFiles...) {
			a, err := parser.ParseFile(fs, filepath.Join(p.Dir, f), nil, parser.SkipObjectResolution)
			if err != nil && own {
				return 0, err
			}
			if a != nil {
				files = append(files, a)
			}
		}
		n := 0
		c := types.Config{Importer: imp{p.ImportMap, done}, FakeImportC: true, IgnoreFuncBodies: !own, Sizes: types.SizesFor("gc", "arm64"),
			Error: func(e error) {
				n++
				if own && n < 15 {
					fmt.Println(goos+":", e)
				}
			}}
		d, _ := c.Check(p.ImportPath, fs, files, nil)
		done[p.ImportPath] = d
		if p.Name == "main" && d.Scope().Lookup("main") == nil {
			fmt.Println(goos+":", p.ImportPath, "has no main function")
			n++
		}
		if own {
			bad += n
		}
	}
	if err := cmd.Wait(); err != nil {
		return 0, err
	}
	fmt.Printf("%s: %d packages, %d errors in our code\n", goos, len(done), bad)
	return bad, nil
}
