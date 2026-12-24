package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/config"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/index"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/lint"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/policy"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/runner"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/secrets"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/store"
)

const ServerInstructions = "Search scripts with sv_search before writing new ones. Run saved scripts with sv_run, one-off commands with sv_exec, inspect with sv_get, save reusable scripts with sv_save. " +
	"If a similar script exists, call sv_run with different args instead of saving another copy; when saving, parameterize every value that varies (params + SV_ARG_<name>) and describe what the script is for and when to use it."

type App struct {
	Home      string
	Cfg       *config.Config
	Store     *store.Store
	Index     *index.Index
	Runner    *runner.Runner
	Approvals *policy.ApprovalStore
	Pending   *policy.PendingStore
	Secrets   secrets.Provider
}

func NewApp(home string, cfg *config.Config, idx *index.Index, sec secrets.Provider) *App {
	st := store.New(home)
	// An index upgraded in place lacks norm_hash for existing rows; scripts/*.md is
	// the source of truth, so repopulate once. Best effort: only near-duplicate
	// detection depends on it.
	if idx.NeedsBackfill() {
		if scripts, err := st.List(); err == nil {
			_ = idx.Reindex(scripts)
		}
	}
	return &App{
		Home:      home,
		Cfg:       cfg,
		Store:     st,
		Index:     idx,
		Runner:    runner.New(home, cfg, idx, sec),
		Approvals: policy.NewApprovalStore(home),
		Pending:   policy.NewPendingStore(home),
		Secrets:   sec,
	}
}

func ToolDefinitions() []*mcp.Tool {
	return []*mcp.Tool{
		{
			Name:        "sv_search",
			Description: "Search saved scripts by query and optional tags.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","minLength":1,"maxLength":200},"tags":{"type":"array","items":{"type":"string"}},"limit":{"type":"integer","minimum":1,"maximum":10},"include_deprecated":{"type":"boolean"}},"required":["query"]}`),
		},
		{
			Name:        "sv_run",
			Description: "Run a saved script by name with typed args.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"args":{"type":"object"},"dry_run":{"type":"boolean"},"timeout_sec":{"type":"integer","minimum":1},"async":{"type":"boolean"}},"required":["name"]}`),
		},
		{
			Name:        "sv_exec",
			Description: "Run a one-off CLI command through the safe runner.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"command":{"type":"string","maxLength":8192},"runtime":{"type":"string","enum":["bash","sh","powershell","cmd","python","node"]},"cwd":{"type":"string"},"timeout_sec":{"type":"integer","minimum":1},"async":{"type":"boolean"}},"required":["command"]}`),
		},
		{
			Name:        "sv_get",
			Description: "Get script metadata, params, or code.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"section":{"type":"string","enum":["meta","params","code","all"]},"version":{"type":"integer","minimum":1}},"required":["name"]}`),
		},
		{
			Name:        "sv_save",
			Description: "Save a script. Put values that vary (paths, names, URLs, counts) in params with defaults, read as SV_ARG_<name>; never save near-copies. description = what it does and when to use it.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"description":{"type":"string","maxLength":200},"code":{"type":"string"},"runtime":{"type":"string","enum":["bash","sh","powershell","cmd","python","node"]},"params":{"type":"array","items":{"type":"object"}},"risk":{"type":"string","enum":["low","medium","high"]},"tags":{"type":"array","items":{"type":"string"}},"aliases":{"type":"array","items":{"type":"string"}},"secrets":{"type":"array","items":{"type":"string"}},"env":{"type":"object"},"overwrite":{"type":"boolean"},"allow_similar":{"type":"boolean"}},"required":["name","description","code","runtime"]}`),
		},
		{
			Name:        "sv_manage",
			Description: "Manage script lifecycle: delete, deprecate, activate, rollback, export.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"action":{"type":"string","enum":["delete","deprecate","activate","rollback","export"]},"name":{"type":"string"},"version":{"type":"integer","minimum":1},"path":{"type":"string"}},"required":["action","name"]}`),
		},
		{
			Name:        "sv_output",
			Description: "Read paginated output and status of a run.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"run_id":{"type":"string"},"offset":{"type":"integer","minimum":0},"length":{"type":"integer","minimum":1,"maximum":20000},"stream":{"type":"string","enum":["stdout","stderr","both"]}},"required":["run_id"]}`),
		},
	}
}

