package chaos_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Fails if the R4 freeze the plans are bound to is no longer intact.
//
// <p>The R4 baseline is the contract every later plan is written against. Two
// things can silently break it: the frozen commit leaves history (a rebase or a
// rewritten branch), or an R4-owned schema/protobuf file is edited after the
// freeze. Either one means every plan that cites the freeze SHA is now
// describing a tree that no longer exists.
//
// <p>This test pins the two properties the freeze manifest claims about
// itself, using the manifest as the source of truth: its `git_sha` is an
// ancestor of HEAD, and every frozen `.sql`/`.proto` at that SHA is
// byte-identical in the working tree.
func TestTheR4FreezeStillDescribesThisTree(t *testing.T) {
	root := repoRoot(t)
	manifestPath := filepath.Join(root, "docs", "evidence", "r4-freeze", "manifest.json")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read freeze manifest: %v", err)
	}
	var manifest struct {
		GitSHA string `json:"git_sha"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("parse freeze manifest: %v", err)
	}
	if len(manifest.GitSHA) != 40 {
		t.Fatalf("freeze manifest git_sha is not a full SHA: %q", manifest.GitSHA)
	}

	if out, err := git(root, "merge-base", "--is-ancestor", manifest.GitSHA, "HEAD"); err != nil {
		t.Fatalf("frozen commit %s is not an ancestor of HEAD: %v\n%s", manifest.GitSHA, err, out)
	}

	// The freeze manifest enumerates the R4-owned schema and protobuf files it
	// protects; comparing the census at the frozen SHA to HEAD is what proves
	// the contract has not drifted. Use the tracked census rather than a
	// hand-kept list so a newly frozen file cannot be forgotten here.
	census, err := git(root, "ls-tree", "-r", "--name-only", manifest.GitSHA)
	if err != nil {
		t.Fatalf("list frozen tree: %v", err)
	}
	frozen := map[string]string{}
	for _, name := range strings.Split(strings.TrimSpace(census), "\n") {
		if !strings.HasSuffix(name, ".sql") && !strings.HasSuffix(name, ".proto") {
			continue
		}
		blob, err := git(root, "show", manifest.GitSHA+":"+name)
		if err != nil {
			t.Fatalf("read %s at %s: %v", name, manifest.GitSHA, err)
		}
		frozen[name] = blob
	}
	if len(frozen) == 0 {
		t.Fatal("the frozen tree contains no .sql/.proto files; the census read is broken")
	}

	for name, want := range frozen {
		current, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Errorf("frozen file %s is missing from the working tree: %v", name, err)
			continue
		}
		if string(current) != want {
			t.Errorf("frozen file %s differs from %s; R4-owned schema/proto must stay byte-identical", name, manifest.GitSHA)
		}
	}
}

// repoRoot walks up from the test's working directory to the module root.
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

func git(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.Output()
	return string(out), err
}
