package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestBuiltInAgentPresets_AntigravityRunsStreamJSON(t *testing.T) {
	preset, ok := BuiltInAgentPresets["antigravity"]
	if !ok {
		t.Fatal("antigravity preset missing")
	}
	wantCommand := `jq -Rsc '{"event":"user","message":{"content":.}}' < "{{.PromptFile}}" | agy --input-format stream-json --output-format stream-json{{if .SessionFlag}} --conversation {{.SessionFlag}}{{end}}{{if .DangerouslySkipPermissions}} --dangerously-skip-permissions{{end}}{{if .PermissionFlag}} {{.PermissionFlag}}{{end}}{{if .ModelFlag}} {{.ModelFlag}}{{end}}{{if .VariantFlag}} {{.VariantFlag}}{{end}}`
	if preset.Command != wantCommand {
		t.Fatalf("antigravity command template:\n got %s\nwant %s", preset.Command, wantCommand)
	}
	if preset.DisplayName != "Antigravity CLI" || preset.DefaultModel != "gemini-3.8-flash-high" {
		t.Fatalf("display name/default model = %q/%q, want Antigravity CLI/gemini-3.8-flash-high", preset.DisplayName, preset.DefaultModel)
	}
	wantEnv := map[string]string{
		"AGY_CLI_DISABLE_AUTO_UPDATE": "true",
	}
	if !reflect.DeepEqual(preset.Env, wantEnv) {
		t.Fatalf("antigravity env = %v, want %v", preset.Env, wantEnv)
	}
	if !reflect.DeepEqual(preset.ConfigDirs, []string{"~/.gemini/antigravity-cli", "~/.agents"}) {
		t.Fatalf("antigravity config dirs = %v", preset.ConfigDirs)
	}
	if preset.CredentialEnv != "GEMINI_API_KEY" {
		t.Fatalf("credential env = %q, want GEMINI_API_KEY", preset.CredentialEnv)
	}
	if preset.KeychainAuth {
		t.Fatal("antigravity preset must not set keychain_auth=true so container runs with GEMINI_API_KEY are not blocked")
	}
	if !reflect.DeepEqual(preset.PermissionModes, []string{"default", "auto", "accept-edits"}) {
		t.Fatalf("permission modes = %v", preset.PermissionModes)
	}
	if !reflect.DeepEqual(preset.ReadOnlyPermissionModes, []string{"plan"}) {
		t.Fatalf("read-only permission modes = %v", preset.ReadOnlyPermissionModes)
	}
	for _, excluded := range []string{"~/.gemini/antigravity-cli/updater", "~/.gemini/antigravity-cli/logs", "~/.gemini/antigravity-cli/cache", "~/.gemini/antigravity-cli/scratch"} {
		if !containsString(preset.SnapshotExcludes, excluded) {
			t.Errorf("antigravity snapshot excludes %v missing %s", preset.SnapshotExcludes, excluded)
		}
	}
}

func TestLoad_AntigravityDefaultAgentAndPermissionModes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	content := "agent: antigravity\nsandbox: worktree\nreview_agent: antigravity\nagents:\n  antigravity:\n    permission_mode: accept-edits\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.DefaultReviewModel != "gemini-3.8-flash-high" {
		t.Fatalf("review_model = %q, want gemini-3.8-flash-high", cfg.DefaultReviewModel)
	}
	agent, err := cfg.ResolveAgentProvider(cfg.DefaultAgent)
	if err != nil {
		t.Fatalf("resolve antigravity: %v", err)
	}
	if agent.Preset != "antigravity" || agent.Command != BuiltInAgentPresets["antigravity"].Command {
		t.Fatalf("resolved antigravity agent = %+v", agent)
	}
	if agent.PermissionMode != "accept-edits" {
		t.Fatalf("permission mode = %q, want accept-edits", agent.PermissionMode)
	}

	// plan mode is rejected as read-only for unattended runs.
	badPath := filepath.Join(t.TempDir(), "bad-config.yaml")
	if err := os.WriteFile(badPath, []byte("agent: antigravity\nagents:\n  antigravity:\n    permission_mode: plan\n"), 0o644); err != nil {
		t.Fatalf("write bad config: %v", err)
	}
	_, err = Load(badPath)
	if err == nil || !strings.Contains(err.Error(), "plan") {
		t.Fatalf("Load(plan) error = %v, want rejection mentioning plan", err)
	}
}