func NewServer(app *App) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{
		Name:    "scriptvault",
		Version: "1.0.0",
	}, &mcp.ServerOptions{
		Instructions: ServerInstructions,
	})

	defs := ToolDefinitions()
	handlers := map[string]mcp.ToolHandler{
		"sv_search": app.handleSearch,
		"sv_run":    app.handleRun,
		"sv_exec":   app.handleExec,
		"sv_get":    app.handleGet,
		"sv_save":   app.handleSave,
		"sv_manage": app.handleManage,
		"sv_output": app.handleOutput,
	}
	for _, t := range defs {
		s.AddTool(t, handlers[t.Name])
	}
	return s
}

func toolOK(structured any, summary string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content:           []mcp.Content{&mcp.TextContent{Text: summary}},
		StructuredContent: structured,
	}
}

func toolErr(code, message, hint string, extra ...map[string]any) *mcp.CallToolResult {
	obj := map[string]any{
		"code":    code,
		"message": message,
		"hint":    hint,
	}
	for _, m := range extra {
		for k, v := range m {
			obj[k] = v
		}
	}
	return &mcp.CallToolResult{
		IsError:           true,
		Content:           []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("[%s] %s (%s)", code, message, hint)}},
		StructuredContent: obj,
	}
}

func unmarshalArgs(req *mcp.CallToolRequest, dst any) error {
	if req == nil || req.Params == nil || len(req.Params.Arguments) == 0 {
		return nil
	}
	return json.Unmarshal(req.Params.Arguments, dst)
}

func checkElicitResult(res *mcp.ElicitResult) (bool, *mcp.CallToolResult) {
	if res == nil || res.Action != "accept" {
		return false, toolErr("confirmation_denied", "user declined confirmation", "Do not retry without user consent.")
	}
	if v, ok := res.Content["confirm"].(bool); ok && !v {
		return false, toolErr("confirmation_denied", "user set confirm=false", "Do not retry without user consent.")
	}
	return true, nil
}

func (a *App) confirmAction(ctx context.Context, req *mcp.CallToolRequest, action, target, hash, cmdPreview, risk, reason string, args map[string]any) (bool, *mcp.CallToolResult) {
	// 0. Check if this is a SEP-2322 multi-round-trip retry carrying an elicitation response
	if req != nil && req.Params != nil && req.Params.InputResponses != nil {
		if rawResp, ok := req.Params.InputResponses["confirm"]; ok {
			if er, ok := rawResp.(*mcp.ElicitResult); ok {
				return checkElicitResult(er)
			}
			return false, toolErr("confirmation_denied", "invalid confirmation response", "Do not retry without user consent.")
		}
	}

	// 1. Check if client supports MCP elicitation
	canElicit := false
	protoVer := ""
	if req != nil && req.Session != nil {
		if init := req.Session.InitializeParams(); init != nil {
			protoVer = init.ProtocolVersion
			if init.Capabilities != nil && init.Capabilities.Elicitation != nil {
				canElicit = true
			}
		}
	}

	if canElicit {
		msg := fmt.Sprintf("Confirm %s on %s (risk=%s): %s", action, target, risk, reason)
		if cmdPreview != "" {
			if len(cmdPreview) > 200 {
				cmdPreview = cmdPreview[:200] + "..."
			}
			msg += "\n" + cmdPreview
		}
		elicitParams := &mcp.ElicitParams{
			Mode:    "form",
			Message: msg,
			RequestedSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"confirm": map[string]any{
						"type":        "boolean",
						"title":       "Approve execution",
						"description": "Confirm to proceed",
					},
				},
				"required": []string{"confirm"},
			},
		}
		// Protocol >= 2026-07-28 uses SEP-2322 multi-round-trip InputRequests
		if protoVer >= "2026-07-28" {
			return false, &mcp.CallToolResult{
				InputRequests: mcp.InputRequestMap{
					"confirm": elicitParams,
				},
			}
		}
		res, err := req.Session.Elicit(ctx, elicitParams)
		if err != nil {
			return false, toolErr("confirmation_denied", fmt.Sprintf("elicitation failed: %v", err), "Retry or approve via CLI.")
		}
		return checkElicitResult(res)
	}

	// 2. Client lacks elicitation: check policy.no_elicitation_fallback
	if strings.ToLower(a.Cfg.Policy.NoElicitationFallback) == "deny" {
		return false, toolErr("confirmation_unavailable", "client does not support MCP elicitation", "Use a client with elicitation or switch policy.no_elicitation_fallback to 'cli'.")
	}

	// 3. CLI fallback: check if user already ran sv approve <id>
	if consumed, err := a.Pending.ConsumeApproved(action, target, hash); err == nil && consumed {
		return true, nil
	}

	pend, err := a.Pending.Create(policy.PendingRequest{
		Action:  action,
		Target:  target,
		Hash:    hash,
		Command: cmdPreview,
		Args:    args,
		Risk:    risk,
		Reason:  reason,
	})
	if err != nil {
		return false, toolErr("internal", err.Error(), "Check permissions on SV_HOME/pending.")
	}
	return false, toolErr(
		"confirmation_required",
		fmt.Sprintf("Confirmation required (%s). Client lacks elicitation; created pending request %s.", reason, pend.ID),
		fmt.Sprintf("Ask the user to run: sv approve %s (then retry this call).", pend.ID),
		map[string]any{"pending_id": pend.ID},
	)
}

