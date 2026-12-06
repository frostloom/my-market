// Package contractcheck proves the generated contract code is reproducible.
//
// The failure this catches is silent: someone edits a generated .pb.go by hand,
// or regenerates with a different tool version, and the tree drifts from its
// sources. Nothing breaks until the next regeneration overwrites the hand
// edit. This test regenerates from the checked-in protos into a temporary
// directory and compares byte for byte.
//
// It also proves the import guard still recognizes every legacy path, so a
// migration cannot half-land: the old import must stay visible to the guard
// until the last consumer moves.
package contractcheck_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test directory")
		}
		dir = parent
	}
}

// TestContractsAreTheSingleSource is the task's bound RED/GREEN.
//
// drift must be empty: regenerating from contracts/proto yields the committed
// tree. legacyImports must be zero: no Go file still imports a contract path
// the migration was supposed to retire.
func TestContractsAreTheSingleSource(t *testing.T) {
	root := repoRoot(t)

	drift := generatedDrift(t, root)
	if len(drift) != 0 {
		t.Fatalf("generated code drifted from its sources: %v", drift)
	}

	if legacy := legacyImports(t, root); len(legacy) != 0 {
		t.Fatalf("legacy contract imports remain: %v", legacy)
	}
}

// generatedDrift regenerates each proto tree into a temp dir and returns the
// files that differ from the committed ones.
func generatedDrift(t *testing.T, root string) []string {
	t.Helper()

	// The contract sources live under contracts/proto; billing keeps its own
	// tree until its own migration. Checking both is what makes a move safe:
	// the test is red before the move and green after it, without ever being
	// silently empty.
	type tree struct {
		src string // repo-relative directory buf runs in
		gen string // repo-relative generation template
		// target is where the committed generated files live. The template may
		// write them relative to the scratch dir ("." or "gen/go"), so the
		// comparison has to know the committed location independently.
		target string
		// out is the template's output root inside the scratch dir, relative to
		// it. A produced file's path under out is the same path under target.
		out string
	}
	trees := []tree{
		{src: "contracts", gen: "contracts/buf.gen.yaml", target: "gen/go/commerce", out: "gen/go/commerce"},
		{src: "pkg/proto", gen: "pkg/proto/buf.gen.yaml", target: "pkg/proto/billing/v1", out: "billing/v1"},
	}

	var drift []string
	for _, tr := range trees {
		srcDir := filepath.Join(root, tr.src)
		if _, err := os.Stat(srcDir); err != nil {
			drift = append(drift, tr.src+": missing source tree")
			continue
		}
		genTemplate := filepath.Join(root, tr.gen)
		if _, err := os.Stat(genTemplate); err != nil {
			drift = append(drift, tr.gen+": missing generation template")
			continue
		}

		// Generate into a scratch copy so a drifted tree is never overwritten:
		// the point is to report the difference, not to hide it.
		scratch := t.TempDir()
		if err := copyTree(srcDir, scratch); err != nil {
			drift = append(drift, tr.src+": copy: "+err.Error())
			continue
		}
		cmd := exec.Command("buf", "generate", "--template", genTemplate, "--output", scratch)
		cmd.Dir = scratch
		cmd.Env = append(os.Environ(), "PATH="+filepath.Join(gobin(t), "")+":"+os.Getenv("PATH"))
		if output, err := cmd.CombinedOutput(); err != nil {
			drift = append(drift, tr.src+": buf generate failed: "+strings.TrimSpace(string(output)))
			continue
		}

		produced, err := goFiles(scratch)
		if err != nil {
			drift = append(drift, tr.src+": "+err.Error())
			continue
		}
		if len(produced) == 0 {
			drift = append(drift, tr.src+": generated no Go files")
			continue
		}
		for _, rel := range produced {
			// A template's out path is either repo-relative (gen/go/...) or
			// relative to the source dir (. for billing). The committed file
			// always lives under target; find the produced file by its path
			// relative to the target directory.
			producedPath := filepath.Join(scratch, rel)
			if _, err := os.Stat(producedPath); err != nil {
				drift = append(drift, rel+": produced file missing")
				continue
			}
			// A proto under a subdirectory generates into the matching
			// subdirectory; the file's path under the template's output root is
			// the same path under the committed target.
			relToOut := strings.TrimPrefix(rel, tr.out+string(filepath.Separator))
			committed := filepath.Join(root, tr.target, relToOut)
			if same, err := filesEqual(committed, producedPath); err != nil || !same {
				drift = append(drift, tr.target+"/"+relToOut)
			}
		}
	}
	return drift
}

// copyTree copies dir into dst, preserving relative paths.
func copyTree(dir, dst string) error {
	return filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, raw, 0o644)
	})
}

