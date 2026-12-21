package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/fedewedreamlabsio/maf-go/internal/adapters/openai"
	"github.com/fedewedreamlabsio/maf-go/internal/runtime"
	"github.com/fedewedreamlabsio/maf-go/internal/store"
	"github.com/fedewedreamlabsio/maf-go/internal/tools"
	"github.com/fedewedreamlabsio/maf-go/internal/trace"
)

var defaultHTTPFetchAllowlist = []string{
	"http://127.0.0.1:3100/",
	"http://127.0.0.1:3101/",
	"http://127.0.0.1:3102/",
}

type toolSpec struct {
	name        string
	description string
	parameters  func() map[string]any
	newTool     func() tools.Tool
}

var builtinToolCatalog = []toolSpec{
	{
		name:        "shell.exec",
		description: "Execute a local shell command and capture stdout/stderr/exit status.",
		parameters: func() map[string]any {
			return map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command":    map[string]any{"type": "string"},
					"args":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"timeout_ms": map[string]any{"type": "integer", "minimum": 0},
				},
				"required": []string{"command"},
			}
		},
		newTool: tools.NewShellExecTool,
	},
	{
		name:        "fs.read",
		description: "Read a UTF-8 text file from disk.",
		parameters: func() map[string]any {
			return map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{"type": "string"},
				},
				"required": []string{"path"},
			}
		},
		newTool: tools.NewFSReadTool,
	},
	{
		name:        "fs.write",
		description: "Write text content to a file path on disk.",
		parameters: func() map[string]any {
			return map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":    map[string]any{"type": "string"},
					"content": map[string]any{"type": "string"},
				},
				"required": []string{"path", "content"},
			}
		},
		newTool: tools.NewFSWriteTool,
	},
	{
		name:        "fs.list",
		description: "List directory entries for a filesystem path.",
		parameters: func() map[string]any {
			return map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{"type": "string"},
				},
				"required": []string{"path"},
			}
		},
		newTool: tools.NewFSListTool,
	},
	{
		name:        "http.fetch",
		description: "Fetch an allowlisted HTTP(S) URL and return status/body.",
		parameters: func() map[string]any {
			return map[string]any{
				"type": "object",
				"properties": map[string]any{
					"url":        map[string]any{"type": "string"},
					"method":     map[string]any{"type": "string"},
					"headers":    map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
					"body":       map[string]any{"type": "string"},
					"timeout_ms": map[string]any{"type": "integer", "minimum": 0},
				},
				"required": []string{"url"},
			}
		},
		newTool: func() tools.Tool { return tools.NewHTTPFetchTool(defaultHTTPFetchAllowlist) },
	},
	{
		name:        "kv",
		description: "Get or set key-value state using a single kv tool.",
		parameters: func() map[string]any {
			return map[string]any{
				"type": "object",
				"properties": map[string]any{
					"operation": map[string]any{"type": "string", "enum": []string{"get", "set"}},
					"key":       map[string]any{"type": "string"},
					"value":     map[string]any{"type": "string"},
				},
				"required": []string{"operation", "key"},
			}
		},
		newTool: tools.NewKVTool,
	},
}

type runDeps struct {
	envLookup func(string) string
	invoke    func(context.Context, runInvocation) (runtime.Result, error)
	lookupRun func(string, string) (store.RunArtifacts, error)
}

type runInvocation struct {
	Input         string
	AdapterCfg    openai.Config
	ToolAllowlist []string
	Budgets       runtime.Budgets
	ArtifactsRoot string
	OnRunStarted  func(runStartedInfo)
	OnEvent       func(trace.Event)
}

type runStartedInfo struct {
	RunID       string
	ArtifactDir string
}

type runMetadata struct {
	RunID       string                 `json:"run_id"`
	ArtifactDir string                 `json:"artifact_dir"`
	Adapter     adapterMetadata        `json:"adapter"`
	Runtime     runtimeControlMetadata `json:"runtime_controls"`
	Terminal    terminalMetadata       `json:"terminal,omitempty"`
}

