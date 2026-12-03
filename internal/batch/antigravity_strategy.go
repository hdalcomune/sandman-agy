package batch

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/rafaelromao/sandman/internal/shellenv"
)

// antigravityStrategy runs the unmodified Google Antigravity CLI (`agy`) in
// bidirectional stream-json mode (`--input-format stream-json --output-format stream-json`).
// It reuses the exact conversation recorded in session.json through
// --conversation, relies on Antigravity's native context management instead of
// context rollover, renders stream-json events as readable lines, and
// recognises quota / usage-limit failures on the terminal result record.
type antigravityStrategy struct {
	builtInCommand bool
	// readOnlyModes are the preset's permission modes in which a session
	// cannot change anything; a session starting in one is stopped.
	readOnlyModes []string
}

// antigravityEffortSuffixes are the reasoning-effort suffixes that agy bakes
// into its model slugs (e.g. gemini-4-neon-medium). Passing --effort alongside
// a suffixed model causes agy to reject the launch with a conflict error.
var antigravityEffortSuffixes = []string{"-xhigh", "-medium", "-high", "-low", "-max"}

func (s antigravityStrategy) ModelFlag(model, variant string) string {
	if !s.builtInCommand {
		return ""
	}
	if model == "" {
		if variant == "" {
			return ""
		}
		return "--effort " + shellenv.Quote(variant)
	}
	if variant == "" {
		return "--model " + shellenv.Quote(model)
	}
	lower := strings.ToLower(model)
	for _, suffix := range antigravityEffortSuffixes {
		if strings.HasSuffix(lower, suffix) {
			base := model[:len(model)-len(suffix)]
			return "--model " + shellenv.Quote(base+"-"+strings.ToLower(variant))
		}
	}
	return "--model " + shellenv.Quote(model) + " --effort " + shellenv.Quote(variant)
}

// VariantFlag returns "" because ModelFlag resolves model and effort together
// so an effort-suffixed model slug (such as gemini-4-neon-medium) never
// conflicts with --effort.
func (antigravityStrategy) VariantFlag(string) string {
	return ""
}

// PermissionFlag renders the launch's Antigravity CLI execution mode.
// Antigravity CLI does not expose a command-line edit-directory allow-list,
// so editDir is left to the host settings and only an explicit permission_mode
// is rendered as --mode.
func (s antigravityStrategy) PermissionFlag(mode, editDir string) string {
	if !s.builtInCommand || editDir != "" || mode == "" {
		return ""
	}
	return "--mode " + shellenv.Quote(mode)
}

func (antigravityStrategy) LaunchEnv(env map[string]string, _, _ string) map[string]string {
	return env
}

// PrepareLaunch selects the exact conversation recorded in the prior Run's
// session.json, rendered as --conversation. Antigravity CLI's
// working-directory-scoped --continue is never used because container
// worktrees share /workspace and sibling runs must not cross-contaminate.
func (s antigravityStrategy) PrepareLaunch(run *AgentRun) (string, bool) {
	if !s.builtInCommand || !run.reuseSession {
		return "", false
	}
	identity, found, err := priorAgentSession(run.layout, run.previousBatchID, run.previousRunID, antigravitySessionKind)
	if found && !antigravitySessionIDPattern.MatchString(identity.SessionID) {
		found, err = false, fmt.Errorf("invalid Antigravity CLI session id %q", identity.SessionID)
	}
	if err != nil {
		run.warnSession(err)
	}
	if !found {
		return "", false
	}
	return identity.SessionID, false
}

// antigravitySessionIDPattern validates recorded conversation IDs (UUIDs or
// opaque safe identifiers) before rendering them onto the command line.
var antigravitySessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// RetryAfterMissingSession relaunches once without a session selector when
// the recorded conversation no longer exists.
func (s antigravityStrategy) RetryAfterMissingSession(run *AgentRun, priorSession string, execErr error, stdout, stderr outputParser) bool {
	return execErr != nil && s.builtInCommand && run.reuseSession && priorSession != "" && sessionNotFound(stdout, stderr)
}

// antigravitySessionKind is the Antigravity CLI session identity recorded in a
// Run's session.json.
var antigravitySessionKind = agentSessionKind{protocol: "antigravity-session/v1", provider: "antigravity"}

