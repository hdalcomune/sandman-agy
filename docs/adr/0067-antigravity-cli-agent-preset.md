# ADR-0067: Add Google Antigravity CLI (`antigravity`) as a built-in agent preset

## Status

accepted

## Context

Sandman supports OpenCode (`opencode`, `opencode-v2`) and Claude Code (`claude`)
behind the `agentStrategy` seam introduced by [ADR-0056](0056-claude-code-preset-behind-an-agent-strategy-seam.md).
Operators who use Google's Antigravity CLI (`agy`) — either with a personal
Google AI Pro/Ultra subscription in worktree mode or with a Gemini API key /
GCP Application Default Credentials in container mode — want first-class
Sandman orchestration without hand-maintaining a custom provider command.

`agy` differs from `opencode` and `claude` in four material ways:

1. **Prompt delivery on stdin:** `agy -p` takes the prompt as a command-line
   argument and ignores raw plain-text stdin, which would hit Linux's 128 KiB
   `ARG_MAX` limit on large Tasks ([ADR-0065](0065-deliver-prompts-on-stdin-and-bound-review-relaunch-loops.md)).
   Its stdin path is bidirectional NDJSON (`--input-format stream-json --output-format stream-json`).
2. **Distribution:** `agy` ships as a single compiled Go binary installed via
   `curl -fsSL https://antigravity.google/cli/install.sh | bash -s -- --dir /usr/local/bin`,
   not as an npm package.
3. **Authentication:** Personal Google AI Pro/Ultra logins are stored in the
   host OS keyring (macOS Keychain / Linux Secret Service) and have no
   environment-variable OAuth token equivalent to `claude setup-token`.
   Headless container runs therefore require `GEMINI_API_KEY` (with
   `{"modelProvider":"gemini"}` in `~/.gemini/antigravity-cli/settings.json`)
   or GCP ADC (`AGY_ADC_AUTH=true`).
4. **Permissions:** `agy` exposes `--dangerously-skip-permissions` and `--mode`
   (`default`, `auto`, `accept-edits`, `plan`), but has no CLI `--allowedTools`
   directory-scoping flag for host-side review health repairs.

## Decision

1. **Built-in preset (`antigravity`):** Add `antigravity` to
   `config.BuiltInAgentPresets` with default model `gemini-3.8-flash-high`,
   `AGY_CLI_DISABLE_AUTO_UPDATE=true`, config dirs `~/.gemini/antigravity-cli`
   and `~/.agents`, `CredentialEnv: "GEMINI_API_KEY"`, writable permission
   modes `default`, `auto`, `accept-edits`, and read-only mode `plan`.
2. **NDJSON stdin prompt delivery:** Render the built-in command as
   `jq -Rsc '{"event":"user","message":{"content":.}}' < "{{.PromptFile}}" | agy --input-format stream-json --output-format stream-json ...`
   so prompts of arbitrary size travel on stdin without hitting `ARG_MAX`.
3. **Non-npm Dockerfile installer:** Extend `scaffold.agentInstaller` with an
   optional `renderInstall` hook so non-npm CLIs install cleanly into
   scaffolded images (`/usr/local/bin/agy`) without breaking existing npm
   installers.
4. **Strategy and output parser (`internal/batch`):** Add `antigravityStrategy`
   and `antigravityOutput` behind `strategyFor`. The strategy maps `--model`,
   `--effort` (for `--variant`), `--mode`, and exact conversation reuse via
   `--conversation <id>` (never working-directory-scoped `--continue`). The
   parser renders `init`, `step_update`, and `result` events into readable
   logs, records `antigravity-session/v1` in `session.json`, stops sessions
   starting in `plan` mode, captures permission denials, auth failures,
   missing conversations, and CI rerun helper evidence, and classifies
   quota/rate-limit errors (`RESOURCE_EXHAUSTED`, quota/rate-limit phrases) on
   non-`SUCCESS` `result` events for Sandman's ten-minute usage-limit polling.
5. **Documented limitations:** Personal Google AI Pro/Ultra subscription OAuth
   is supported in `worktree` mode (via the host keyring) and not in
   containers; container mode requires `GEMINI_API_KEY` or GCP ADC. Session
   title flags (`--name`), CLI edit-directory allow-lists for review health
   repairs, and provider reset-timestamp parsing are documented as limitations
   in `docs/usage/agent-compatibility.md`.

## Consequences

### Positive

- Operators can run `sandman init --agent antigravity` and use `agy` in
  worktree mode with a personal Google AI Pro/Ultra subscription, or in
  container mode with `GEMINI_API_KEY` / ADC.
- Adding `antigravity` stays strictly behind the existing strategy and registry
  seams; OpenCode and Claude Code behavior is unchanged.

### Negative

- The built-in command requires `jq` on `PATH` (already present in Sandman's
  container images and required by blind-review helpers).
- Quota recovery uses ten-minute fallback polling until provider reset
  timestamps are verified against live `agy` captures.