type adapterMetadata struct {
	Provider  string `json:"provider"`
	Model     string `json:"model,omitempty"`
	BaseURL   string `json:"base_url,omitempty"`
	OrgID     string `json:"org_id,omitempty"`
	ProjectID string `json:"project_id,omitempty"`
}

type runtimeControlMetadata struct {
	ToolAllowlist []string       `json:"tool_allowlist"`
	Budgets       budgetMetadata `json:"budgets"`
}

type budgetMetadata struct {
	MaxSteps  int   `json:"max_steps,omitempty"`
	MaxTokens int   `json:"max_tokens,omitempty"`
	TimeoutMS int64 `json:"timeout_ms,omitempty"`
}

type terminalMetadata struct {
	EventType      string `json:"event_type,omitempty"`
	Status         string `json:"status,omitempty"`
	Reason         string `json:"reason,omitempty"`
	Classification string `json:"classification,omitempty"`
}

type notifyingAppender struct {
	delegate  runtime.EventAppender
	started   bool
	onStarted func(runStartedInfo)
	onEvent   func(trace.Event)
	info      runStartedInfo
}

func (n *notifyingAppender) Append(event trace.Event) error {
	if n == nil || n.delegate == nil {
		return nil
	}

	if err := n.delegate.Append(event); err != nil {
		return err
	}

	if !n.started && event.Type == trace.EventRunStarted {
		n.started = true
		if n.onStarted != nil {
			n.onStarted(n.info)
		}
	}

	if n.onEvent != nil {
		n.onEvent(event)
	}

	return nil
}

func defaultRunDeps() runDeps {
	return runDeps{
		envLookup: os.Getenv,
		invoke:    invokeRuntimeRun,
		lookupRun: store.LoadRunArtifacts,
	}
}