func (a *App) handleSearch(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var in struct {
		Query             string   `json:"query"`
		Tags              []string `json:"tags"`
		Limit             int      `json:"limit"`
		IncludeDeprecated bool     `json:"include_deprecated"`
	}
	if err := unmarshalArgs(req, &in); err != nil {
		return toolErr("invalid_args", err.Error(), "Provide valid JSON arguments."), nil
	}
	in.Query = strings.TrimSpace(in.Query)
	if len(in.Query) == 0 || len(in.Query) > 200 {
		return toolErr("invalid_args", "query must be 1..200 chars", "Pass a concise search query."), nil
	}
	if in.Limit <= 0 {
		in.Limit = 5
	}
	if in.Limit > 10 {
		in.Limit = 10
	}

	results, more, err := a.Index.Search(in.Query, in.Tags, in.Limit, in.IncludeDeprecated)
	if err != nil {
		return toolErr("internal", err.Error(), "Run sv reindex to rebuild index.db."), nil
	}
	if results == nil {
		results = []index.SearchResult{}
	}
	confident := len(results) > 0 && results[0].Score >= a.Cfg.ConfidenceThreshold

	var lines []string
	for _, r := range results {
		lines = append(lines, fmt.Sprintf("%s | %s | %s (%.2f)", r.Name, r.Description, r.Risk, r.Score))
	}
	summary := "No matching scripts."
	if len(lines) > 0 {
		summary = strings.Join(lines, "\n")
	}
	return toolOK(map[string]any{
		"results":   results,
		"confident": confident,
		"total":     len(results),
		"more":      more,
	}, summary), nil
}

