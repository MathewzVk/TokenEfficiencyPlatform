// Package isolation holds architecture tests: which packages may talk to the network.
package isolation

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// importsOf returns the import paths used by the non-test Go files under internal/<pkg> (or ../cmd/<pkg>).
func importsOf(t *testing.T, dir string) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, e.Name()), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, im := range f.Imports {
			p, _ := strconv.Unquote(im.Path.Value)
			out[p] = true
		}
	}
	return out
}

var networkPackages = []string{"net/http", "net/http/httputil", "net", "crypto/tls", "net/rpc", "net/smtp", "golang.org/x/net"}

func isNetwork(p string) bool {
	for _, n := range networkPackages {
		if p == n || strings.HasPrefix(p, n+"/") {
			return true
		}
	}
	return false
}

// capture, analyze, synth and cli handle recorded content and must be incapable of uploading it: no HTTP client, no sockets.
func TestRecordingPackagesImportNoNetworkCode(t *testing.T) {
	for _, pkg := range []string{"capture", "analyze", "synth", "cli", "usage"} {
		for imp := range importsOf(t, filepath.Join("..", pkg)) {
			if isNetwork(imp) {
				t.Errorf("internal/%s imports %q: recordings must never have a path to the network", pkg, imp)
			}
		}
	}
}

// The count_tokens client is isolated in internal/groundtruth. Only main wires it, and neither analyze nor cli may import it,
// so it is unreachable unless main injects it AND cli sees the flag and the confirmation (see cli tests).
func TestGroundTruthIsIsolatedAndOnlyMainImportsIt(t *testing.T) {
	var importers []string
	entries, _ := os.ReadDir("..")
	for _, e := range entries {
		if !e.IsDir() || e.Name() == "groundtruth" {
			continue
		}
		for imp := range importsOf(t, filepath.Join("..", e.Name())) {
			if imp == "tep-proxy/internal/groundtruth" {
				importers = append(importers, "internal/"+e.Name())
			}
		}
	}
	if len(importers) != 0 {
		t.Errorf("only cmd/tep-proxy may import internal/groundtruth, but also: %v", importers)
	}
	main := importsOf(t, filepath.Join("..", "..", "cmd", "tep-proxy"))
	if !main["tep-proxy/internal/groundtruth"] {
		t.Error("main is expected to wire the ground-truth client")
	}
}

// Every package that uses an HTTP client is on a short allowlist, so a new network path cannot appear unnoticed.
func TestOnlyKnownPackagesImportHTTP(t *testing.T) {
	allowed := map[string]bool{"proxy": true, "events": true, "groundtruth": true}
	entries, _ := os.ReadDir("..")
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		for imp := range importsOf(t, filepath.Join("..", e.Name())) {
			if (imp == "net/http" || imp == "net/http/httputil") && !allowed[e.Name()] {
				t.Errorf("internal/%s imports %s; add it to the allowlist only if it must talk to a network", e.Name(), imp)
			}
		}
	}
}
