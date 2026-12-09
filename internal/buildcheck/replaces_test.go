package buildcheck

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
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

// trackInputs reads the files and environment that the go child processes consult. go test keys
// a cached result only on what the test process itself reads, so without this a cached pass
// could outlive an edit to go.work or a go.mod.
func trackInputs(t *testing.T, root string, files ...string) {
	for _, f := range files {
		_, err := os.ReadFile(filepath.Join(root, f))
		if !errors.Is(err, fs.ErrNotExist) {
			require.NoError(t, err)
		}
	}
	for _, name := range []string{"GOFLAGS", "GOWORK"} {
		_ = os.Getenv(name)
	}
}

// workspaceReplaces returns every replace in go.work and in each workspace module's go.mod whose
// left side is not itself a workspace module.
func workspaceReplaces(t *testing.T, root string) []sourcedReplace {
	var work editJSON
	goJSON(t, root, &work, "work", "edit", "-json")

	files := map[string]editJSON{"go.work": work}
	workspaceModules := map[string]bool{}
	inputs := []string{"go.work", filepath.Join("vendor", "modules.txt")}
	for _, use := range work.Use {
		rel := filepath.Join(use.DiskPath, "go.mod")
		var mod editJSON
		goJSON(t, root, &mod, "mod", "edit", "-json", rel)
		files[rel] = mod
		inputs = append(inputs, rel)
		if mod.Module != nil {
			workspaceModules[mod.Module.Path] = true
		}
	}
	trackInputs(t, root, inputs...)

	var replaces []sourcedReplace
	parsedCount := 0
	for file, parsed := range files {
		parsedCount += len(parsed.Replace)
		for _, r := range parsed.Replace {
			if !workspaceModules[r.Old.Path] {
				replaces = append(replaces, sourcedReplace{replaceDirective: r, file: file})
			}
		}
	}
	// The workspace modules replace each other in their go.mod files, so finding none means the
	// parser is broken. Having no other replaces to check is fine.
	require.NotZero(t, parsedCount, "found no replace directives; the parser is likely broken")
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
// version, so after a bump it silently stops applying. An unversioned replace of a module with
// another version of itself keeps applying, but can hold it below the version the new
// dependencies require.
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
			if r.Old.Version == "" && r.New.Path == r.Old.Path && r.New.Version != "" {
				require.Falsef(t, semver.Compare(r.New.Version, mod.Version) < 0,
					"%s: `replace %s => %s` holds the module below %s, the version the build "+
						"requires. Raise the replacement or drop it; for a deliberate downgrade, "+
						"name the replaced version on the left side.",
					r.file, r.Old, r.New, mod.Version)
			}
		})
	}
}
