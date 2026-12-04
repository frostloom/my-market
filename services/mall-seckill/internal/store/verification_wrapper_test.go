package store_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// copyR4VerificationRoot materializes a clone-shaped root containing only the
// wrapper scripts plus the private compose file they require. Nothing from the
// developer checkout's absolute path is reused.
func copyR4VerificationRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, dir := range []string{"scripts", "deploy/compose", "bin"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"scripts/smoke-r4.sh", "scripts/r4-verify-stack.sh", "scripts/r4_smoke.py", "scripts/r4_verify_common.py"} {
		data, err := os.ReadFile(filepath.Join(repository(t), name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), data, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "deploy/compose/docker-compose.r4-verify.yml"), []byte("services: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

func writeShim(t *testing.T, root, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, "bin", name), []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
}

// TestSmokeWrapperIsPortable runs the committed smoke wrapper from two distinct
// clone-shaped roots with a python3 shim: it must resolve its own root and never
// require a hardcoded worktree path. The real private-target refusal lives in
// r4_verify_common.py, so this test never reaches a stack.
func TestSmokeWrapperIsPortable(t *testing.T) {
	for _, label := range []string{"root_a", "root_b"} {
		t.Run(label, func(t *testing.T) {
			root := copyR4VerificationRoot(t)
			record := filepath.Join(root, "python-argv")
			writeShim(t, root, "python3", "#!/usr/bin/env bash\nprintf '%s\\n' \"$@\" > \"$RECORD\"\n")
			cmd := exec.Command("bash", filepath.Join(root, "scripts/smoke-r4.sh"))
			cmd.Env = append(os.Environ(), "PATH="+filepath.Join(root, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"), "RECORD="+record)
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("wrapper failed from %s: %v output=%s", root, err, output)
			}
			argv, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(argv), filepath.Join(root, "scripts/r4_smoke.py")) {
				t.Fatalf("wrapper did not resolve its own root: argv=%q", argv)
			}
		})
	}
}

// TestVerifyStackWrapperKeepsOwnerChecks proves the portable wrapper still
// refuses an unowned private project, and that an owned project is only reached
// through its own root-derived compose file. docker/git are shims; no container,
// port or volume is touched.
func TestVerifyStackWrapperKeepsOwnerChecks(t *testing.T) {
	t.Run("foreign_owner_refused", func(t *testing.T) {
		root := copyR4VerificationRoot(t)
		record := filepath.Join(root, "docker-calls")
		writeShim(t, root, "docker", `#!/usr/bin/env bash
printf '%s\n' "$*" >> "$RECORD"
case "$1" in
  ps) printf 'abc123\n';;
  inspect) printf 'someone-else\n';;
  *) exit 90;;
esac
`)
		cmd := exec.Command("bash", filepath.Join(root, "scripts/r4-verify-stack.sh"))
		cmd.Env = append(os.Environ(), "PATH="+filepath.Join(root, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"), "RECORD="+record)
		output, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(output), "private container ownership mismatch") {
			t.Fatalf("foreign owner accepted: err=%v output=%s", err, output)
		}
		calls, readErr := os.ReadFile(record)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if strings.Contains(string(calls), "compose --env-file") || strings.Contains(string(calls), "compose -f") {
			t.Fatalf("compose invoked before ownership was proven: %s", calls)
		}
	})

	t.Run("owned_uses_root_derived_compose", func(t *testing.T) {
		root := copyR4VerificationRoot(t)
		record := filepath.Join(root, "docker-calls")
		writeShim(t, root, "docker", `#!/usr/bin/env bash
printf '%s\n' "$*" >> "$RECORD"
case "$1" in
  ps) printf 'abc123\n';;
  inspect)
    case "$*" in
      *r4.verification.owner*) printf 'task9-020a775-r4-seckill\n';;
      *working_dir*) printf '%s\n' "$ROOT_DIR/deploy/compose";;
      *) exit 91;;
    esac;;
  volume) :;;
  compose)
    case "$*" in
      *' build') exit 9;;
      *) exit 0;;
    esac;;
  *) exit 92;;
esac
`)
		writeShim(t, root, "git", "#!/usr/bin/env bash\nexit 0\n")
		envFile := filepath.Join(root, "deploy/compose/.env.r4-verify")
		if err := os.WriteFile(envFile, []byte("R4_IMAGE_TAG=test\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", filepath.Join(root, "scripts/r4-verify-stack.sh"))
		cmd.Env = append(os.Environ(), "PATH="+filepath.Join(root, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"), "RECORD="+record, "ROOT_DIR="+root)
		output, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("shim build should have stopped the run: %s", output)
		}
		calls, readErr := os.ReadFile(record)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if !strings.Contains(string(calls), filepath.Join(root, "deploy/compose/docker-compose.r4-verify.yml")) {
			t.Fatalf("compose did not use the root-derived file: %s", calls)
		}
	})
}
