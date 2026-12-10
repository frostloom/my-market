// 可部署性测试：清单必须能真的跑起来（Plan 4 Task 8 Step 6）。
//
// 这些断言来自一次 Kind 冒烟：清单渲染通过、对象也创建成功，但每个 Pod 都
// 立刻 CrashLoopBackOff。两类缺陷只有在真跑时才出现，静态检查看不出来：
//
//  1. readOnlyRootFilesystem 加上没有任何可写卷，Tomcat 启动时要建临时目录，
//     于是 JVM 以 FileSystemException 退出——"更安全"的配置变成了"跑不起来"；
//  2. 迁移 Job 引用了 Secret 里不存在的 migration-password 键，Pod 停在
//     CreateContainerConfigError，而 Deployment 不会等它。
//
// 这两条都是清单本身的性质，因此可以在这里断言，不必每次重新起集群。
package base_test

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// writablePaths are the locations a Spring Boot JVM writes to at startup even
// when the application itself writes nothing: Tomcat's temp dir, and the JVM's
// own perf data.
var writablePaths = []string{"/tmp"}

// Fails if a container runs with a read-only root filesystem and no writable
// volume at /tmp. That combination starts and then dies on the first
// Files.createTempDirectory, which is how every pod in the first Kind smoke
// failed.
func TestReadOnlyContainersStillHaveAWritableTmp(t *testing.T) {
	for name, body := range manifests(t, ".") {
		for _, document := range deploymentDocuments(body) {
			if !strings.Contains(document, "readOnlyRootFilesystem: true") {
				continue
			}
			for _, path := range writablePaths {
				if !hasWritableMount(document, path) {
					t.Errorf("%s: read-only root filesystem with no writable %s; the JVM needs it at startup",
						name, path)
				}
			}
		}
	}
}

// Fails if a workload rendered by any overlay is read-only without a writable
// /tmp.
//
// The check above reads the base files, and the canary workload is not one of
// them: canary.yaml declares its own Deployment. In the Kind smoke every canary
// pod died with "Unable to create tempDir ... Read-only file system" while the
// base check stayed green. Reading the rendered overlays is what closes that
// gap, because the rendered output is what the cluster receives.
func TestEveryRenderedWorkloadHasAWritableTmp(t *testing.T) {
	kubectl, err := lookPath(t)
	if err != nil {
		t.Skip("kubectl not installed: the render check needs it")
	}
	for _, overlay := range []string{"../overlays/dev", "../overlays/canary", "../overlays/kind"} {
		rendered, err := render(t, kubectl, overlay)
		if err != nil {
			t.Fatalf("render %s: %v", overlay, err)
		}
		for _, document := range deploymentDocuments(rendered) {
			if !strings.Contains(document, "readOnlyRootFilesystem: true") {
				continue
			}
			name := field(document, "name")
			for _, path := range writablePaths {
				if !hasWritableMount(document, path) {
					t.Errorf("%s: workload %s is read-only with no writable %s; it starts and then dies",
						overlay, name, path)
				}
			}
		}
	}
}

// hasWritableMount reports whether the document mounts a non-read-only volume
// at path, directly or through a subPath.
func hasWritableMount(document, path string) bool {
	// A volumeMount at the path whose mount is not read-only. The `readOnly`
	// key is optional and defaults to false, so a mount without it is writable.
	mount := regexp.MustCompile(`(?s)volumeMounts:.*?mountPath:\s*` + regexp.QuoteMeta(path) + `\s*\n(?P<rest>(?:\s+\S+:.*\n)*)`)
	for _, match := range mount.FindAllStringSubmatch(document, -1) {
		if !strings.Contains(match[1], "readOnly: true") {
			return true
		}
	}
	return false
}

