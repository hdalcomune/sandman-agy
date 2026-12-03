package batch

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
)

// antigravityOutput renders Antigravity CLI's stream-json NDJSON events into
// readable lines for the terminal and run.log, in the same style as OpenCode
// and Claude Code: agent text, one-line tool labels, tool errors, permission
// denials, and a closing Result summary. Non-JSON lines (such as stderr
// diagnostics) pass through unchanged.
type antigravityOutput struct {
	dst           io.Writer
	progress      func()
	modelProgress func()
	usageLimit    func()
	stopForMode   func()
	stdout        bool
	state         *antigravityOutputState
	buf           bytes.Buffer
}

type antigravityOutputState struct {
	mu                sync.Mutex
	sessionID         string
	sessionNotFound   bool
	onSession         func()
	ciRerunAction     *ciRerunActionEvidence
	usageLimitReached bool
	authFailed        bool
	permissionDenials []string
	streamedText      bool
	inTextLine        bool
	readOnlyMode      *PermissionModeError
	readOnlyModes     []string
}

func antigravityReadOnlyModeDiagnostic(mode string) string {
	return "permission mode " + mode + ": Antigravity CLI cannot make changes; set the agent's permission_mode to a writable mode (such as accept-edits or auto) or pass --dangerously-skip-permissions"
}

func newAntigravityOutputs(readOnlyModes ...string) (outputParser, outputParser) {
	state := &antigravityOutputState{readOnlyModes: readOnlyModes}
	return &antigravityOutput{state: state, stdout: true}, &antigravityOutput{state: state}
}

func (w *antigravityOutput) setDestination(dst io.Writer)        { w.dst = dst }
func (w *antigravityOutput) setProgress(progress func())         { w.progress = progress }
func (w *antigravityOutput) setModelProgress(progress func())    { w.modelProgress = progress }
func (w *antigravityOutput) setUsageLimit(onUsageLimit func())   { w.usageLimit = onUsageLimit }
func (w *antigravityOutput) setPermissionModeStop(onStop func()) { w.stopForMode = onStop }
func (w *antigravityOutput) setSessionObserved(onSession func()) { w.state.setOnSession(onSession) }
func (w *antigravityOutput) SessionID() string                   { return w.state.getSessionID() }
func (w *antigravityOutput) SessionNotFound() bool               { return w.state.getSessionNotFound() }
func (w *antigravityOutput) UsageLimitReached() bool             { return w.state.getUsageLimitReached() }
func (w *antigravityOutput) AuthenticationFailed() bool          { return w.state.getAuthFailed() }
func (w *antigravityOutput) PermissionDenials() []string         { return w.state.getPermissionDenials() }
func (w *antigravityOutput) ReadOnlyPermissionMode() *PermissionModeError {
	return w.state.getReadOnlyMode()
}
func (w *antigravityOutput) CIRerunAction() *ciRerunActionEvidence { return w.state.getCIRerunAction() }

func (s *antigravityOutputState) setOnSession(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onSession = fn
}

func (s *antigravityOutputState) getSessionID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionID
}

func (s *antigravityOutputState) getSessionNotFound() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionNotFound
}

func (s *antigravityOutputState) getUsageLimitReached() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.usageLimitReached
}

func (s *antigravityOutputState) getAuthFailed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.authFailed
}

func (s *antigravityOutputState) getPermissionDenials() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.permissionDenials...)
}

func (s *antigravityOutputState) getReadOnlyMode() *PermissionModeError {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readOnlyMode
}

func (s *antigravityOutputState) getCIRerunAction() *ciRerunActionEvidence {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ciRerunAction
}

func (s *antigravityOutputState) recordSession(id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	s.mu.Lock()
	if s.sessionID != "" {
		s.mu.Unlock()
		return
	}
	s.sessionID = id
	cb := s.onSession
	s.mu.Unlock()
	if cb != nil {
		cb()
	}
}