func (a *App) handleRun(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var in struct {
		Name       string         `json:"name"`
		Args       map[string]any `json:"args"`
		DryRun     bool           `json:"dry_run"`
		TimeoutSec int            `json:"timeout_sec"`
		Async      bool           `json:"async"`
	}
	if err := unmarshalArgs(req, &in); err != nil {
		return toolErr("invalid_args", err.Error(), "Provide valid JSON arguments."), nil
	}

	sc, err := a.Store.Get(in.Name, 0)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return toolErr("not_found", fmt.Sprintf("script %q not found", in.Name), "Search available scripts with sv_search."), nil
		}
		return toolErr("internal", err.Error(), "Inspect script file."), nil
	}

	if sc.Status != "active" {
		return toolErr("deprecated", fmt.Sprintf("script %q has status %q", sc.Name, sc.Status), "Activate it with sv_manage(action='activate') or choose another script."), nil
	}
	if sc.Trust != "trusted" {
		return toolErr("untrusted", fmt.Sprintf("script %q is untrusted", sc.Name), fmt.Sprintf("Ask the user to run: sv trust %s", sc.Name)), nil
	}

	if errMsg := checkEnvRequirements(sc.Env); errMsg != "" {
		return toolErr("requirement_missing", errMsg, "Install missing tools or run on a supported OS."), nil
	}

	resolvedArgs, err := store.ValidateAndResolveArgs(sc.Params, in.Args, a.Cfg)
	if err != nil {
		var ve *store.ArgValidationError
		if errors.As(err, &ve) {
			return toolErr(ve.Code, ve.Message, ve.Hint), nil
		}
		return toolErr("invalid_args", err.Error(), "Check script params with sv_get(section='params')."), nil
	}

	if in.TimeoutSec > a.Cfg.MaxTimeoutSec {
		return toolErr("invalid_args", fmt.Sprintf("timeout_sec %d exceeds max_timeout_sec %d", in.TimeoutSec, a.Cfg.MaxTimeoutSec), "Use a smaller timeout_sec."), nil
	}

	detectedRisk := policy.Classify(sc.Code, a.Cfg.ExtraHighRiskPatterns)
	effectiveRisk := policy.MaxRisk(policy.RiskLevel(sc.Risk), detectedRisk)

	if !in.DryRun {
		// 1. Content-hash trust check (new, overwritten, rolled back, or externally modified)
		if a.Cfg.Policy.ConfirmNewOrChanged && !a.Approvals.IsApproved(sc.Name, sc.Hash) {
			ok, errRes := a.confirmAction(ctx, req, "run", sc.Name, sc.Hash, sc.Code, string(effectiveRisk), "script is new or modified since last approval", in.Args)
			if !ok {
				return errRes, nil
			}
			_ = a.Approvals.Approve(sc.Name, sc.Hash, "confirm")
		} else if effectiveRisk == policy.RiskHigh {
			// 2. High-risk scripts ALWAYS require confirmation on every run
			ok, errRes := a.confirmAction(ctx, req, "run", sc.Name, sc.Hash, sc.Code, string(effectiveRisk), "high-risk script requires per-run confirmation", in.Args)
			if !ok {
				return errRes, nil
			}
		}
	}

	res, err := a.Runner.Run(ctx, runner.Request{
		Kind:       "script",
		ScriptName: sc.Name,
		Code:       sc.Code,
		Runtime:    sc.Runtime,
		Args:       resolvedArgs,
		RawArgs:    in.Args,
		Secrets:    sc.Secrets,
		TimeoutSec: in.TimeoutSec,
		DryRun:     in.DryRun,
		Async:      in.Async,
	})
	if err != nil {
		return mapRunnerError(err), nil
	}

	summary := fmt.Sprintf("[%s] exit=%d dur=%dms run_id=%s\n%s", res.Status, res.ExitCode, res.DurationMS, res.RunID, res.Output)
	return toolOK(res, strings.TrimSpace(summary)), nil
}

