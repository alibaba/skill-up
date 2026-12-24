package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alibaba/skill-up/internal/agentkind"
	"github.com/alibaba/skill-up/internal/observability"
	"github.com/alibaba/skill-up/pkg/transcript"
)

// KiroAgent runs an authenticated Kiro CLI in the selected runtime.
type KiroAgent struct{ CLIAgent }

func detectKiroAgent(cfg Config) (Agent, error) {
	if cfg.Custom != nil {
		return nil, errors.New(agentkind.KiroCustomConflict)
	}
	return NewKiroAgent(cfg), nil
}

// NewKiroAgent configures Kiro's workspace skill discovery and preflight.
func NewKiroAgent(cfg Config) *KiroAgent {
	if cfg.Name == "" {
		cfg.Name = agentkind.Kiro
	}
	if cfg.CheckCmd == "" {
		cfg.CheckCmd = "command -v kiro-cli"
	}
	if cfg.VersionCmd == "" {
		cfg.VersionCmd = "kiro-cli --version"
	}
	if cfg.SkillPath == "" {
		cfg.SkillPath = ".kiro/skills"
	}
	return &KiroAgent{CLIAgent{BaseAgent: NewBaseAgent(cfg)}}
}

// Install requires a preinstalled CLI. Authentication stays with the runtime.
func (a *KiroAgent) Install(ctx context.Context, rt Runtime) error {
	a.probeAndMergePATH(ctx, rt, `printf '%s' "$HOME/.local/bin:$PATH"`)
	if err := a.Check(ctx, rt); err != nil {
		return fmt.Errorf("install kiro-cli in the runtime before running: %w", err)
	}
	return nil
}

// CheckCredentials leaves login and API key resolution to Kiro.
func (*KiroAgent) CheckCredentials(context.Context) error { return nil }

// Run executes a batch of messages in a new session.
func (a *KiroAgent) Run(ctx context.Context, rt Runtime, opts ExecOptions, messages []transcript.Message) (*SessionResult, error) {
	return a.execute(ctx, rt, opts, BuildInstructionFromMessages(messages), "")
}

// RunTurn resumes only the specified session.
func (a *KiroAgent) RunTurn(ctx context.Context, rt Runtime, opts ExecOptions, message transcript.Message, sessionID string) (*SessionResult, error) {
	return a.execute(ctx, rt, opts, message.Content, sessionID)
}

// RequiresSessionIDForNextTurn prevents accidental session switches.
func (*KiroAgent) RequiresSessionIDForNextTurn() bool { return true }

// ReturnsIncrementalSessionResults reports that Kiro emits only the current turn.
func (*KiroAgent) ReturnsIncrementalSessionResults() bool { return true }

func (a *KiroAgent) execute(ctx context.Context, rt Runtime, opts ExecOptions, prompt, sessionID string) (finalResult *SessionResult, finalErr error) {
	defer a.finishSession(&finalResult, &finalErr)
	if err := requireBashTargetShell(rt); err != nil {
		return nil, fmt.Errorf("kiro: %w", err)
	}
	base := a.chatCommand(sessionID)
	cmd, delivery, err := deliverPrompt(ctx, rt, opts, prompt, promptCommandBuilder{
		Inline:    func(s string) string { return base + " -- " + shellQuote(s) },
		StdinFile: func(path string) string { return base + " < " + shellQuote(path) },
	})
	if err != nil {
		return nil, err
	}
	opts = a.mergeExecOptionsEnv(ctx, opts, a.Cfg.EnvVars, a.buildAgentObservabilityAttrs(nil))
	ctx = observability.ContextWithConfiguredAgentSpanAttributes(ctx, opts.Env)
	start := time.Now()
	out, execErr := rt.Exec(ctx, cmd, opts)
	res := &SessionResult{
		Engine: a.Name(), DurationMs: time.Since(start).Milliseconds(),
		ExitCode: out.ExitCode, Stderr: out.Stderr, Artifacts: &SessionArtifacts{},
		Transcript: transcript.Transcript{{Role: transcript.RoleUser, Content: prompt, Turn: 1}},
	}
	res.recordPromptDelivery(delivery)
	cleanup, cancel := sessionCleanupContext(ctx)
	defer cancel()
	if file, e := persistSessionArtifact(cleanup, rt, opts.ArtifactDir, "stdout.jsonl", out.Stdout); e == nil && opts.ArtifactDir == "" {
		res.Artifacts.GeneratedFiles = append(res.Artifacts.GeneratedFiles, file)
	}
	parseErr := parseKiroEvents(out.Stdout, res)
	switch {
	case execErr != nil:
		err = fmt.Errorf("kiro run: %w", execErr)
	case out.ExitCode != 0:
		err = errors.Join(fmt.Errorf("kiro exited with code %d: %s", out.ExitCode, out.Stderr), parseErr)
	case parseErr != nil:
		err = parseErr
	case sessionID != "" && res.SessionID != sessionID:
		err = errors.New("kiro did not resume the requested session")
	default:
		res.Turns = 1
	}
	if err != nil && res.ExitCode == 0 {
		res.ExitCode = 1
	}
	return res, err
}

