package compose_test

import (
	"os"
	"strings"
	"testing"
)

func TestAgentCommerceToolsPointAtTradeService(t *testing.T) {
	agent := section(t, compose(t), "agent")
	if !strings.Contains(agent, "COMMERCE_TRADE_URL: ${COMMERCE_TRADE_URL-http://trade-service:8080}") {
		t.Fatal("agent does not default COMMERCE_TRADE_URL to trade-service; buyer commerce tools stay disabled")
	}
	if strings.Contains(agent, "COMMERCE_TRADE_URL:-http://trade-service:8080") {
		t.Fatal("COMMERCE_TRADE_URL uses :- so an explicit empty value cannot disable commerce tools")
	}
	example, err := os.ReadFile(".env.example")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(example), "\nCOMMERCE_TRADE_URL=http://trade-service:8080\n") {
		t.Fatal(".env.example does not enable COMMERCE_TRADE_URL for the local stack")
	}
}

func TestSubagentsExposeCommerceReadSubagentWiring(t *testing.T) {
	composeBody := compose(t)
	agent := section(t, composeBody, "agent")
	if !strings.Contains(agent, "AGENT_SUBAGENTS: ${AGENT_SUBAGENTS:-http://subagents:9106/a2a/knowledge,http://subagents:9106/a2a/commerce,http://subagents:9106/a2a/billing}") {
		t.Fatal("agent does not register the knowledge, commerce and billing subagent URLs by default")
	}
	subagents := section(t, composeBody, "subagents")
	for _, want := range []string{
		"SUBAGENTS_COMMERCE_PUBLIC_URL: http://subagents:9106/a2a/commerce",
		"COMMERCE_TRADE_URL: ${COMMERCE_TRADE_URL-http://trade-service:8080}",
		"SUBAGENTS_BILLING_PUBLIC_URL: http://subagents:9106/a2a/billing",
		"BILLING_ADMIN_ADDR: ${BILLING_ADMIN_ADDR-http://billing:9103}",
	} {
		if !strings.Contains(subagents, want) {
			t.Fatalf("subagents compose config missing %q", want)
		}
	}
	example, err := os.ReadFile(".env.example")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(example), "\nAGENT_SUBAGENTS=http://subagents:9106/a2a/knowledge,http://subagents:9106/a2a/commerce,http://subagents:9106/a2a/billing\n") {
		t.Fatal(".env.example does not register knowledge, commerce and billing subagent URLs")
	}
}

func TestAgentDeploymentsPackageAndLoadKnowledgeCorpus(t *testing.T) {
	agent := section(t, compose(t), "agent")
	for _, want := range []string{
		"AGENT_KNOWLEDGE_ENABLED: ${AGENT_KNOWLEDGE_ENABLED:-1}",
		"AGENT_KNOWLEDGE_DIR: ${AGENT_KNOWLEDGE_DIR:-/knowledge/platform}",
	} {
		if !strings.Contains(agent, want) {
			t.Fatalf("agent compose config missing %q", want)
		}
	}
	example, err := os.ReadFile(".env.example")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"\nAGENT_KNOWLEDGE_ENABLED=1\n",
		"\nAGENT_KNOWLEDGE_DIR=/knowledge/platform\n",
	} {
		if !strings.Contains(string(example), want) {
			t.Fatalf(".env.example missing %q", want)
		}
	}
	dockerfile, err := os.ReadFile("../docker/go-service.Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(dockerfile), "COPY --from=build /src/services/agent/knowledge/platform /knowledge/platform") {
		t.Fatal("go-service image does not copy the platform knowledge corpus to /knowledge/platform")
	}
	if excluded(dockerignoreRules(t), "services/agent/knowledge/platform") {
		t.Fatal(".dockerignore excludes the platform knowledge corpus from the image build context")
	}
}