func (s *antigravityOutputState) recordReadOnlyMode(mode string) (*PermissionModeError, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readOnlyMode != nil {
		return s.readOnlyMode, false
	}
	s.readOnlyMode = &PermissionModeError{Mode: mode, Diagnostic: antigravityReadOnlyModeDiagnostic(mode)}
	return s.readOnlyMode, true
}

func (s *antigravityOutputState) addPermissionDenial(action string) bool {
	action = strings.TrimSpace(action)
	if action == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if slices.Contains(s.permissionDenials, action) {
		return false
	}
	s.permissionDenials = append(s.permissionDenials, action)
	return true
}

func (w *antigravityOutput) Write(p []byte) (int, error) {
	n, err := w.buf.Write(p)
	if err != nil {
		return n, err
	}
	for {
		line, rest, found := bytes.Cut(w.buf.Bytes(), []byte("\n"))
		if !found {
			break
		}
		lineCopy := append([]byte(nil), line...)
		w.buf.Reset()
		w.buf.Write(rest)
		if err := w.processLine(lineCopy); err != nil {
			return n, err
		}
	}
	return n, nil
}

func (w *antigravityOutput) Flush() error {
	if w.buf.Len() > 0 {
		line := append([]byte(nil), w.buf.Bytes()...)
		w.buf.Reset()
		if err := w.processLine(line); err != nil {
			return err
		}
	}
	return w.finishTextLine()
}

func (w *antigravityOutput) writeOut(text string) error {
	if w.dst == nil || text == "" {
		return nil
	}
	_, err := io.WriteString(w.dst, text)
	return err
}

func (w *antigravityOutput) writeLine(line string) error {
	if err := w.finishTextLine(); err != nil {
		return err
	}
	return w.writeOut(line + "\n")
}

func (w *antigravityOutput) finishTextLine() error {
	w.state.mu.Lock()
	needNewline := w.state.inTextLine
	w.state.inTextLine = false
	w.state.mu.Unlock()
	if needNewline {
		return w.writeOut("\n")
	}
	return nil
}

func (w *antigravityOutput) touchProgress() {
	if w.progress != nil {
		w.progress()
	}
}

func (w *antigravityOutput) touchModelProgress() {
	if w.modelProgress != nil {
		w.modelProgress()
	}
}

type agyStreamEnvelope struct {
	Event          string            `json:"event"`
	ConversationID string            `json:"conversation_id"`
	PermissionMode string            `json:"permission_mode"`
	Model          string            `json:"model"`
	Status         string            `json:"status"`
	Response       string            `json:"response"`
	Error          string            `json:"error"`
	DurationSecs   float64           `json:"duration_seconds"`
	NumTurns       int               `json:"num_turns"`
	DeniedActions  []string          `json:"denied_actions"`
	Init           *agyInitPayload   `json:"init"`
	StepUpdate     *agyStepPayload   `json:"step_update"`
	Result         *agyResultPayload `json:"result"`
}

type agyInitPayload struct {
	ConversationID string `json:"conversation_id"`
	PermissionMode string `json:"permission_mode"`
	Model          string `json:"model"`
	Cwd            string `json:"cwd"`
}

type agyStepPayload struct {
	ConversationID string       `json:"conversation_id"`
	State          string       `json:"state"`
	StepType       string       `json:"step_type"`
	TextDelta      string       `json:"text_delta"`
	ToolName       string       `json:"tool_name"`
	ToolInfo       *agyToolInfo `json:"tool_info"`
}

type agyToolInfo struct {
	Name       string          `json:"name"`
	Parameters json.RawMessage `json:"parameters"`
	Output     string          `json:"output"`
	Error      string          `json:"error"`
}

type agyResultPayload struct {
	ConversationID string   `json:"conversation_id"`
	Status         string   `json:"status"`
	Response       string   `json:"response"`
	Error          string   `json:"error"`
	DurationSecs   float64  `json:"duration_seconds"`
	NumTurns       int      `json:"num_turns"`
	DeniedActions  []string `json:"denied_actions"`
}