func (a *KiroAgent) chatCommand(sessionID string) string {
	base := "kiro-cli chat --no-interactive --output-format stream-json"
	if tools := strings.TrimSpace(a.Cfg.Kwargs[KwargTrustTools]); tools != "" {
		base += " --trust-tools=" + shellQuote(tools)
	}
	if a.Cfg.ModelName != "" {
		base += " --model " + shellQuote(a.Cfg.ModelName)
	}
	if sessionID != "" {
		base += " --resume-id " + shellQuote(sessionID)
	}
	return base
}

type kiroEvent struct {
	Type string `json:"type"`
	Data struct {
		SessionID          string     `json:"sessionId"`
		Status             string     `json:"status"`
		Message            string     `json:"message"`
		FinalText          string     `json:"finalText"`
		FinalTextTruncated bool       `json:"finalTextTruncated"`
		Update             kiroUpdate `json:"update"`
	} `json:"data"`
}

type kiroUpdate struct {
	Meta struct {
		Kiro struct {
			kiroInteraction

			ToolID  string          `json:"toolId"`
			Pending kiroInteraction `json:"pendingInteraction"`
		} `json:"kiro"`
	} `json:"_meta"`
	Kind       string          `json:"sessionUpdate"`
	ToolCallID string          `json:"toolCallId"`
	Title      string          `json:"title"`
	Status     string          `json:"status"`
	RawInput   any             `json:"rawInput"`
	RawOutput  json.RawMessage `json:"rawOutput"`
	Content    json.RawMessage `json:"content"`
}

type kiroInteraction struct {
	ToolCallID string `json:"toolCallId"`
	Meta       struct {
		Kiro struct {
			ToolID string `json:"toolId"`
		} `json:"kiro"`
	} `json:"_meta"`
}

// Kiro may report the tool ID separately from the call's display title.
func (u kiroUpdate) recordToolID(ids map[string]string) {
	meta := u.Meta.Kiro
	if u.ToolCallID != "" && meta.ToolID != "" {
		ids[u.ToolCallID] = meta.ToolID
	}
	for _, interaction := range []kiroInteraction{meta.kiroInteraction, meta.Pending} {
		if id := interaction.Meta.Kiro.ToolID; id != "" && interaction.ToolCallID != "" {
			ids[interaction.ToolCallID] = id
		}
	}
}

func (u kiroUpdate) appendToolEvent(res *SessionResult, calls map[string]*transcript.ToolCallInfo) {
	switch u.Kind {
	case "tool_call":
		args, _ := u.RawInput.(map[string]any)
		name := u.Title
		// Trusted calls may skip approval metadata. Explicit IDs still win at the end of the stream.
		if prefix, suffix, ok := strings.Cut(u.ToolCallID, "_tooluse_"); ok && prefix != "" && suffix != "" {
			name = prefix
		}
		call := &transcript.ToolCallInfo{ID: u.ToolCallID, Name: name, Arguments: args}
		calls[u.ToolCallID] = call
		res.Transcript = append(res.Transcript, transcript.Message{
			Role: transcript.RoleToolCall, Turn: 1,
			ToolCall: call,
		})
	case "tool_call_update":
		if call := calls[u.ToolCallID]; call != nil {
			if args, ok := u.RawInput.(map[string]any); ok && len(args) > 0 {
				call.Arguments = args
			}
			if call.Name == "" {
				call.Name = u.Title
			}
		}
		if u.Status != "completed" && u.Status != "failed" {
			return
		}
		status := toolStatusSuccess
		if u.Status == "failed" {
			status = toolStatusError
		}
		output := u.RawOutput
		if len(output) == 0 || string(output) == "null" {
			output = u.Content
		}
		res.Transcript = append(res.Transcript, transcript.Message{
			Role: transcript.RoleToolResult, Turn: 1,
			ToolResult: &transcript.ToolResultInfo{CallID: u.ToolCallID, Status: status, Content: string(output)},
		})
	}
}

func parseKiroEvents(output string, res *SessionResult) error {
	calls := make(map[string]*transcript.ToolCallInfo)
	ids := make(map[string]string)
	defer func() {
		for id, name := range ids {
			if call := calls[id]; call != nil {
				call.Name = name
			}
		}
	}()
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "[INFO] [KRS] ") {
			continue
		}
		var ev kiroEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			return fmt.Errorf("invalid kiro event: %w", err)
		}
		d := ev.Data
		if d.SessionID != "" {
			if res.SessionID != "" && res.SessionID != d.SessionID {
				return errors.New("kiro session changed during run")
			}
			res.SessionID = d.SessionID
		}
		switch ev.Type {
		case "runError":
			return fmt.Errorf("kiro run failed: %s", d.Message)
		case "sessionUpdate":
			d.Update.recordToolID(ids)
			d.Update.appendToolEvent(res, calls)
		case "runFinished":
			return ev.finish(res)
		}
	}
	return errors.New("kiro stream ended without runFinished")
}

func (ev kiroEvent) finish(res *SessionResult) error {
	d := ev.Data
	if d.Status != "success" {
		return fmt.Errorf("kiro run ended with status %q", d.Status)
	}
	if d.FinalTextTruncated {
		return errors.New("kiro returned truncated final text")
	}
	if strings.TrimSpace(d.FinalText) == "" {
		return errors.New("kiro returned empty final text")
	}
	res.FinalMessage = d.FinalText
	res.Transcript = append(res.Transcript, transcript.Message{Role: transcript.RoleAssistant, Content: d.FinalText, Turn: 1})
	return nil
}