// PersistSession records the conversation ID Antigravity CLI reported.
func (s antigravityStrategy) PersistSession(run *AgentRun, stdout, stderr outputParser) {
	if !s.builtInCommand {
		return
	}
	run.persistSession(antigravitySessionKind, firstSessionID(stdout, stderr))
}

// NewOutputParsers renders the built-in command's stream-json into readable
// lines. Custom commands keep their own output untouched.
func (s antigravityStrategy) NewOutputParsers(io.Writer) (outputParser, outputParser) {
	if !s.builtInCommand {
		return nil, nil
	}
	return newAntigravityOutputs(s.readOnlyModes...)
}

func (s antigravityStrategy) CIRerunAction(stdout, stderr outputParser) *ciRerunActionEvidence {
	if !s.builtInCommand {
		return nil
	}
	return ciRerunActionFromParsers(stdout, stderr)
}

func (antigravityStrategy) ContextRolloverDetector([]string, func()) *contextRolloverDetector {
	return nil
}

func (antigravityStrategy) UsageLimitRule() func(string) bool { return antigravityUsageLimitLine }

// UsageLimitRecordRule is nil: a custom command keeps the line rule only.
func (antigravityStrategy) UsageLimitRecordRule() func(string) bool { return nil }

func (s antigravityStrategy) AwaitsUsageLimit() bool { return s.builtInCommand }

// UsageLimitResetAt returns the zero time: Antigravity CLI currently uses
// Sandman's ten-minute fallback polling until provider reset timestamps are
// verified in live stream-json captures.
func (antigravityStrategy) UsageLimitResetAt(outputParser, outputParser, time.Time) time.Time {
	return time.Time{}
}

// antigravityUsageLimitLiterals are the documented Antigravity / Gemini quota
// and rate-limit error phrases that recover within Sandman's usage-limit
// waiting window (such as Google AI Pro's rolling 5-hour quota).
var antigravityUsageLimitLiterals = []string{
	"resource_exhausted",
	"resource has been exhausted",
	"quota exceeded",
	"quota limit",
	"usage limit",
	"rate limit",
	"too many requests",
}

// antigravityUsageLimitLine recognises a usage-limit failure on the terminal
// stream-json `result` event with a non-SUCCESS status. Only that event
// qualifies so agent prose echoing the same phrase never triggers quota wait.
func antigravityUsageLimitLine(line string) bool {
	line = normalizeContextRolloverLine(line)
	if !strings.HasPrefix(line, "{") {
		return false
	}
	var envelope struct {
		Event  string `json:"event"`
		Status string `json:"status"`
		Error  string `json:"error"`
		Result *struct {
			Status string `json:"status"`
			Error  string `json:"error"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(line), &envelope); err != nil {
		return false
	}
	if envelope.Event != "result" {
		return false
	}
	status := envelope.Status
	errText := envelope.Error
	if envelope.Result != nil {
		if envelope.Result.Status != "" {
			status = envelope.Result.Status
		}
		if envelope.Result.Error != "" {
			errText = envelope.Result.Error
		}
	}
	if strings.EqualFold(status, "SUCCESS") || status == "" {
		return false
	}
	if errText == "" {
		return antigravityUsageLimitText(line)
	}
	return antigravityUsageLimitText(errText)
}

func antigravityUsageLimitText(text string) bool {
	lower := strings.ToLower(text)
	for _, literal := range antigravityUsageLimitLiterals {
		if strings.Contains(lower, literal) {
			return true
		}
	}
	return false
}

// antigravityAuthFailureLiterals are Antigravity CLI's messages for a session
// that cannot authenticate: missing keyring login, expired OAuth session, or
// missing/invalid GEMINI_API_KEY.
var antigravityAuthFailureLiterals = []string{
	"authentication required",
	"not authenticated",
	"not logged in",
	"please sign in",
	"gemini_api_key is not set",
	"invalid api key",
	"secret keyring is locked",
	"oauth token expired",
	"failed to authenticate",
}

func antigravityAuthFailureText(text string) bool {
	lower := strings.ToLower(text)
	for _, literal := range antigravityAuthFailureLiterals {
		if strings.Contains(lower, literal) {
			return true
		}
	}
	return false
}

func antigravitySessionNotFoundText(text string) bool {
	lower := strings.ToLower(text)
	if strings.Contains(lower, "trajectory not found") || strings.Contains(lower, "session not found") {
		return true
	}
	return strings.Contains(lower, "conversation") && strings.Contains(lower, "not found")
}