func (a *App) handleExec(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var in struct {
		Command    string `json:"command"`
		Runtime    string `json:"runtime"`
		Cwd        string `json:"cwd"`
		TimeoutSec int    `json:"timeout_sec"`
		Async      bool   `json:"async"`
	}
	if err := unmarshalArgs(req, &in); err != nil {
		return toolErr("invalid_args", err.Error(), "Provide valid JSON arguments."), nil
	}
	if strings.TrimSpace(in.Command) == "" {
		return toolErr("invalid_args", "command is required", "Provide a shell command."), nil
	}
	if len(in.Command) > 8192 {
		return toolErr("too_large", "command exceeds 8 KB", "Save as a script with sv_save instead."), nil
	}
	if in.TimeoutSec > a.Cfg.MaxTimeoutSec {
		return toolErr("invalid_args", fmt.Sprintf("timeout_sec %d exceeds max_timeout_sec %d", in.TimeoutSec, a.Cfg.MaxTimeoutSec), "Use a smaller timeout_sec."), nil
	}

	risk := policy.Classify(in.Command, a.Cfg.ExtraHighRiskPatterns)
	cmdHash := runner.NormalizeCmdHash(in.Command)
	if risk == policy.RiskHigh {
		ok, errRes := a.confirmAction(ctx, req, "exec", cmdHash[:12], cmdHash, in.Command, string(risk), "high-risk command detected", nil)
		if !ok {
			return errRes, nil
		}
	}

	res, err := a.Runner.Run(ctx, runner.Request{
		Kind:       "exec",
		Code:       in.Command,
		Runtime:    in.Runtime,
		Cwd:        in.Cwd,
		TimeoutSec: in.TimeoutSec,
		Async:      in.Async,
	})
	if err != nil {
		return mapRunnerError(err), nil
	}

	suggestSave := false
	if res.Status == "ok" && a.Index != nil {
		if cnt, err := a.Index.CountSuccessfulCmdHash(cmdHash); err == nil && cnt >= a.Cfg.SuggestSaveAfterRuns {
			suggestSave = true
		}
	}
	similar := ""
	nearSimilar := false
	if a.Index != nil {
		similar, _ = a.Index.FindSimilarByHash(store.HashCode(in.Command), "")
		if similar == "" {
			if nh, ok := store.NormalizedHash(in.Command); ok {
				if sim, err := a.Index.FindSimilarByNorm(nh, ""); err == nil && sim != "" {
					similar, nearSimilar = sim, true
				}
			}
		}
	}

	out := map[string]any{
		"run_id":       res.RunID,
		"status":       res.Status,
		"exit_code":    res.ExitCode,
		"duration_ms":  res.DurationMS,
		"output":       res.Output,
		"truncated":    res.Truncated,
		"total_bytes":  res.TotalBytes,
		"risk":         string(risk),
		"suggest_save": suggestSave,
		"similar":      similar,
	}
	summary := fmt.Sprintf("[%s] exit=%d risk=%s run_id=%s\n%s", res.Status, res.ExitCode, risk, res.RunID, res.Output)
	if suggestSave {
		summary += "\nHint: Command succeeded repeatedly; consider saving with sv_save."
	}
	if nearSimilar {
		summary += fmt.Sprintf("\nHint: saved script %q has the same code with different values; use sv_run with args instead of repeating it.", similar)
	}
	return toolOK(out, strings.TrimSpace(summary)), nil
}

func (a *App) handleGet(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var in struct {
		Name    string `json:"name"`
		Section string `json:"section"`
		Version int    `json:"version"`
	}
	if err := unmarshalArgs(req, &in); err != nil {
		return toolErr("invalid_args", err.Error(), "Provide valid JSON arguments."), nil
	}
	if in.Section == "" {
		in.Section = "meta"
	}
	sc, err := a.Store.Get(in.Name, in.Version)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return toolErr("not_found", fmt.Sprintf("script %q not found", in.Name), "Search scripts with sv_search."), nil
		}
		return toolErr("internal", err.Error(), "Check script file."), nil
	}

	switch in.Section {
	case "meta":
		meta := map[string]any{
			"name":        sc.Name,
			"description": sc.Description,
			"tags":        sc.Tags,
			"aliases":     sc.Aliases,
			"runtime":     sc.Runtime,
			"risk":        sc.Risk,
			"secrets":     sc.Secrets,
			"env":         sc.Env,
			"version":     sc.Version,
			"status":      sc.Status,
			"trust":       sc.Trust,
			"hash":        sc.Hash,
			"approved":    a.Approvals.IsApproved(sc.Name, sc.Hash),
		}
		return toolOK(meta, fmt.Sprintf("%s v%d (%s, risk=%s, status=%s)", sc.Name, sc.Version, sc.Runtime, sc.Risk, sc.Status)), nil
	case "params":
		params := sc.Params
		if params == nil {
			params = []store.ParamSpec{}
		}
		return toolOK(map[string]any{"name": sc.Name, "params": params}, fmt.Sprintf("%s: %d param(s)", sc.Name, len(params))), nil
	case "code":
		return toolOK(map[string]any{"name": sc.Name, "version": sc.Version, "runtime": sc.Runtime, "code": sc.Code}, sc.Code), nil
	case "all":
		return toolOK(sc, fmt.Sprintf("%s v%d (%s)\n%s", sc.Name, sc.Version, sc.Runtime, sc.Code)), nil
	default:
		return toolErr("invalid_args", fmt.Sprintf("invalid section %q", in.Section), "Use meta, params, code, or all."), nil
	}
}