// Fails if a manifest references a Secret key that no overlay defines. The
// reference renders fine and fails only when the kubelet builds the container,
// which is exactly where the migration Job stopped.
func TestEverySecretKeyIsDefinedByTheOverlays(t *testing.T) {
	defined := map[string]map[string]bool{}
	for _, overlay := range []string{"../overlays/dev", "../overlays/canary"} {
		defined[overlay] = secretKeysIn(t, overlay)
	}

	reference := regexp.MustCompile(`(?s)secretKeyRef:\s*\n\s*name:\s*(\S+)\s*\n\s*key:\s*(\S+)`)
	for file, body := range manifests(t, ".") {
		for _, match := range reference.FindAllStringSubmatch(body, -1) {
			secret, key := match[1], match[2]
			for overlay, keys := range defined {
				if !keys[secret+"\x00"+key] {
					t.Errorf("%s: %s/%s is referenced but %s does not define it; the pod stops at CreateContainerConfigError",
						file, secret, key, overlay)
				}
			}
		}
	}
}

// secretKeysIn reads an overlay's rendered manifests and returns the keys its
// generated Secrets carry.
func secretKeysIn(t *testing.T, overlay string) map[string]bool {
	t.Helper()
	kubectl, err := lookPath(t)
	if err != nil {
		t.Skip("kubectl not installed: the render check needs it")
	}
	rendered, err := render(t, kubectl, overlay)
	if err != nil {
		t.Fatalf("render %s: %v", overlay, err)
	}
	keys := map[string]bool{}
	for _, document := range documents(t, rendered) {
		if !strings.Contains(document, "kind: Secret") {
			continue
		}
		name := regexp.MustCompile(`(?m)^\s*name:\s*(\S+)`).FindStringSubmatch(document)
		if name == nil {
			continue
		}
		// Rendered Secrets carry base64 in `data:`; a generator's keys are the
		// left-hand sides.
		inData := false
		for _, line := range strings.Split(document, "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "data:" {
				inData = true
				continue
			}
			if !inData {
				continue
			}
			if key, _, ok := strings.Cut(trimmed, ":"); ok && key != "" && !strings.HasPrefix(trimmed, "#") {
				keys[name[1]+"\x00"+key] = true
			}
		}
	}
	return keys
}

// Fails if a generated Secret file exists but nothing reads it, or if the base
// references a Secret the overlays never generate. A dangling reference is a
// pod that never starts.
func TestEveryReferencedSecretIsGenerated(t *testing.T) {
	kubectl, err := lookPath(t)
	if err != nil {
		t.Skip("kubectl not installed: the render check needs it")
	}
	for _, overlay := range []string{"../overlays/dev", "../overlays/canary"} {
		rendered, err := render(t, kubectl, overlay)
		if err != nil {
			t.Fatalf("render %s: %v", overlay, err)
		}
		generated := map[string]bool{}
		for _, document := range documents(t, rendered) {
			if strings.Contains(document, "kind: Secret") {
				if name := regexp.MustCompile(`(?m)^\s*name:\s*(\S+)`).FindStringSubmatch(document); name != nil {
					generated[name[1]] = true
				}
			}
		}
		for file, body := range manifests(t, ".") {
			for _, match := range regexp.MustCompile(`(?s)secretKeyRef:\s*\n\s*name:\s*(\S+)`).
				FindAllStringSubmatch(body, -1) {
				if !generated[match[1]] {
					t.Errorf("%s: %s references Secret %s, which %s does not generate",
						file, file, match[1], overlay)
				}
			}
		}
	}
}

// Fails if the dev overlay does not define the migration account's password.
// The migration Job runs under a different account from the services, so the
// overlay must carry that key even though no Deployment reads it.
func TestTheDevOverlayDefinesTheMigrationPassword(t *testing.T) {
	if _, err := os.Stat("../overlays/dev/kustomization.yaml"); err != nil {
		t.Fatalf("the dev overlay is missing: %v", err)
	}
	keys := secretKeysIn(t, "../overlays/dev")
	if !keys["commerce-db\x00migration-password"] {
		t.Fatal("the dev overlay does not define commerce-db/migration-password; the migration Job cannot start")
	}
}

