package batch

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rafaelromao/sandman/internal/config"
	"github.com/rafaelromao/sandman/internal/github"
	"github.com/rafaelromao/sandman/internal/paths"
	"github.com/rafaelromao/sandman/internal/prompt"
)

func TestAntigravityStrategy_FlagsAndUsageLimits(t *testing.T) {
	builtIn := config.BuiltInAgentPresets["antigravity"].Command
	strategy := strategyFor("antigravity", builtIn)

	if got := strategy.ModelFlag("gemini-4-neon-medium", ""); got != "--model 'gemini-4-neon-medium'" {
		t.Fatalf("ModelFlag(model only) = %q", got)
	}
	if got := strategy.ModelFlag("gemini-4-neon-medium", "high"); got != "--model 'gemini-4-neon-high'" {
		t.Fatalf("ModelFlag(suffixed model + variant) = %q, want --model 'gemini-4-neon-high'", got)
	}
	if got := strategy.ModelFlag("gemini-4-neon", "xhigh"); got != "--model 'gemini-4-neon' --effort 'xhigh'" {
		t.Fatalf("ModelFlag(base model + variant) = %q", got)
	}
	if got := strategy.ModelFlag("", "xhigh"); got != "--effort 'xhigh'" {
		t.Fatalf("ModelFlag(variant only) = %q", got)
	}
	if got := strategy.VariantFlag("xhigh"); got != "" {
		t.Fatalf("VariantFlag = %q, want empty (folded into ModelFlag)", got)
	}
	if got := strategy.PermissionFlag("accept-edits", ""); got != "--mode 'accept-edits'" {
		t.Fatalf("PermissionFlag(accept-edits) = %q", got)
	}
	if got := strategy.PermissionFlag("accept-edits", ".sandman"); got != "" {
		t.Fatalf("PermissionFlag with editDir = %q, want empty", got)
	}
	if !strategy.AwaitsUsageLimit() {
		t.Fatal("built-in antigravity strategy must await usage limits")
	}

	custom := strategyFor("antigravity", "agy -p 'custom'")
	if custom.ModelFlag("gemini-4-neon-high", "") != "" || custom.VariantFlag("high") != "" || custom.PermissionFlag("auto", "") != "" {
		t.Fatal("custom command under antigravity preset must not inject flags")
	}
	if custom.AwaitsUsageLimit() {
		t.Fatal("custom command under antigravity preset must not await usage limits")
	}

	rule := strategy.UsageLimitRule()
	if !rule(`{"event":"result","result":{"status":"ERROR","error":"RESOURCE_EXHAUSTED: Resource has been exhausted (e.g. check quota)."}}`) {
		t.Fatal("expected RESOURCE_EXHAUSTED result to trigger usage limit")
	}
	if rule(`{"event":"result","result":{"status":"SUCCESS","response":"RESOURCE_EXHAUSTED in prose"}}`) {
		t.Fatal("SUCCESS result mentioning RESOURCE_EXHAUSTED must not trigger usage limit")
	}
	if rule(`{"event":"step_update","step_update":{"text_delta":"quota exceeded"}}`) {
		t.Fatal("step_update prose must not trigger usage limit")
	}
}