func (a *App) handleSave(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var in struct {
		Name         string            `json:"name"`
		Description  string            `json:"description"`
		Code         string            `json:"code"`
		Runtime      string            `json:"runtime"`
		Params       []store.ParamSpec `json:"params"`
		Risk         string            `json:"risk"`
		Tags         []string          `json:"tags"`
		Aliases      []string          `json:"aliases"`
		Secrets      []string          `json:"secrets"`
		Env          store.EnvSpec     `json:"env"`
		Overwrite    bool              `json:"overwrite"`
		AllowSimilar bool              `json:"allow_similar"`
	}
	if err := unmarshalArgs(req, &in); err != nil {
		return toolErr("invalid_args", err.Error(), "Provide valid JSON arguments."), nil
	}
	if err := store.ValidateName(in.Name); err != nil {
		return toolErr("invalid_name", "name must match ^[a-z0-9][a-z0-9-]{0,62}$", "Use lowercase letters, digits, and hyphens."), nil
	}
	if len(in.Description) == 0 || len(in.Description) > 200 {
		return toolErr("invalid_args", "description must be 1..200 chars", "Provide a concise description."), nil
	}
	if len(in.Code) > a.Cfg.MaxCodeBytes {
		return toolErr("too_large", fmt.Sprintf("code exceeds %d bytes", a.Cfg.MaxCodeBytes), "Shorten the script or increase max_code_bytes."), nil
	}
	if !store.ValidRuntime(in.Runtime) {
		return toolErr("invalid_args", fmt.Sprintf("unsupported runtime %q", in.Runtime), "Use bash, sh, powershell, cmd, python, or node."), nil
	}
	if len(in.Tags) > 10 || len(in.Aliases) > 8 {
		return toolErr("invalid_args", "max 10 tags and 8 aliases", "Trim tags or aliases."), nil
	}
	store.NormalizeParamsSpec(in.Params)
	if err := store.ValidateParamsSpec(in.Params); err != nil {
		return toolErr("invalid_args", err.Error(), "Fix parameter definitions."), nil
	}

	// Lint check (hardcoded secrets block save -> T15)
	lintRes := lint.Check(in.Code, in.Runtime)
	if len(lintRes.Blocked) > 0 {
		return toolErr("lint_blocked", strings.Join(lintRes.Blocked, "; "), "Remove hardcoded secrets and declare them in secrets[]."), nil
	}
	lintRes.Warnings = append(lintRes.Warnings, lint.ParamHint(in.Code, len(in.Params))...)
	lintRes.Warnings = append(lintRes.Warnings, lint.DescriptionHint(in.Description)...)

	// Duplicate code check (T17): if identical code hash exists under another name, do not create new entry
	codeHash := store.HashCode(in.Code)
	if a.Index != nil {
		if sim, err := a.Index.FindSimilarByHash(codeHash, in.Name); err == nil && sim != "" {
			return toolOK(map[string]any{
				"name":     sim,
				"saved":    false,
				"hash":     codeHash,
				"warnings": lintRes.Warnings,
				"similar":  sim,
			}, fmt.Sprintf("Duplicate code matches existing script %q; no new entry created.", sim)), nil
		}
	}

	// Near-duplicate check: same code that differs only in literal values (URLs,
	// strings, paths, numbers). Prefer one parameterized script over many copies.
	if !in.Overwrite && !in.AllowSimilar && a.Index != nil {
		if nh, ok := store.NormalizedHash(in.Code); ok {
			if sim, err := a.Index.FindSimilarByNorm(nh, in.Name); err == nil && sim != "" {
				return toolOK(map[string]any{
					"name":           sim,
					"saved":          false,
					"hash":           codeHash,
					"warnings":       lintRes.Warnings,
					"similar":        sim,
					"near_duplicate": true,
				}, fmt.Sprintf("Not saved: code is identical to %q except for literal values. "+
					"Run %q with args, or sv_save name=%q overwrite=true with params for the values that vary. "+
					"To keep both anyway, set allow_similar=true.", sim, sim, sim)), nil
			}
		}
	}

	// Risk calculation: cannot be lower than auto-detected risk
	detected := policy.Classify(in.Code, a.Cfg.ExtraHighRiskPatterns)
	finalRisk := detected
	if in.Risk != "" {
		if !policy.ValidRisk(in.Risk) {
			return toolErr("invalid_args", fmt.Sprintf("invalid risk %q", in.Risk), "Use low, medium, or high."), nil
		}
		finalRisk = policy.MaxRisk(detected, policy.RiskLevel(in.Risk))
	}

	sc := &store.Script{
		ScriptMeta: store.ScriptMeta{
			Name:        in.Name,
			Description: in.Description,
			Tags:        in.Tags,
			Aliases:     in.Aliases,
			Runtime:     strings.ToLower(in.Runtime),
			Risk:        string(finalRisk),
			Params:      in.Params,
			Secrets:     in.Secrets,
			Env:         in.Env,
			Status:      "active",
			Trust:       "trusted",
		},
		Code: in.Code,
	}

	saved, err := a.Store.Save(sc, in.Overwrite)
	if err != nil {
		if errors.Is(err, store.ErrExists) {
			return toolErr("exists", fmt.Sprintf("script %q already exists", in.Name), "Set overwrite=true to save a new version."), nil
		}
		return toolErr("internal", err.Error(), "Check SV_HOME permissions."), nil
	}
	if a.Index != nil {
		_ = a.Index.UpsertScript(saved)
	}

	warnings := lintRes.Warnings
	if warnings == nil {
		warnings = []string{}
	}
	return toolOK(map[string]any{
		"name":     saved.Name,
		"version":  saved.Version,
		"hash":     saved.Hash,
		"risk":     saved.Risk,
		"warnings": warnings,
		"similar":  "",
	}, fmt.Sprintf("Saved %s v%d (risk=%s).", saved.Name, saved.Version, saved.Risk)), nil
}

