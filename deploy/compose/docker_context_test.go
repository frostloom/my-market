// 镜像构建上下文的契约。
//
// 这是 `docker build` 报出来的真实失败，不是风格问题：
// `.dockerignore` 里有一行 `deploy/`（Go 服务镜像只需要 pkg/、services/、
// proto/）。任何 Dockerfile 若要从 deploy/docker/ COPY 构建脚本，却把这个
// 目录排除在上下文之外，都会在算校验和时直接失败："not found"。
//
// 这个断言把“Dockerfile 声明的每一个仓库内输入都在上下文里”变成可检查的
// 事实：任何一条 COPY 的来源路径若被 .dockerignore 排除，测试先红。
package compose_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Fails if a Dockerfile COPYs a repo path that .dockerignore excludes.
//
// The build context is the repository root (the compose file's `context: ../..`),
// so the rule is checked against root-relative paths.
func TestEveryDockerfileCopyIsInsideTheBuildContext(t *testing.T) {
	rules := dockerignoreRules(t)
	dockerfiles, err := filepath.Glob("../docker/*.Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	if len(dockerfiles) == 0 {
		t.Fatal("no Dockerfiles under deploy/docker; the check would pass vacuously")
	}
	checked := 0
	for _, dockerfile := range dockerfiles {
		raw, err := os.ReadFile(dockerfile)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(raw), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 2 || !strings.EqualFold(fields[0], "COPY") {
				continue
			}
			// The last field is the destination inside the image.
			for _, source := range fields[1 : len(fields)-1] {
				// `--from=…` stage flags and URLs are not context paths.
				if strings.HasPrefix(source, "--") || strings.Contains(source, "://") {
					continue
				}
				checked++
				if excluded(rules, source) {
					t.Errorf("%s copies %s, which .dockerignore excludes;"+
						" the build fails at checksum time with \"not found\"", dockerfile, source)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no COPY sources were checked; the Dockerfiles changed shape")
	}
}

type dockerignoreRule struct {
	pattern string
	negate  bool
}

func dockerignoreRules(t *testing.T) []dockerignoreRule {
	t.Helper()
	raw, err := os.ReadFile("../../.dockerignore")
	if err != nil {
		t.Fatal(err)
	}
	var rules []dockerignoreRule
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		rule := dockerignoreRule{pattern: line}
		if strings.HasPrefix(line, "!") {
			rule.negate = true
			rule.pattern = strings.TrimPrefix(line, "!")
		}
		rule.pattern = strings.TrimPrefix(rule.pattern, "./")
		rules = append(rules, rule)
	}
	return rules
}

// excluded applies .dockerignore semantics: the last matching rule wins, and a
// pattern ending in `/` matches a directory and everything under it.
func excluded(rules []dockerignoreRule, path string) bool {
	out := false
	for _, rule := range rules {
		if dockerignoreMatches(rule.pattern, path) {
			out = !rule.negate
		}
	}
	return out
}

func dockerignoreMatches(pattern, path string) bool {
	if strings.HasSuffix(pattern, "/") {
		dir := strings.TrimSuffix(pattern, "/")
		return path == dir || strings.HasPrefix(path, dir+"/")
	}
	if !strings.Contains(pattern, "*") {
		return path == pattern || strings.HasPrefix(path, pattern+"/")
	}
	// One `*` within a segment is enough for the patterns this repo uses.
	prefix, suffix, _ := strings.Cut(pattern, "*")
	segments := strings.Split(path, "/")
	if strings.Contains(prefix, "/") {
		return strings.HasPrefix(path, prefix) && strings.HasSuffix(path, suffix)
	}
	for _, segment := range segments {
		if strings.HasPrefix(segment, prefix) && strings.HasSuffix(segment, suffix) {
			return true
		}
	}
	return false
}