func (w *antigravityOutput) processLine(raw []byte) error {
	trimmed := strings.TrimRight(string(raw), "\r")
	candidate := strings.TrimSpace(trimmed)
	if !w.stdout || !strings.HasPrefix(candidate, "{") {
		return w.processPlainLine(trimmed)
	}

	var env agyStreamEnvelope
	if err := json.Unmarshal([]byte(candidate), &env); err != nil || env.Event == "" {
		return w.processPlainLine(trimmed)
	}

	switch env.Event {
	case "init":
		return w.handleInit(env)
	case "step_update":
		return w.handleStepUpdate(env)
	case "result":
		return w.handleResult(env, candidate)
	default:
		w.touchProgress()
		return nil
	}
}

func (w *antigravityOutput) processPlainLine(line string) error {
	if antigravitySessionNotFoundText(line) {
		w.state.mu.Lock()
		w.state.sessionNotFound = true
		w.state.mu.Unlock()
	}
	if antigravityAuthFailureText(line) {
		w.state.mu.Lock()
		w.state.authFailed = true
		w.state.mu.Unlock()
	}
	return w.writeLine(line)
}

func (w *antigravityOutput) handleInit(env agyStreamEnvelope) error {
	convID := env.ConversationID
	permMode := env.PermissionMode
	model := env.Model
	if env.Init != nil {
		if env.Init.ConversationID != "" {
			convID = env.Init.ConversationID
		}
		if env.Init.PermissionMode != "" {
			permMode = env.Init.PermissionMode
		}
		if env.Init.Model != "" {
			model = env.Init.Model
		}
	}
	w.state.recordSession(convID)
	w.touchProgress()

	var parts []string
	parts = append(parts, "Antigravity CLI")
	if model != "" {
		parts = append(parts, "model "+model)
	}
	if permMode != "" {
		parts = append(parts, "permissions "+permMode)
	}
	if convID != "" {
		parts = append(parts, "session "+convID)
	}
	if err := w.writeLine(strings.Join(parts, " · ")); err != nil {
		return err
	}

	if permMode != "" && slices.Contains(w.state.readOnlyModes, permMode) {
		if _, recorded := w.state.recordReadOnlyMode(permMode); recorded && w.stopForMode != nil {
			w.stopForMode()
		}
	}
	return nil
}

func (w *antigravityOutput) handleStepUpdate(env agyStreamEnvelope) error {
	step := env.StepUpdate
	if step == nil {
		w.touchProgress()
		return nil
	}
	if step.ConversationID != "" {
		w.state.recordSession(step.ConversationID)
	} else if env.ConversationID != "" {
		w.state.recordSession(env.ConversationID)
	}
	w.touchProgress()

	if step.TextDelta != "" {
		w.state.mu.Lock()
		w.state.streamedText = true
		w.state.inTextLine = !strings.HasSuffix(step.TextDelta, "\n")
		w.state.mu.Unlock()
		w.touchModelProgress()
		return w.writeOut(step.TextDelta)
	}

	if step.StepType == "tool" && strings.EqualFold(step.State, "DONE") {
		w.touchModelProgress()
		return w.renderToolStep(step)
	}
	return nil
}

func (w *antigravityOutput) renderToolStep(step *agyStepPayload) error {
	toolName := step.ToolName
	var params json.RawMessage
	var toolOut, toolErr string
	if step.ToolInfo != nil {
		if step.ToolInfo.Name != "" {
			toolName = step.ToolInfo.Name
		}
		params = step.ToolInfo.Parameters
		toolOut = step.ToolInfo.Output
		toolErr = step.ToolInfo.Error
	}

	if toolName == "run_command" {
		cmd := extractCommandLine(params)
		if cmd != "" {
			if evidence := ciRerunHelperToolEvidence(cmd, toolOut); evidence != nil {
				w.state.mu.Lock()
				w.state.ciRerunAction = evidence
				w.state.mu.Unlock()
			}
			if err := w.writeLine("$ " + cmd); err != nil {
				return err
			}
		} else {
			if err := w.writeLine("→ run_command"); err != nil {
				return err
			}
		}
	} else if toolName != "" {
		if err := w.writeLine("→ " + toolName); err != nil {
			return err
		}
	}

	if toolErr != "" {
		return w.writeLine("Tool error: " + strings.TrimSpace(toolErr))
	}
	return nil
}