func (a *App) handleManage(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var in struct {
		Action  string `json:"action"`
		Name    string `json:"name"`
		Version int    `json:"version"`
		Path    string `json:"path"`
	}
	if err := unmarshalArgs(req, &in); err != nil {
		return toolErr("invalid_args", err.Error(), "Provide valid JSON arguments."), nil
	}

	switch in.Action {
	case "delete":
		sc, err := a.Store.Get(in.Name, 0)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return toolErr("not_found", fmt.Sprintf("script %q not found", in.Name), "Check script name."), nil
			}
			return toolErr("internal", err.Error(), "Check SV_HOME."), nil
		}
		ok, errRes := a.confirmAction(ctx, req, "delete", sc.Name, sc.Hash, "", "high", "permanent deletion of script and all versions", nil)
		if !ok {
			return errRes, nil
		}
		if err := a.Store.Delete(sc.Name); err != nil {
			return toolErr("internal", err.Error(), "Check SV_HOME permissions."), nil
		}
		_ = a.Approvals.Revoke(sc.Name)
		if a.Index != nil {
			_ = a.Index.DeleteScript(sc.Name)
		}
		return toolOK(map[string]any{"status": "deleted", "name": sc.Name}, fmt.Sprintf("Deleted %s.", sc.Name)), nil

	case "deprecate", "activate":
		newStatus := "deprecated"
		if in.Action == "activate" {
			newStatus = "active"
		}
		sc, err := a.Store.UpdateMeta(in.Name, func(s *store.Script) {
			s.Status = newStatus
		})
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return toolErr("not_found", fmt.Sprintf("script %q not found", in.Name), "Check script name."), nil
			}
			return toolErr("internal", err.Error(), "Check SV_HOME."), nil
		}
		if a.Index != nil {
			_ = a.Index.UpsertScript(sc)
		}
		return toolOK(map[string]any{"status": sc.Status, "version": sc.Version}, fmt.Sprintf("%s is now %s (v%d).", sc.Name, sc.Status, sc.Version)), nil

	case "rollback":
		if in.Version <= 0 {
			return toolErr("invalid_args", "version is required for rollback", "Specify a positive integer version."), nil
		}
		sc, err := a.Store.Rollback(in.Name, in.Version)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return toolErr("not_found", fmt.Sprintf("script %q version %d not found", in.Name, in.Version), "Check available versions."), nil
			}
			return toolErr("internal", err.Error(), "Check SV_HOME."), nil
		}
		if a.Index != nil {
			_ = a.Index.UpsertScript(sc)
		}
		return toolOK(map[string]any{"status": sc.Status, "version": sc.Version, "hash": sc.Hash}, fmt.Sprintf("Rolled back %s to v%d.", sc.Name, sc.Version)), nil

	case "export":
		if strings.TrimSpace(in.Path) == "" {
			return toolErr("invalid_args", "path is required for export", "Provide a destination path under allowed_roots."), nil
		}
		ok, cleanPath, err := a.Cfg.IsPathAllowed(in.Path)
		if err != nil || !ok {
			return toolErr("path_not_allowed", fmt.Sprintf("export path %q is outside allowed_roots", in.Path), "Choose a destination under allowed_roots."), nil
		}
		outPath, err := a.Store.Export(in.Name, cleanPath)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return toolErr("not_found", fmt.Sprintf("script %q not found", in.Name), "Check script name."), nil
			}
			return toolErr("internal", err.Error(), "Check destination permissions."), nil
		}
		return toolOK(map[string]any{"status": "exported", "path": outPath}, fmt.Sprintf("Exported %s to %s.", in.Name, outPath)), nil

	default:
		return toolErr("invalid_args", fmt.Sprintf("unknown action %q", in.Action), "Use delete, deprecate, activate, rollback, or export."), nil
	}
}