// Fails if a Deployment that owns database-backed endpoints does not receive
// the datasource secret.
//
// Found in the Kind smoke: commerce-core and trade-service take their datasource
// from the commerce-db Secret, but commerce-edge — which owns the catalog and
// merchant-onboarding endpoints, both gated on spring.datasource.url — got only
// the ConfigMap. In the cluster the edge therefore had no datasource at all: the
// product and onboarding endpoints silently did not exist, and readiness never
// dialled, so a stopped MySQL left it advertising UP. Nothing about the manifest
// looked wrong; only a running pod showed it.
func TestEveryDatabaseBackedWorkloadGetsTheDatasource(t *testing.T) {
	for file, body := range manifests(t, ".") {
		for _, document := range deploymentDocuments(body) {
			// The frontends serve static files and proxy to the services; they
			// own no database-backed endpoint, so the datasource is not theirs
			// to take. Every other workload must have it.
			if !ownsDatabaseEndpoints(document) {
				continue
			}
			for _, required := range []string{
				"SPRING_DATASOURCE_URL", "SPRING_DATASOURCE_USERNAME", "SPRING_DATASOURCE_PASSWORD",
			} {
				if !strings.Contains(document, "name: "+required) {
					t.Errorf("%s: the workload sets no %s; the service's database-backed endpoints are gated on it and would silently not exist",
						file, required)
				}
			}
			if !strings.Contains(document, "name: commerce-db") {
				t.Errorf("%s: the workload takes no value from the commerce-db Secret", file)
			}
		}
	}
}

// ownsDatabaseEndpoints reports whether a Deployment serves the API itself.
//
// Two kinds of workload do not:
//   - the three frontends: their container is nginx, and every database-backed
//     endpoint they expose is a proxy to a service that holds the datasource;
//   - the AI gateway and query-api: the gateway keeps no state at all (balance,
//     keys and bills are billing's), and query-api reads ClickHouse, whose
//     credentials are a different Secret with different keys.
//
// Reading that from the image name is exact — a `my-market/<app>-web` image is
// the static site by construction, and the other two are Go services with no
// Spring datasource — whereas reading it from the absence of an env key would
// quietly exempt any workload whose datasource was accidentally dropped, which
// is the defect this file's test exists to catch.
func ownsDatabaseEndpoints(document string) bool {
	if webImage.MatchString(document) {
		return false
	}
	return !statelessImage.MatchString(document)
}

var webImage = regexp.MustCompile(`(?m)^\s+image:\s*my-market/[a-z]+-web:`)

// statelessImage matches the two services that hold no relational datasource.
var statelessImage = regexp.MustCompile(`(?m)^\s+image:\s*my-market/(gateway|query-api):`)

// Fails if a rendered workload still carries the base's placeholder tag.
//
// The base declares `my-market/<svc>:0.1.0` so a bare `kubectl kustomize` of the
// base renders something schema-valid. An overlay that forgets to set a tag for
// one image deploys a workload whose image was never built: ImagePullBackOff on
// every replica, while the manifest review looks clean. The canary overlay had
// exactly this shape — it set trade-service and left core, edge and the
// migration Job on tags no build produces.
func TestEveryOverlayChoosesEveryImageTag(t *testing.T) {
	kubectl, err := lookPath(t)
	if err != nil {
		t.Skip("kubectl not installed: the render check needs it")
	}
	const placeholder = ":0.1.0"
	for _, overlay := range []string{"../overlays/dev", "../overlays/canary"} {
		rendered, err := render(t, kubectl, overlay)
		if err != nil {
			t.Fatalf("render %s: %v", overlay, err)
		}
		for _, document := range documents(t, rendered) {
			for _, match := range regexp.MustCompile(`(?m)^\s+image:\s*(\S+)\s*$`).
				FindAllStringSubmatch(document, -1) {
				if strings.HasSuffix(match[1], placeholder) {
					t.Errorf("%s deploys %s, the base's placeholder tag; the overlay must choose a tag a build produces",
						overlay, match[1])
				}
			}
		}
	}
}

