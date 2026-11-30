package buildcheck

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/mod/semver"
)

type modulePath struct {
	Path    string
	Version string
}

func (m modulePath) String() string {
	if m.Version == "" {
		return m.Path
	}
	return m.Path + " " + m.Version
}

type replaceDirective struct {
	Old modulePath
	New modulePath
}

// editJSON is the part of `go work edit -json` and `go mod edit -json` output these tests read.
type editJSON struct {
	Module  *modulePath
	Use     []struct{ DiskPath string }
	Replace []replaceDirective
}

type listedModule struct {
	Path    string
	Version string
	Replace *modulePath
}

type sourcedReplace struct {
	replaceDirective
	file string
}

func repoRoot(t *testing.T) string {
	_, file, _, ok := runtime.Caller(0)
	require.True(t, ok)
	return filepath.Join(filepath.Dir(file), "..", "..")
}

func goJSON(t *testing.T, dir string, out any, args ...string) {
	t.Helper()
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	raw, err := cmd.Output()
	if exitErr, ok := err.(*exec.ExitError); ok {
		t.Fatalf("go %v: %v\n%s", args, err, exitErr.Stderr)
	}
	require.NoError(t, err, "go %v", args)
	require.NoError(t, json.Unmarshal(raw, out), "go %v", args)
}

// workspaceReplaces returns every replace in go.work and in each workspace module's go.mod whose
// left side is not itself a workspace module.
func workspaceReplaces(t *testing.T, root string) []sourcedReplace {
	var work editJSON
	goJSON(t, root, &work, "work", "edit", "-json")

	files := map[string]editJSON{"go.work": work}
	workspaceModules := map[string]bool{}
	for _, use := range work.Use {
		rel := filepath.Join(use.DiskPath, "go.mod")
		var mod editJSON
		goJSON(t, root, &mod, "mod", "edit", "-json", rel)
		files[rel] = mod
		if mod.Module != nil {
			workspaceModules[mod.Module.Path] = true
		}
	}

	var replaces []sourcedReplace
	for file, parsed := range files {
		for _, r := range parsed.Replace {
			if !workspaceModules[r.Old.Path] {
				replaces = append(replaces, sourcedReplace{replaceDirective: r, file: file})
			}
		}
	}
	require.NotEmpty(t, replaces, "found no replace directives; the parser is likely broken")
	sort.Slice(replaces, func(i, j int) bool {
		if replaces[i].file != replaces[j].file {
			return replaces[i].file < replaces[j].file
		}
		return replaces[i].Old.Path < replaces[j].Old.Path
	})
	return replaces
}

// TestReplacesApply fails when a collector upgrade leaves a replace directive inert or pinning
// a module below what the build needs. A replace whose left side names a version (the
// patches/ modules, the prometheus CVE pin) only applies while the build selects exactly that
// version, so after a bump it silently stops applying. An unversioned replace keeps applying,
// but can hold a module below the version the new dependencies require.
func TestReplacesApply(t *testing.T) {
	root := repoRoot(t)
	for _, r := range workspaceReplaces(t, root) {
		t.Run(r.file+"/"+r.Old.Path, func(t *testing.T) {
			var mod listedModule
			goJSON(t, root, &mod, "list", "-m", "-json", r.Old.Path)

			if r.Old.Version != "" {
				require.Truef(t, mod.Version == r.Old.Version && mod.Replace != nil,
					"%s: `replace %s => %s` no longer applies: the build selects %s. Move the "+
						"replace to the new version or drop it, after checking whether its reason "+
						"(a CVE pin, a patches/ fix) is resolved at that version.",
					r.file, r.Old, r.New, mod.Version)
			}
			if r.New.Version != "" {
				require.Falsef(t, semver.Compare(r.New.Version, mod.Version) < 0,
					"%s: `replace %s => %s` holds the module below %s, the version the build "+
						"requires. Raise the replacement or drop it.",
					r.file, r.Old, r.New, mod.Version)
			}
		})
	}
}