func executeRun(ctx context.Context, args []string, stdout io.Writer, deps runDeps) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if stdout == nil {
		stdout = io.Discard
	}
	if deps.envLookup == nil {
		deps.envLookup = os.Getenv
	}
	if deps.invoke == nil {
		deps.invoke = invokeRuntimeRun
	}

	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	flags.SetOutput(io.Discard)

	var input string
	var model string
	var baseURL string
	var toolsRaw string
	var timeoutRaw string
	var maxSteps int
	var maxTokens int
	var stream bool
	var showHelp bool

	flags.StringVar(&input, "input", "", "Required user input for the run")
	flags.StringVar(&model, "model", "", "Model override (defaults to env/default)")
	flags.StringVar(&baseURL, "base-url", "", "Provider base URL override")
	flags.IntVar(&maxSteps, "max-steps", 0, "Maximum runtime steps (0 disables the limit)")
	flags.IntVar(&maxTokens, "max-tokens", 0, "Maximum token budget (0 disables the limit)")
	flags.BoolVar(&stream, "stream", false, "Stream lifecycle events as they happen")
	flags.StringVar(&timeoutRaw, "timeout", "", "Maximum elapsed run duration (example: 30s)")
	flags.StringVar(&toolsRaw, "tools", "", "Comma-separated tool allowlist (default: kv)")
	flags.BoolVar(&showHelp, "help", false, "Show run usage")
	flags.BoolVar(&showHelp, "h", false, "Show run usage")

	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printRunUsage(stdout)
			return nil
		}
		return fmt.Errorf("invalid run flags: %w", err)
	}

	if showHelp {
		printRunUsage(stdout)
		return nil
	}

	if len(flags.Args()) > 0 {
		return fmt.Errorf("unexpected positional arguments: %s", strings.Join(flags.Args(), " "))
	}

	setFlags := map[string]struct{}{}
	flags.Visit(func(f *flag.Flag) {
		setFlags[f.Name] = struct{}{}
	})
	_, modelFlagSet := setFlags["model"]
	_, toolsFlagSet := setFlags["tools"]

	trimmedInput := strings.TrimSpace(input)
	if trimmedInput == "" {
		return fmt.Errorf("missing required --input value")
	}

	if modelFlagSet && strings.TrimSpace(model) == "" {
		return fmt.Errorf("--model override cannot be empty")
	}

	if toolsFlagSet && strings.TrimSpace(toolsRaw) == "" {
		return fmt.Errorf("--tools cannot be blank")
	}

	if maxSteps < 0 {
		return fmt.Errorf("--max-steps must be >= 0")
	}

	if maxTokens < 0 {
		return fmt.Errorf("--max-tokens must be >= 0")
	}

	timeout, err := parseTimeout(timeoutRaw)
	if err != nil {
		return err
	}

	allowlist, err := parseToolAllowlist(toolsRaw)
	if err != nil {
		return err
	}

	cfg, err := openai.ConfigFromEnv(openai.RuntimeSettings{
		Model:   strings.TrimSpace(model),
		BaseURL: strings.TrimSpace(baseURL),
	}, deps.envLookup)
	if err != nil {
		if strings.Contains(err.Error(), "OPENAI_API_KEY") {
			return fmt.Errorf("%w (set OPENAI_API_KEY in the environment)", err)
		}
		return err
	}

	var onEvent func(trace.Event)
	if stream {
		onEvent = func(event trace.Event) {
			streamLifecycleEvent(stdout, event)
		}
	}

	result, err := deps.invoke(ctx, runInvocation{
		Input:         trimmedInput,
		AdapterCfg:    cfg,
		ToolAllowlist: cloneStrings(allowlist),
		Budgets: runtime.Budgets{
			MaxSteps:  maxSteps,
			MaxTokens: maxTokens,
			Timeout:   timeout,
		},
		OnRunStarted: func(info runStartedInfo) {
			_, _ = fmt.Fprintf(stdout, "run_id: %s\n", info.RunID)
			_, _ = fmt.Fprintf(stdout, "artifacts: %s\n", info.ArtifactDir)
		},
		OnEvent: onEvent,
	})
	if err != nil {
		return err
	}

	if final := strings.TrimSpace(result.FinalOutput); final != "" {
		_, _ = fmt.Fprintln(stdout, final)
	}

	return nil
}

func invokeRuntimeRun(ctx context.Context, invocation runInvocation) (runtime.Result, error) {
	adapter, err := openai.New(invocation.AdapterCfg)
	if err != nil {
		return runtime.Result{}, err
	}

	registry, err := newBuiltInRegistry()
	if err != nil {
		return runtime.Result{}, err
	}

	runID := fmt.Sprintf("run-%d", time.Now().UTC().UnixNano())
	effectiveAllowlist := cloneStrings(invocation.ToolAllowlist)
	if len(effectiveAllowlist) == 0 {
		effectiveAllowlist = defaultToolNames()
	}

	paths := store.RunPaths(strings.TrimSpace(invocation.ArtifactsRoot), runID)
	if err := os.MkdirAll(paths.RunDir, 0o700); err != nil {
		return runtime.Result{}, fmt.Errorf("create run artifact directory: %w", err)
	}

	traceStore, err := trace.OpenStore(paths.EventsJSONL)
	if err != nil {
		return runtime.Result{}, err
	}

	appender := &notifyingAppender{
		delegate:  traceStore,
		onStarted: invocation.OnRunStarted,
		onEvent:   invocation.OnEvent,
		info: runStartedInfo{
			RunID:       runID,
			ArtifactDir: paths.RunDir,
		},
	}

	agent := runtime.New(
		runtime.WithRunID(runID),
		runtime.WithAdapter(&openAIRuntimeAdapter{
			adapter:         adapter,
			toolDefinitions: toolDefinitionsForAllowlist(effectiveAllowlist),
		}),
		runtime.WithTooling(registry, effectiveAllowlist),
		runtime.WithEventAppender(appender),
	)

	result, runErr := agent.Run(ctx, invocation.Input, runtime.State{Budgets: invocation.Budgets})
	closeErr := traceStore.Close()
	persistErr := persistRunArtifacts(paths, result.State, buildRunMetadata(runID, paths, invocation.AdapterCfg, effectiveAllowlist, invocation.Budgets))

	if runErr != nil {
		if closeErr != nil {
			return result, fmt.Errorf("%w (and failed to close trace store: %v)", runErr, closeErr)
		}
		if persistErr != nil {
			return result, fmt.Errorf("%w (and failed to persist run artifacts: %v)", runErr, persistErr)
		}
		return result, runErr
	}

	if closeErr != nil {
		return result, closeErr
	}
	if persistErr != nil {
		return result, persistErr
	}

	return result, nil
}