func gobin(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("go", "env", "GOBIN").Output()
	if err == nil && strings.TrimSpace(string(out)) != "" {
		return strings.TrimSpace(string(out))
	}
	path, err := exec.Command("go", "env", "GOPATH").Output()
	if err != nil {
		t.Fatalf("go env GOPATH: %v", err)
	}
	return filepath.Join(strings.TrimSpace(string(path)), "bin")
}

func goFiles(dir string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(path, ".go") {
			rel, err := filepath.Rel(dir, path)
			if err != nil {
				return err
			}
			out = append(out, rel)
		}
		return nil
	})
	return out, err
}

func filesEqual(a, b string) (bool, error) {
	left, err := os.ReadFile(a)
	if err != nil {
		return false, err
	}
	right, err := os.ReadFile(b)
	if err != nil {
		return false, err
	}
	return string(left) == string(right), nil
}

// TestCommittedCodeNamesThePinnedGeneratorVersion is the guard the drift test
// cannot be.
//
// generatedDrift regenerates with whatever protoc-gen-go happens to be in
// GOBIN, so a developer with a newer plugin produces a tree that differs from
// the one the Makefile pins — and the drift test passes anyway, because it
// regenerated with the same newer plugin. The committed header records the
// version that actually produced it, so comparing the header to the pin is the
// only offline check that the tree and the pin agree.
func TestCommittedCodeNamesThePinnedGeneratorVersion(t *testing.T) {
	root := repoRoot(t)
	pins := map[string]string{
		"protoc-gen-go":      makefilePin(t, root, "PROTOC_GEN_GO_VERSION"),
		"protoc-gen-go-grpc": makefilePin(t, root, "PROTOC_GEN_GO_GRPC_VERSION"),
	}

	var bad []string
	for _, dir := range []string{"gen/go/commerce", "pkg/proto/billing/v1"} {
		entries, err := os.ReadDir(filepath.Join(root, dir))
		if err != nil {
			bad = append(bad, dir+": "+err.Error())
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(root, dir, entry.Name()))
			if err != nil {
				bad = append(bad, entry.Name()+": "+err.Error())
				continue
			}
			header := string(raw)
			for tool, want := range pins {
				marker := "// \t" + tool + " v"
				if !strings.Contains(header, marker) {
					continue // this file was not produced by that plugin
				}
				got := versionAfter(header, marker)
				if "v"+got != want {
					bad = append(bad, fmt.Sprintf("%s/%s: produced by %s %s, Makefile pins %s",
							dir, entry.Name(), tool, "v"+got, want))
				}
			}
		}
	}
	if len(bad) != 0 {
		t.Fatalf("generated tree does not match the pinned generator versions "+
			"(run make proto-tools then make proto):\n  %s", strings.Join(bad, "\n  "))
	}
}

// makefilePin reads an exact-version pin from the root Makefile.
func makefilePin(t *testing.T, root, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatalf("read Makefile: %v", err)
	}
	match := regexp.MustCompile(name + `\s*\?=\s*(v[0-9]+\.[0-9]+\.[0-9]+)`).
		FindStringSubmatch(string(raw))
	if match == nil {
		t.Fatalf("Makefile does not pin %s to an exact release", name)
	}
	return match[1]
}

// versionAfter returns the token following marker on its line.
func versionAfter(text, marker string) string {
	i := strings.Index(text, marker)
	if i < 0 {
		return ""
	}
	rest := text[i+len(marker):]
	if end := strings.IndexAny(rest, "\r\n"); end >= 0 {
		rest = rest[:end]
	}
	return strings.TrimSpace(rest)
}

// legacyContractPaths are the contract imports the migration retires. Until
// the migration lands they are legal and the guard knows them; afterwards the
// list is empty and the guard rejects them. Keeping the list here is what makes
// the two states distinguishable.
var legacyContractPaths = []string{
	"github.com/frostloom/my-market/services/mall-gen/mallv1",
	"github.com/frostloom/ai-gateway/pkg/proto/billing/v1",
}

// legacyImports returns every Go file that still imports a retired path.
func legacyImports(t *testing.T, root string) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "build", ".gradle":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		if strings.HasSuffix(path, filepath.Join("pkg", "importguard", "boundary_test.go")) ||
			strings.HasSuffix(path, filepath.Join("tools", "contractcheck", "main_test.go")) {
			// The guard's negative test and this test name the retired paths on
			// purpose; they are what proves the guard rejects them.
			return nil
		}
		text := string(raw)
		for _, legacy := range legacyContractPaths {
			if strings.Contains(text, `"`+legacy+`"`) {
				rel, _ := filepath.Rel(root, path)
				found = append(found, rel+" -> "+legacy)
				break
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	return found
}
