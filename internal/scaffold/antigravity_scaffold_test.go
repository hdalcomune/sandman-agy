package scaffold

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rafaelromao/sandman/internal/config"
)

func TestScaffold_AntigravityAgentScaffoldsConfigAndDockerfile(t *testing.T) {
	dir := t.TempDir()
	var summary bytes.Buffer
	s := &Scaffolder{}
	if err := s.Scaffold(dir, Options{BuildTools: "generic", Agent: "antigravity", Writer: &summary}, &fakePrompter{confirm: true}); err != nil {
		t.Fatalf("scaffold: %v", err)
	}

	cfg, err := config.Load(filepath.Join(dir, ".sandman", "config.yaml"))
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	wantModel := config.DefaultModelForAgent("antigravity")
	if cfg.DefaultAgent != "antigravity" || cfg.DefaultModel != wantModel || cfg.DefaultReviewAgent != "antigravity" || cfg.DefaultReviewModel != wantModel {
		t.Fatalf("agent/model/review_agent/review_model = %q/%q/%q/%q, want antigravity/%q/antigravity/%q",
			cfg.DefaultAgent, cfg.DefaultModel, cfg.DefaultReviewAgent, cfg.DefaultReviewModel, wantModel, wantModel)
	}

	data, err := os.ReadFile(filepath.Join(dir, ".sandman", "Dockerfile"))
	if err != nil {
		t.Fatalf("read Dockerfile: %v", err)
	}
	dockerfile := string(data)
	for _, want := range []string{
		"# sandman default-agent: antigravity\n",
		"# sandman installed-agents: antigravity\n",
		"RUN curl -fsSL https://antigravity.google/cli/install.sh | bash -s -- --dir /usr/local/bin\n",
	} {
		if !strings.Contains(dockerfile, want) {
			t.Errorf("Dockerfile missing %q, got:\n%s", want, dockerfile)
		}
	}
	if strings.Contains(dockerfile, "npm install -g antigravity-cli") {
		t.Errorf("antigravity Dockerfile must not use npm install:\n%s", dockerfile)
	}
	if !strings.Contains(summary.String(), "Agent:    antigravity-cli@"+DefaultBuiltInAgentVersion("antigravity")) {
		t.Errorf("init summary = %q, want antigravity-cli version pin", summary.String())
	}
	if err := ValidateDockerfileMetadata(dir, "generic", "antigravity", []string{"antigravity"}); err != nil {
		t.Fatalf("scaffolded antigravity Dockerfile does not validate: %v", err)
	}
}