func persistRunArtifacts(paths store.Paths, state runtime.State, metadata runMetadata) error {
	terminal, err := terminalFromTrace(paths.EventsJSONL)
	if err != nil {
		return err
	}
	metadata.Terminal = terminal

	if err := writeJSONFile(paths.StateJSON, state); err != nil {
		return fmt.Errorf("persist final state: %w", err)
	}

	if err := writeJSONFile(paths.MetadataJSON, metadata); err != nil {
		return fmt.Errorf("persist run metadata: %w", err)
	}

	return nil
}

func buildRunMetadata(runID string, paths store.Paths, cfg openai.Config, allowlist []string, budgets runtime.Budgets) runMetadata {
	allowlist = cloneStrings(allowlist)

	return runMetadata{
		RunID:       strings.TrimSpace(runID),
		ArtifactDir: paths.RunDir,
		Adapter: adapterMetadata{
			Provider:  "openai_responses",
			Model:     strings.TrimSpace(cfg.Model),
			BaseURL:   strings.TrimSpace(cfg.BaseURL),
			OrgID:     strings.TrimSpace(cfg.OrgID),
			ProjectID: strings.TrimSpace(cfg.ProjectID),
		},
		Runtime: runtimeControlMetadata{
			ToolAllowlist: allowlist,
			Budgets: budgetMetadata{
				MaxSteps:  budgets.MaxSteps,
				MaxTokens: budgets.MaxTokens,
				TimeoutMS: budgets.Timeout.Milliseconds(),
			},
		},
	}
}

func terminalFromTrace(eventsPath string) (terminalMetadata, error) {
	events, err := trace.ReadAll(eventsPath)
	if err != nil {
		return terminalMetadata{}, fmt.Errorf("read trace for terminal metadata: %w", err)
	}

	for i := len(events) - 1; i >= 0; i-- {
		event := events[i]
		switch event.Type {
		case trace.EventRunFinished:
			return terminalMetadata{
				EventType: event.Type,
				Status:    payloadString(event.Payload, "status"),
				Reason:    payloadString(event.Payload, "reason"),
			}, nil
		case trace.EventError:
			return terminalMetadata{
				EventType:      event.Type,
				Status:         payloadString(event.Payload, "status"),
				Classification: payloadString(event.Payload, "classification"),
			}, nil
		case trace.EventToolResult:
			if !strings.EqualFold(payloadString(event.Payload, "status"), "failure") {
				continue
			}

			failure := payloadMap(event.Payload, "failure")
			return terminalMetadata{
				EventType:      event.Type,
				Status:         "failure",
				Reason:         "tool_failed",
				Classification: payloadString(failure, "classification"),
			}, nil
		}
	}

	return terminalMetadata{}, nil
}

func writeJSONFile(path string, value any) error {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')

	if err := os.WriteFile(path, raw, 0o600); err != nil {
		return err
	}

	return nil
}

func streamLifecycleEvent(out io.Writer, event trace.Event) {
	if out == nil {
		return
	}

	raw, err := json.Marshal(event)
	if err != nil {
		_, _ = fmt.Fprintf(out, "event: {\"run_id\":%q,\"type\":%q,\"payload\":{\"serialization_error\":%q}}\n", event.RunID, event.Type, err.Error())
		return
	}

	_, _ = fmt.Fprintf(out, "event: %s\n", raw)
}