func TestAntigravityStrategy_CommandRenderingAndSessionReuse(t *testing.T) {
	root := t.TempDir()
	layout := paths.NewLayout(&config.Config{}, root)
	runFolder := filepath.Join(root, "run")
	const priorID = "199367a2-4c1a-4b2d-9a55-2f0e8d3b7c11"
	if err := writeAgentSession(layout.RunSessionPath("prior-batch", "prior-run"), antigravitySessionKind, priorID); err != nil {
		t.Fatal(err)
	}

	sb := &opencodeSequenceSandbox{
		fakeSandbox: fakeSandbox{workDir: filepath.Join(root, "worktree")},
		results: []opencodeExecResult{
			{
				stdout: `{"event":"init","init":{"conversation_id":"` + priorID + `","permission_mode":"always-proceed","model":"gemini-4-neon-high"}}` + "\n" +
					`{"event":"step_update","step_update":{"conversation_id":"` + priorID + `","state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"go test ./..."},"output":"ok"}}}` + "\n" +
					`{"event":"result","result":{"conversation_id":"` + priorID + `","status":"SUCCESS","response":"All tests pass.","num_turns":2,"duration_seconds":4.2}}` + "\n",
			},
		},
	}

	skip := true
	run := NewAgentRunWithLayout(&github.Issue{Number: 7, Title: "Agy"}, "7-agy", sb, layout)
	run.preset = "antigravity"
	run.model = "gemini-4-neon-medium"
	run.variant = "high"
	run.dangerouslySkipPermissions = &skip
	run.env = map[string]string{"AGY_CLI_DISABLE_AUTO_UPDATE": "true"}
	run.reuseSession = true
	run.previousBatchID = "prior-batch"
	run.previousRunID = "prior-run"
	run.batchID = "current-batch"
	run.runID = "run-1"
	run.runFolder = runFolder
	run.outputWriter = &bytes.Buffer{}

	result := run.Run(context.Background(), &spyRenderer{result: "task"}, config.BuiltInAgentPresets["antigravity"].Command, prompt.RenderConfig{})
	if result.Status != "success" {
		t.Fatalf("status = %q, want success (result=%+v)", result.Status, result)
	}
	if len(sb.commands) != 1 {
		t.Fatalf("commands = %d, want 1", len(sb.commands))
	}
	cmd := sb.commands[0]
	for _, want := range []string{
		`export AGY_CLI_DISABLE_AUTO_UPDATE=true;`,
		`jq -Rsc '{"event":"user","message":{"content":.}}' < ".sandman/task.md"`,
		`| agy --input-format stream-json --output-format stream-json`,
		`--conversation '` + priorID + `'`,
		`--dangerously-skip-permissions`,
		`--model 'gemini-4-neon-high'`,
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("command missing %q:\n%s", want, cmd)
		}
	}
	if strings.Contains(cmd, "--effort") {
		t.Errorf("suffixed model with variant must not also emit --effort:\n%s", cmd)
	}

	sessionData, err := os.ReadFile(filepath.Join(runFolder, "session.json"))
	if err != nil {
		t.Fatalf("read session.json: %v", err)
	}
	if !strings.Contains(string(sessionData), `"protocol": "antigravity-session/v1"`) || !strings.Contains(string(sessionData), priorID) {
		t.Fatalf("unexpected session.json: %s", sessionData)
	}

	logData, err := os.ReadFile(filepath.Join(runFolder, "run.log"))
	if err != nil {
		t.Fatalf("read run.log: %v", err)
	}
	runLog := string(logData)
	for _, want := range []string{"Antigravity CLI", "$ go test ./...", "All tests pass.", "Result: success · 2 turns · 4.2s"} {
		if !strings.Contains(runLog, want) {
			t.Errorf("run.log missing %q:\n%s", want, runLog)
		}
	}
}

func TestAntigravityStrategy_RetriesFreshAfterMissingConversation(t *testing.T) {
	root := t.TempDir()
	layout := paths.NewLayout(&config.Config{}, root)
	const missingID = "199367a2-0000-0000-0000-000000000000"
	const freshID = "199367a2-1111-1111-1111-111111111111"
	if err := writeAgentSession(layout.RunSessionPath("prior-batch", "prior-run"), antigravitySessionKind, missingID); err != nil {
		t.Fatal(err)
	}

	sb := &opencodeSequenceSandbox{
		fakeSandbox: fakeSandbox{workDir: filepath.Join(root, "worktree")},
		results: []opencodeExecResult{
			{
				stderr: `conversation "` + missingID + `" not found` + "\n",
				err:    errors.New("exit status 1"),
			},
			{
				stdout: `{"event":"init","init":{"conversation_id":"` + freshID + `","permission_mode":"always-proceed"}}` + "\n" +
					`{"event":"result","result":{"conversation_id":"` + freshID + `","status":"SUCCESS","response":"fresh"}}` + "\n",
			},
		},
	}

	run := NewAgentRunWithLayout(&github.Issue{Number: 8, Title: "Fresh"}, "8-fresh", sb, layout)
	run.preset = "antigravity"
	run.reuseSession = true
	run.previousBatchID = "prior-batch"
	run.previousRunID = "prior-run"
	run.batchID = "current-batch"
	run.runID = "run-2"
	run.runFolder = filepath.Join(root, "run")
	run.outputWriter = &bytes.Buffer{}

	result := run.Run(context.Background(), &spyRenderer{result: "task"}, config.BuiltInAgentPresets["antigravity"].Command, prompt.RenderConfig{})
	if result.Status != "success" {
		t.Fatalf("status = %q, want success", result.Status)
	}
	if len(sb.commands) != 2 {
		t.Fatalf("commands = %d, want 2 (initial resume + fresh retry)", len(sb.commands))
	}
	if !strings.Contains(sb.commands[0], "--conversation '"+missingID+"'") {
		t.Fatalf("first command missing --conversation: %s", sb.commands[0])
	}
	if strings.Contains(sb.commands[1], "--conversation") || strings.Contains(sb.commands[1], "--continue") {
		t.Fatalf("second command must start fresh without session selector: %s", sb.commands[1])
	}
}
