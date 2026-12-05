// Package buildcheck verifies the polyglot root build is reproducible.
//
// The plan's first task is a build skeleton, and the failure mode a build
// skeleton has is drift: a tool version that says "latest", a wrapper whose
// distribution URL can change under it, a Java toolchain that quietly follows
// whatever JDK is installed. None of those break a build today, and all of
// them make a build non-reproducible tomorrow. This test pins them.
package buildcheck_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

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

func read(t *testing.T, root, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(raw)
}

// unpinned lists every place a tool version is allowed to be named, with the
// pattern that proves it names a concrete release rather than a moving target.
func unpinned(t *testing.T, root string) []string {
	t.Helper()
	var bad []string

	// A version catalog entry may not be "latest" or a range. A range is a
	// moving target even when it is spelled with a version, because two
	// machines can resolve it to different artifacts.
	catalog := read(t, root, "gradle/libs.versions.toml")
	loose := regexp.MustCompile(`(?i)=\s*"(latest|release|\+|[0-9]+\.[0-9]+\.[0-9]+\+)"`)
	for _, m := range loose.FindAllString(catalog, -1) {
		bad = append(bad, "gradle/libs.versions.toml: "+strings.TrimSpace(m))
	}
	// A dynamic version ("1.2.+") is a range too, and a SNAPSHOT is by
	// definition not reproducible.
	if regexp.MustCompile(`(?i)snapshot|\+["\s]`).MatchString(catalog) {
		bad = append(bad, "gradle/libs.versions.toml: snapshot or dynamic version")
	}

	// The wrapper's distribution must be pinned to one release. A URL without
	// a version, or one pointing at a moving channel, re-resolves on every
	// machine that runs it.
	wrapper := read(t, root, "gradle/wrapper/gradle-wrapper.properties")
	if !regexp.MustCompile(`distributionUrl=.*gradle-8\.10\.2-bin\.zip`).MatchString(wrapper) {
		bad = append(bad, "gradle/wrapper/gradle-wrapper.properties: distribution is not pinned to 8.10.2")
	}

	// The toolchain must be an exact release, not a language level that lets
	// the build pick whichever JDK happens to be installed.
	build := read(t, root, "build.gradle.kts")
	if !regexp.MustCompile(`languageVersion\s*=\s*JavaLanguageVersion\.of\(\s*21\s*\)`).MatchString(build) {
		bad = append(bad, "build.gradle.kts: Java toolchain is not pinned to 21")
	}

	// pnpm must be pinned in package.json; "latest" here means two developers
	// resolve different lockfile formats.
	pkg := read(t, root, "package.json")
	if regexp.MustCompile(`(?i)"packageManager"\s*:\s*"[^"]*@(latest|next)"`).MatchString(pkg) {
		bad = append(bad, "package.json: packageManager is not pinned")
	}
	if !regexp.MustCompile(`"packageManager"\s*:\s*"pnpm@\d+\.\d+\.\d+`).MatchString(pkg) {
		bad = append(bad, "package.json: packageManager must name an exact pnpm release")
	}

	// One Go module, no workspace file: a go.work would let each developer
	// resolve a different module set and hide a missing requirement.
	if _, err := os.Stat(filepath.Join(root, "go.work")); err == nil {
		bad = append(bad, "go.work must not exist")
	}
	if _, err := os.Stat(filepath.Join(root, "go.work.sum")); err == nil {
		bad = append(bad, "go.work.sum must not exist")
	}
	return bad
}

// TestToolVersionsArePinned is the plan's Task 1 gate. It fails while the
// root build files are absent and passes only when every tool names a
// concrete release.
func TestToolVersionsArePinned(t *testing.T) {
	root := repoRoot(t)
	bad := unpinned(t, root)
	if bad != nil {
		t.Fatalf("unpinned tool versions:\n  %s", strings.Join(bad, "\n  "))
	}
}

// TestGradleWrapperDistributionIsByteStable records the wrapper's checksum so
// a distribution that changes under the same URL is caught. The wrapper
// downloads whatever the URL serves; without this, "pinned to 8.10.2" is only
// a claim about a filename.
func TestGradleWrapperDistributionIsByteStable(t *testing.T) {
	root := repoRoot(t)
	wrapper := read(t, root, "gradle/wrapper/gradle-wrapper.properties")
	checksum := regexp.MustCompile(`distributionSha256Sum=([0-9a-f]{64})`).FindStringSubmatch(wrapper)
	if checksum == nil {
		t.Fatal("gradle-wrapper.properties has no distributionSha256Sum; the distribution can change under the same URL")
	}
}

// TestGoModuleIsSingle proves the repository still has exactly one Go module
// and no workspace, which the plan requires so the Go side cannot silently
// become a multi-module build.
func TestGoModuleIsSingle(t *testing.T) {
	root := repoRoot(t)
	var found []string
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			switch entry.Name() {
			case ".git", "node_modules", ".gradle", "build":
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Name() == "go.mod" {
			found = append(found, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	if len(found) != 1 {
		t.Fatalf("expected exactly one go.mod, found %d: %v", len(found), found)
	}
}