func payloadString(payload map[string]any, key string) string {
	if payload == nil {
		return ""
	}

	raw, ok := payload[key]
	if !ok {
		return ""
	}

	value, _ := raw.(string)
	return strings.TrimSpace(value)
}

// One adapter per run. Chain calls without resending the full local trace.
type openAIRuntimeAdapter struct {
	previousResponseID string
	sent               int
	adapter            *openai.Adapter
	toolDefinitions    []openai.ToolDefinition
}

func (a *openAIRuntimeAdapter) Complete(ctx context.Context, req runtime.ModelRequest) (runtime.ModelResponse, error) {
	if a == nil || a.adapter == nil {
		return runtime.ModelResponse{}, fmt.Errorf("openai runtime adapter is not configured")
	}

	messages := make([]openai.Message, 0, len(req.Messages))
	if a.sent > len(req.Messages) {
		return runtime.ModelResponse{}, fmt.Errorf("run message history was truncated")
	}
	for _, message := range req.Messages[a.sent:] {
		if a.previousResponseID != "" && message.Role == "assistant" {
			continue // The provider already has its own response.
		}
		messages = append(messages, openai.Message{Role: message.Role, Content: message.Content})
	}

	response, err := a.adapter.Complete(ctx, openai.Request{
		PreviousResponseID: a.previousResponseID,
		Messages:           messages,
		Tools:              cloneToolDefinitions(a.toolDefinitions),
	})
	if err != nil {
		return runtime.ModelResponse{}, err
	}

	a.previousResponseID = response.ResponseID
	a.sent = len(req.Messages)
	result := runtime.ModelResponse{
		AssistantText: make([]string, 0, len(response.AssistantText)),
		ToolCalls:     make([]runtime.ToolCall, 0, len(response.ToolCalls)),
		Usage: runtime.ModelUsage{
			InputTokens:  response.Usage.InputTokens,
			OutputTokens: response.Usage.OutputTokens,
			TotalTokens:  response.Usage.TotalTokens,
		},
	}

	for _, block := range response.AssistantText {
		if text := strings.TrimSpace(block.Text); text != "" {
			result.AssistantText = append(result.AssistantText, text)
		}
	}

	for _, call := range response.ToolCalls {
		result.ToolCalls = append(result.ToolCalls, runtime.ToolCall{
			CallID:    strings.TrimSpace(call.CallID),
			Name:      strings.TrimSpace(call.Name),
			Arguments: cloneAnyMap(call.Arguments),
		})
	}

	if len(result.ToolCalls) > 0 {
		result.ActionKind = "tool_calls"
	} else {
		result.ActionKind = "final"
	}

	return result, nil
}

func newBuiltInRegistry() (*tools.Registry, error) {
	registry := tools.NewRegistry()
	for _, spec := range builtinToolCatalog {
		if err := registry.Register(spec.newTool()); err != nil {
			return nil, fmt.Errorf("register %s: %w", spec.name, err)
		}
	}

	return registry, nil
}

func parseTimeout(raw string) (time.Duration, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, nil
	}

	value, err := time.ParseDuration(trimmed)
	if err != nil {
		return 0, fmt.Errorf("invalid --timeout value %q: %w", raw, err)
	}
	if value < 0 {
		return 0, fmt.Errorf("--timeout must be >= 0")
	}

	return value, nil
}

func parseToolAllowlist(raw string) ([]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return defaultToolNames(), nil
	}

	known := knownToolSet()
	selected := make([]string, 0)
	seen := map[string]struct{}{}

	for _, part := range strings.Split(trimmed, ",") {
		name := strings.TrimSpace(part)
		if name == "" {
			return nil, fmt.Errorf("--tools contains an empty entry")
		}

		if _, ok := known[name]; !ok {
			return nil, fmt.Errorf("unknown tool %q in --tools (allowed: %s)", name, strings.Join(allBuiltinToolNames(), ", "))
		}

		if _, exists := seen[name]; exists {
			continue
		}
		seen[name] = struct{}{}
		selected = append(selected, name)
	}

	if len(selected) == 0 {
		return nil, fmt.Errorf("--tools must include at least one tool name")
	}

	return selected, nil
}