// Fails if a rendered manifest names a service in a namespace that the overlay
// does not deploy into, unless the dependency is supplied by a manifest in the
// same overlay.
//
// Found in the Kind smoke: the base ConfigMap pinned the issuer to
// keycloak.my-market.svc and the broker to rocketmq-proxy.my-market.svc, while
// both overlays deploy into my-market-dev / my-market-canary. Nothing in the
// cluster owned the name my-market, so every edge and trade pod died with
// UnknownHostException — a rendered, schema-valid manifest that cannot start.
// The base is where the names live, but the namespace is the overlay's, so a
// hardcoded foreign namespace can only be wrong.
func TestRenderedManifestsOnlyNameTheirOwnNamespace(t *testing.T) {
	kubectl, err := lookPath(t)
	if err != nil {
		t.Skip("kubectl not installed: the render check needs it")
	}
	// A service in <ns>.svc, or a namespaceSelector naming a dependency
	// namespace. Both are places a dependency's location is written down.
	serviceName := regexp.MustCompile(`[a-z0-9-]+\.([a-z0-9-]+)\.svc(?:\.cluster\.local)?`)
	selectorName := regexp.MustCompile(`(?m)^\s+kubernetes\.io/metadata\.name:\s*(\S+)`)

	for _, overlay := range []string{"../overlays/dev", "../overlays/canary"} {
		rendered, err := render(t, kubectl, overlay)
		if err != nil {
			t.Fatalf("render %s: %v", overlay, err)
		}
		// The overlay's own namespace, plus the ones it legitimately talks to
		// (DNS lives in kube-system, the ingress controller in ingress-nginx).
		own := field(documents(t, rendered)[0], "namespace")
		if own == "" {
			for _, document := range documents(t, rendered) {
				if strings.Contains(document, "kind: Deployment") {
					own = field(document, "namespace")
					break
				}
			}
		}
		allowed := map[string]bool{own: true, "kube-system": true, "ingress-nginx": true}

		for _, document := range documents(t, rendered) {
			for _, match := range serviceName.FindAllStringSubmatch(document, -1) {
				if !allowed[match[1]] {
					t.Errorf("%s names %s in namespace %q, but the overlay deploys into %q; the name resolves only if something else creates that namespace",
						overlay, match[0], match[1], own)
				}
			}
			for _, match := range selectorName.FindAllStringSubmatch(document, -1) {
				// Only namespaceSelectors carry this key; pod selectors use
				// app.kubernetes.io/name.
				if !strings.Contains(document, "namespaceSelector") {
					continue
				}
				if !allowed[match[1]] {
					t.Errorf("%s selects namespace %q, but the overlay deploys into %q; the selector matches nothing",
						overlay, match[1], own)
				}
			}
		}
	}
}

// Fails if a Deployment runs under the namespace's default service account.
//
// The package comment and acceptance doc claim every service has its own
// ServiceAccount, but none existed: a workload with no serviceAccountName runs
// as `default`, which any pod in the namespace can also assume, and which
// grants whatever the namespace default grants. A per-service account is what
// makes a token's identity the workload's own, and what a per-service RBAC
// binding would attach to.
func TestEveryDeploymentUsesItsOwnServiceAccount(t *testing.T) {
	names := map[string]bool{}
	for _, body := range manifests(t, ".") {
		for _, document := range strings.Split(body, "\n---\n") {
			if !strings.Contains(document, "kind: ServiceAccount") {
				continue
			}
			if match := regexp.MustCompile(`(?m)^\s*name:\s*(\S+)\s*$`).FindStringSubmatch(document); match != nil {
				names[match[1]] = true
			}
		}
	}
	if len(names) == 0 {
		t.Fatal("no ServiceAccount is declared; every workload would run as the namespace default")
	}

	workloads := 0
	for name, body := range manifests(t, ".") {
		for _, document := range deploymentDocuments(body) {
			if !strings.Contains(document, "kind: Deployment") {
				continue
			}
			workloads++
			match := regexp.MustCompile(`serviceAccountName:\s*(\S+)`).FindStringSubmatch(document)
			if match == nil {
				t.Errorf("%s: a Deployment declares no serviceAccountName", name)
				continue
			}
			if match[1] == "default" {
				t.Errorf("%s: a Deployment runs as the namespace default account", name)
			}
			if !names[match[1]] {
				t.Errorf("%s: Deployment names service account %q, which no manifest declares", name, match[1])
			}
		}
	}
	if workloads == 0 {
		t.Fatal("no Deployment was found")
	}
}