func extractCommandLine(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var p struct {
		CommandLine string `json:"CommandLine"`
		Command     string `json:"command"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return ""
	}
	if p.CommandLine != "" {
		return strings.TrimSpace(p.CommandLine)
	}
	return strings.TrimSpace(p.Command)
}

func (w *antigravityOutput) handleResult(env agyStreamEnvelope, rawLine string) error {
	convID := env.ConversationID
	status := env.Status
	response := env.Response
	errMsg := env.Error
	durationSecs := env.DurationSecs
	numTurns := env.NumTurns
	denied := env.DeniedActions
	if env.Result != nil {
		if env.Result.ConversationID != "" {
			convID = env.Result.ConversationID
		}
		if env.Result.Status != "" {
			status = env.Result.Status
		}
		if env.Result.Response != "" {
			response = env.Result.Response
		}
		if env.Result.Error != "" {
			errMsg = env.Result.Error
		}
		if env.Result.DurationSecs != 0 {
			durationSecs = env.Result.DurationSecs
		}
		if env.Result.NumTurns != 0 {
			numTurns = env.Result.NumTurns
		}
		if len(env.Result.DeniedActions) > 0 {
			denied = env.Result.DeniedActions
		}
	}

	w.state.recordSession(convID)
	w.touchProgress()

	for _, action := range denied {
		if w.state.addPermissionDenial(action) {
			if err := w.writeLine("Permission denied: " + strings.TrimSpace(action)); err != nil {
				return err
			}
		}
	}

	isFailure := status != "" && !strings.EqualFold(status, "SUCCESS")
	if isFailure {
		if antigravityUsageLimitLine(rawLine) {
			w.state.mu.Lock()
			first := !w.state.usageLimitReached
			w.state.usageLimitReached = true
			w.state.mu.Unlock()
			if first && w.usageLimit != nil {
				w.usageLimit()
			}
		}
		if antigravityAuthFailureText(errMsg) {
			w.state.mu.Lock()
			w.state.authFailed = true
			w.state.mu.Unlock()
		}
		if antigravitySessionNotFoundText(errMsg) {
			w.state.mu.Lock()
			w.state.sessionNotFound = true
			w.state.mu.Unlock()
		}
	}

	w.state.mu.Lock()
	alreadyStreamed := w.state.streamedText
	w.state.mu.Unlock()
	if !alreadyStreamed && strings.TrimSpace(response) != "" {
		w.touchModelProgress()
		if err := w.writeLine(strings.TrimRight(response, "\n")); err != nil {
			return err
		}
	}

	summary := formatAntigravityResultSummary(status, numTurns, durationSecs)
	if summary != "" {
		if err := w.writeLine(summary); err != nil {
			return err
		}
	}
	if strings.TrimSpace(errMsg) != "" {
		if err := w.writeLine("Error: " + strings.TrimSpace(errMsg)); err != nil {
			return err
		}
	}
	return nil
}

func formatAntigravityResultSummary(status string, numTurns int, durationSecs float64) string {
	label := strings.ToLower(strings.TrimSpace(status))
	if label == "" {
		return ""
	}
	parts := []string{"Result: " + label}
	if numTurns > 0 {
		unit := "turns"
		if numTurns == 1 {
			unit = "turn"
		}
		parts = append(parts, fmt.Sprintf("%d %s", numTurns, unit))
	}
	if durationSecs > 0 {
		parts = append(parts, fmt.Sprintf("%.1fs", durationSecs))
	}
	return strings.Join(parts, " · ")
}