// Keep the default model tool set in memory. Host access requires an explicit --tools list.
func defaultToolNames() []string {
	return []string{"kv"}
}

func allBuiltinToolNames() []string {
	names := make([]string, 0, len(builtinToolCatalog))
	for _, spec := range builtinToolCatalog {
		names = append(names, spec.name)
	}
	return names
}

func knownToolSet() map[string]struct{} {
	known := make(map[string]struct{}, len(builtinToolCatalog))
	for _, spec := range builtinToolCatalog {
		known[spec.name] = struct{}{}
	}
	return known
}

func toolDefinitionsForAllowlist(allowlist []string) []openai.ToolDefinition {
	if len(allowlist) == 0 {
		allowlist = defaultToolNames()
	}

	byName := make(map[string]toolSpec, len(builtinToolCatalog))
	for _, spec := range builtinToolCatalog {
		byName[spec.name] = spec
	}

	definitions := make([]openai.ToolDefinition, 0, len(allowlist))
	for _, name := range allowlist {
		spec, ok := byName[name]
		if !ok {
			continue
		}

		definitions = append(definitions, openai.ToolDefinition{
			Name:        spec.name,
			Description: spec.description,
			Parameters:  spec.parameters(),
		})
	}

	return definitions
}

func printRunUsage(out io.Writer) {
	_, _ = fmt.Fprintln(out, "Usage: maf run --input <text> [flags]")
	_, _ = fmt.Fprintln(out, "")
	_, _ = fmt.Fprintln(out, "Flags:")
	_, _ = fmt.Fprintln(out, "  --input <text>       Required user input")
	_, _ = fmt.Fprintln(out, "  --model <name>       Model override")
	_, _ = fmt.Fprintln(out, "  --base-url <url>     Provider base URL override")
	_, _ = fmt.Fprintln(out, "  --max-steps <n>      Max step budget (>= 0)")
	_, _ = fmt.Fprintln(out, "  --max-tokens <n>     Max token budget (>= 0)")
	_, _ = fmt.Fprintln(out, "  --stream             Stream lifecycle events")
	_, _ = fmt.Fprintln(out, "  --timeout <duration> Elapsed timeout (example: 30s)")
	_, _ = fmt.Fprintln(out, "  --tools <list>       Comma-separated tool allowlist (default: kv)")
}

func cloneToolDefinitions(input []openai.ToolDefinition) []openai.ToolDefinition {
	if len(input) == 0 {
		return nil
	}

	cloned := make([]openai.ToolDefinition, 0, len(input))
	for _, definition := range input {
		cloned = append(cloned, openai.ToolDefinition{
			Name:        definition.Name,
			Description: definition.Description,
			Parameters:  cloneAnyMap(definition.Parameters),
		})
	}

	return cloned
}

func cloneAnyMap(input map[string]any) map[string]any {
	if input == nil {
		return map[string]any{}
	}

	cloned := make(map[string]any, len(input))
	for key, value := range input {
		cloned[key] = cloneAnyValue(value)
	}

	return cloned
}

func cloneAnyValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return cloneAnyMap(typed)
	case []any:
		return cloneAnySlice(typed)
	case []string:
		result := make([]string, len(typed))
		copy(result, typed)
		return result
	default:
		return value
	}
}

func cloneAnySlice(values []any) []any {
	if values == nil {
		return nil
	}

	cloned := make([]any, len(values))
	for i, value := range values {
		cloned[i] = cloneAnyValue(value)
	}
	return cloned
}

func cloneStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}

	cloned := make([]string, len(values))
	copy(cloned, values)
	return cloned
}
