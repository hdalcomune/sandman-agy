package batch

import (
	"bytes"
	"strings"
	"testing"
)

func TestAntigravityOutput_RendersStreamAndCapturesSignals(t *testing.T) {
	stdout, stderr := newAntigravityOutputs("plan")
	var out, errBuf bytes.Buffer
	stdout.setDestination(&out)
	stderr.setDestination(&errBuf)

	progressCount := 0
	modelProgressCount := 0
	sessionObserved := 0
	stdout.(progressObserver).setProgress(func() { progressCount++ })
	stdout.(modelProgressObserver).setModelProgress(func() { modelProgressCount++ })
	stdout.(sessionObserver).setSessionObserved(func() { sessionObserved++ })

	stream := strings.Join([]string{
		`{"event":"init","init":{"conversation_id":"conv-abc-123","permission_mode":"always-proceed","model":"gemini-3.8-flash-high"}}`,
		`{"event":"step_update","step_update":{"conversation_id":"conv-abc-123","state":"ACTIVE","step_type":"agent_response","text_delta":"Checking "}}`,
		`{"event":"step_update","step_update":{"conversation_id":"conv-abc-123","state":"DONE","step_type":"agent_response","text_delta":"tests."}}`,
		`{"event":"step_update","step_update":{"conversation_id":"conv-abc-123","state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"go test ./..."},"output":"ok"}}}`,
		`{"event":"result","result":{"conversation_id":"conv-abc-123","status":"SUCCESS","response":"Checking tests.","num_turns":1,"duration_seconds":2.5,"denied_actions":["write_file(/etc/hosts)"]}}`,
	}, "\n") + "\n"

	if _, err := stdout.Write([]byte(stream)); err != nil {
		t.Fatal(err)
	}
	if err := stdout.Flush(); err != nil {
		t.Fatal(err)
	}

	if stdout.SessionID() != "conv-abc-123" {
		t.Fatalf("SessionID = %q, want conv-abc-123", stdout.SessionID())
	}
	if sessionObserved != 1 {
		t.Fatalf("sessionObserved = %d, want 1", sessionObserved)
	}
	if progressCount == 0 || modelProgressCount == 0 {
		t.Fatalf("progress/modelProgress = %d/%d, want >0", progressCount, modelProgressCount)
	}
	denials := parsersPermissionDenials(stdout, stderr)
	if len(denials) != 1 || denials[0] != "write_file(/etc/hosts)" {
		t.Fatalf("permission denials = %v", denials)
	}
	rendered := out.String()
	for _, want := range []string{
		"Antigravity CLI · model gemini-3.8-flash-high · permissions always-proceed · session conv-abc-123",
		"Checking tests.",
		"$ go test ./...",
		"Permission denied: write_file(/etc/hosts)",
		"Result: success · 1 turn · 2.5s",
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("rendered output missing %q:\n%s", want, rendered)
		}
	}
}

func TestAntigravityOutput_StopsOnReadOnlyPlanMode(t *testing.T) {
	stdout, _ := newAntigravityOutputs("plan")
	var out bytes.Buffer
	stdout.setDestination(&out)
	stopped := 0
	stdout.(permissionModeGuard).setPermissionModeStop(func() { stopped++ })

	_, _ = stdout.Write([]byte(`{"event":"init","init":{"conversation_id":"conv-plan","permission_mode":"plan"}}` + "\n"))
	_ = stdout.Flush()

	if stopped != 1 {
		t.Fatalf("stopped = %d, want 1", stopped)
	}
	if got := parsersReadOnlyPermissionMode(stdout); got == nil || got.Mode != "plan" {
		t.Fatalf("ReadOnlyPermissionMode = %+v, want plan", got)
	}
}

func TestAntigravityOutput_DetectsAuthAndQuotaFailures(t *testing.T) {
	t.Run("quota limit on result", func(t *testing.T) {
		stdout, _ := newAntigravityOutputs("plan")
		var out bytes.Buffer
		stdout.setDestination(&out)
		triggered := 0
		stdout.(usageLimitObserver).setUsageLimit(func() { triggered++ })

		_, _ = stdout.Write([]byte(`{"event":"result","result":{"conversation_id":"conv-q","status":"ERROR","error":"429 RESOURCE_EXHAUSTED: quota exceeded"}}` + "\n"))
		_ = stdout.Flush()

		if !stdout.UsageLimitReached() || triggered != 1 {
			t.Fatalf("UsageLimitReached=%t triggered=%d, want true/1", stdout.UsageLimitReached(), triggered)
		}
	})

	t.Run("auth failure on stderr", func(t *testing.T) {
		stdout, stderr := newAntigravityOutputs("plan")
		var out, errBuf bytes.Buffer
		stdout.setDestination(&out)
		stderr.setDestination(&errBuf)

		_, _ = stderr.Write([]byte("Error: authentication required; please sign in\n"))
		_ = stderr.Flush()

		if !parsersFailedAuthentication(stdout, stderr) {
			t.Fatal("expected authentication failure to be detected from stderr")
		}
	})
}