func (a *App) handleOutput(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var in struct {
		RunID  string `json:"run_id"`
		Offset int    `json:"offset"`
		Length int    `json:"length"`
		Stream string `json:"stream"`
	}
	if err := unmarshalArgs(req, &in); err != nil {
		return toolErr("invalid_args", err.Error(), "Provide valid JSON arguments."), nil
	}
	if strings.TrimSpace(in.RunID) == "" {
		return toolErr("invalid_args", "run_id is required", "Pass run_id from sv_run or sv_exec."), nil
	}

	var rec *index.RunRecord
	if a.Index != nil {
		rec, _ = a.Index.GetRun(in.RunID)
	}

	if rec != nil && rec.Status == "pending" {
		return toolOK(map[string]any{
			"run_id":      rec.RunID,
			"status":      "pending",
			"exit_code":   0,
			"duration_ms": 0,
			"content":     "",
			"offset":      in.Offset,
			"next_offset": in.Offset,
			"total_bytes": 0,
			"truncated":   false,
			"eof":         false,
		}, fmt.Sprintf("Run %s is still pending.", rec.RunID)), nil
	}

	content, nextOffset, totalBytes, eof, err := a.Runner.ReadOutput(in.RunID, in.Stream, in.Offset, in.Length)
	if err != nil {
		if errors.Is(err, runner.ErrRunNotFound) {
			return toolErr("run_not_found", fmt.Sprintf("run %q not found or expired", in.RunID), "Check run_id with sv runs."), nil
		}
		return toolErr("internal", err.Error(), "Check SV_HOME/runs."), nil
	}

	status := "ok"
	exitCode := 0
	var durMS int64
	truncated := !eof
	if rec != nil {
		status = rec.Status
		exitCode = rec.ExitCode
		durMS = rec.DurationMS
		truncated = rec.Truncated || !eof
	}

	return toolOK(map[string]any{
		"run_id":      in.RunID,
		"status":      status,
		"exit_code":   exitCode,
		"duration_ms": durMS,
		"content":     content,
		"offset":      in.Offset,
		"next_offset": nextOffset,
		"total_bytes": totalBytes,
		"truncated":   truncated,
		"eof":         eof,
	}, content), nil
}

func checkEnvRequirements(env store.EnvSpec) string {
	if len(env.OS) > 0 {
		cur := runtime.GOOS
		if cur == "darwin" {
			cur = "macos"
		}
		ok := false
		for _, o := range env.OS {
			ol := strings.ToLower(o)
			if ol == cur || (ol == "darwin" && cur == "macos") {
				ok = true
				break
			}
		}
		if !ok {
			return fmt.Sprintf("script requires OS %v, current OS is %s", env.OS, cur)
		}
	}
	for _, bin := range env.Requires {
		if _, err := exec.LookPath(bin); err != nil {
			return fmt.Sprintf("required executable %q not found in PATH", bin)
		}
	}
	return ""
}

func mapRunnerError(err error) *mcp.CallToolResult {
	switch {
	case errors.Is(err, runner.ErrRuntimeMissing):
		return toolErr("runtime_missing", err.Error(), "Install the runtime or configure [runtimes] in config.toml.")
	case errors.Is(err, runner.ErrPathNotAllowed):
		return toolErr("path_not_allowed", err.Error(), "Use a cwd under allowed_roots or update config.toml.")
	default:
		return toolErr("internal", err.Error(), "Check server stderr logs.")
	}
}
