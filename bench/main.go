// Command tokenbench produces the reproducible token-savings evidence used in README.md.
//
// Usage (from the repo root):
//
//	go run ./bench -sv ./sv -out docs/evidence/benchmark.json
//
// All token counts use tiktoken-go with the cl100k_base encoding.
// Tool calls go through a real MCP client session against the real sv server.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	tiktoken "github.com/pkoukk/tiktoken-go"

	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/mcpserver"
)

var enc *tiktoken.Tiktoken

func toks(s string) int { return len(enc.Encode(s, nil, nil)) }

func js(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

type call struct {
	ArgsTokens   int    `json:"args_tokens"`
	ResultTokens int    `json:"result_tokens"`
	Text         string `json:"-"`
	Raw          string `json:"-"`
}

func (c call) total() int { return c.ArgsTokens + c.ResultTokens }

type report struct {
	GeneratedAt   string         `json:"generated_at"`
	Encoding      string         `json:"encoding"`
	ToolDefTokens int            `json:"tool_definition_tokens"`
	ToolDefBudget int            `json:"tool_definition_budget"`
	ScenarioA     map[string]any `json:"scenario_a_script_reuse"`
	ScenarioB     map[string]any `json:"scenario_b_output_capping"`
	ScenarioC     map[string]any `json:"scenario_c_cache_vs_no_cache"`
	Assumptions   []string       `json:"assumptions"`
}

func main() {
	svBin := flag.String("sv", "./sv", "path to the compiled sv binary")
	out := flag.String("out", "", "write JSON report to this file (default: stdout only)")
	flag.Parse()

	var err error
	enc, err = tiktoken.GetEncoding("cl100k_base")
	check(err)
	abs, err := filepath.Abs(*svBin)
	check(err)

	rep := report{GeneratedAt: time.Now().UTC().Format(time.RFC3339), Encoding: "cl100k_base", ToolDefBudget: 1500}
	rep.ScenarioA = scenarioA(abs)
	rep.ScenarioB = scenarioB(abs)
	rep.ScenarioC = scenarioC(abs)
	rep.ToolDefTokens = rep.ScenarioA["tool_definition_tokens"].(int)
	rep.Assumptions = []string{
		"Without ScriptVault: every run the model writes the full script into a shell tool call (output tokens) and receives the full stdout (input tokens).",
		"With ScriptVault: every reuse = sv_search + sv_run, counting the JSON arguments the model writes and the full tool results it receives (structuredContent + text).",
		"Tool definitions (630 tokens) are sent with every model request while the server is connected. Three overhead models are reported: charged once per session, once per reuse (search+run in one request), and twice per reuse (search and run in separate requests).",
		"Without ScriptVault the shell tool definition overhead is NOT counted, which favours the baseline.",
		"The one-time cost of writing the script for sv_save is not amortised; it is the same as writing it once without ScriptVault.",
	}
	b, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Println(string(b))
	if *out != "" {
		check(os.MkdirAll(filepath.Dir(*out), 0o755))
		check(os.WriteFile(*out, append(b, '\n'), 0o644))
	}
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "tokenbench:", err)
		os.Exit(1)
	}
}

// ---- MCP plumbing -------------------------------------------------------

type session struct {
	cs   *mcp.ClientSession
	home string
	work string
	defs int
}

func startSession(svBin string) *session {
	home, err := os.MkdirTemp("", "sv-bench-home-")
	check(err)
	work, err := os.MkdirTemp("", "sv-bench-work-")
	check(err)
	cfg := fmt.Sprintf("allowed_roots = ['%s']\n\n[policy]\nno_elicitation_fallback = \"cli\"\nconfirm_new_or_changed = true\n", filepath.ToSlash(work))
	check(os.WriteFile(filepath.Join(home, "config.toml"), []byte(cfg), 0o600))

	ctx := context.Background()
	cmd := exec.Command(svBin, "serve")
	cmd.Env = append(os.Environ(), "SV_HOME="+home)
	cmd.Dir = work
	cmd.Stderr = os.Stderr
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "tokenbench", Version: "1"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	check(err)
	return &session{cs: cs, home: home, work: work, defs: toolDefTokens()}
}

// toolDefTokens counts the 7 tool definitions exactly as TestT23 does.
func toolDefTokens() int {
	b, err := json.Marshal(mcpserver.ToolDefinitions())
	check(err)
	return toks(string(b))
}

func (s *session) call(name string, args map[string]any) (call, bool) {
	res, err := s.cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	check(err)
	text := ""
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text += tc.Text
		}
	}
	raw := js(res.StructuredContent)
	return call{ArgsTokens: toks(js(args)), ResultTokens: toks(raw) + toks(text), Text: text, Raw: raw}, res.IsError
}

// approveAll approves every pending CLI request, like a user running "sv approve <id>".
func (s *session) approveAll(svBin string) {
	dir := filepath.Join(s.home, "pending")
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		id := strings.TrimSuffix(e.Name(), ".json")
		c := exec.Command(svBin, "approve", id)
		c.Env = append(os.Environ(), "SV_HOME="+s.home)
		_ = c.Run()
	}
}

func pct(without, with int) float64 {
	if without == 0 {
		return 0
	}
	return float64(without-with) * 100 / float64(without)
}

// ---- Scenario A ---------------------------------------------------------

func scenarioA(svBin string) map[string]any {
	codeBytes, err := os.ReadFile(filepath.Join("bench", "fixtures", "maintenance.sh"))
	check(err)
	code := string(codeBytes)

	// Baseline: run the script directly, as a plain shell tool would, and capture full stdout.
	work, err := os.MkdirTemp("", "sv-bench-base-")
	check(err)
	for i := 1; i <= 12; i++ {
		p := filepath.Join(work, "logs", fmt.Sprintf("app-%d.log", i))
		check(os.MkdirAll(filepath.Dir(p), 0o755))
		check(os.WriteFile(p, []byte(fmt.Sprintf("log line %d\n", i)), 0o644))
		if i <= 5 {
			old := time.Now().Add(-20 * 24 * time.Hour)
			check(os.Chtimes(p, old, old))
		}
	}
	base := exec.Command("bash", "-c", code)
	base.Dir = work
	var bout bytes.Buffer
	base.Stdout = &bout
	base.Stderr = &bout
	check(base.Run())
	// The ##SV_SUMMARY## markers exist only for ScriptVault; exclude them from the baseline (favours baseline).
	var lines []string
	for _, l := range strings.Split(bout.String(), "\n") {
		if strings.TrimSpace(l) != "##SV_SUMMARY##" {
			lines = append(lines, l)
		}
	}
	baseOut := strings.Join(lines, "\n")

	codeTok := toks(code)
	baseOutTok := toks(baseOut)
	shellArgsTok := toks(js(map[string]any{"command": code}))
	withoutPerRun := shellArgsTok + baseOutTok

	// ScriptVault path through real MCP.
	s := startSession(svBin)
	defer s.cs.Close()
	for i := 1; i <= 12; i++ {
		p := filepath.Join(s.work, "logs", fmt.Sprintf("app-%d.log", i))
		check(os.MkdirAll(filepath.Dir(p), 0o755))
		check(os.WriteFile(p, []byte(fmt.Sprintf("log line %d\n", i)), 0o644))
		if i <= 5 {
			old := time.Now().Add(-20 * 24 * time.Hour)
			check(os.Chtimes(p, old, old))
		}
	}
	saveArgs := map[string]any{
		"name":        "nightly-maintenance",
		"description": "Nightly maintenance: archive old logs, write report, show disk usage",
		"code":        code,
		"runtime":     "bash",
		"tags":        []string{"maintenance", "logs"},
		"aliases":     []string{"cleanup logs", "bersihkan log", "nightly cleanup"},
		"params": []map[string]any{
			{"name": "keep_days", "type": "number", "default": 7},
			{"name": "dry_run", "type": "bool", "default": false},
		},
	}
	save, isErr := s.call("sv_save", saveArgs)
	if isErr {
		panic("sv_save failed: " + save.Raw)
	}

	searchArgs := map[string]any{"query": "nightly maintenance logs"}
	search, _ := s.call("sv_search", searchArgs)
	runArgs := map[string]any{"name": "nightly-maintenance", "args": map[string]any{"keep_days": 7}}
	run, isErr := s.call("sv_run", runArgs)
	if isErr && strings.Contains(run.Raw, "confirmation_required") {
		s.approveAll(svBin)
		run, isErr = s.call("sv_run", runArgs)
	}
	if isErr {
		panic("sv_run failed: " + run.Raw + run.Text)
	}

	calls := search.total() + run.total()
	// Overhead models, per reuse:
	//  once:    630 charged once per session (reported separately, amortised over N)
	//  1req:    630 per reuse (search + run batched in one model request)
	//  2req:    2 x 630 per reuse (search and run in separate model requests)

	type point struct {
		Runs         int     `json:"runs"`
		Without      int     `json:"without_scriptvault"`
		WithOnce     int     `json:"with_sv_overhead_once_per_session"`
		SavedPctOnce float64 `json:"saved_pct_overhead_once_per_session"`
		With1Req     int     `json:"with_sv_overhead_1_request_per_reuse"`
		SavedPct1Req float64 `json:"saved_pct_overhead_1_request_per_reuse"`
		With2Req     int     `json:"with_sv_overhead_2_requests_per_reuse"`
		SavedPct2Req float64 `json:"saved_pct_overhead_2_requests_per_reuse"`
	}
	var pts []point
	for _, n := range []int{1, 2, 3, 5, 10, 20} {
		w := n * withoutPerRun
		o := s.defs + n*calls
		r1 := n * (calls + s.defs)
		r2 := n * (calls + 2*s.defs)
		pts = append(pts, point{n, w, o, pct(w, o), r1, pct(w, r1), r2, pct(w, r2)})
	}
	breakevenOnce := -1
	if withoutPerRun > calls {
		breakevenOnce = 1
		for s.defs+breakevenOnce*calls >= breakevenOnce*withoutPerRun {
			breakevenOnce++
		}
	}

	return map[string]any{
		"tool_definition_tokens":          s.defs,
		"script_lines":                    len(strings.Split(strings.TrimRight(code, "\n"), "\n")),
		"script_bytes":                    len(code),
		"script_code_tokens":              codeTok,
		"baseline_shell_call_args_tokens": shellArgsTok,
		"baseline_full_stdout_tokens":     baseOutTok,
		"baseline_full_stdout":            baseOut,
		"without_tokens_per_run":          withoutPerRun,
		"sv_save_args_tokens_one_time":    save.ArgsTokens,
		"sv_search_args_tokens":           search.ArgsTokens,
		"sv_search_result_tokens":         search.ResultTokens,
		"sv_run_args_tokens":              run.ArgsTokens,
		"sv_run_result_tokens":            run.ResultTokens,
		"sv_run_result_text":              run.Text,
		"sv_calls_tokens_per_reuse":       calls,
		"points":                          pts,
		"break_even_runs_overhead_once":   breakevenOnce,
	}
}

// ---- Scenario B ---------------------------------------------------------

func scenarioB(svBin string) map[string]any {
	s := startSession(svBin)
	defer s.cs.Close()
	res := map[string]any{}
	for _, target := range []int{50 * 1024, 200 * 1024} {
		var b strings.Builder
		i := 0
		for b.Len() < target {
			fmt.Fprintf(&b, "2026-12-18T07:%02d:%02dZ INFO  build step %04d: compiling package internal/module%02d/component_%03d ok (%d ms)\n",
				(i/60)%60, i%60, i, i%40, i%997, 10+i%90)
			i++
		}
		logPath := filepath.Join(s.work, fmt.Sprintf("build-%dkb.log", target/1024))
		check(os.WriteFile(logPath, []byte(b.String()), 0o644))
		raw := b.String()

		// The path is quoted because temp dirs may contain spaces.
		runArgs := map[string]any{"command": `cat "` + filepath.ToSlash(logPath) + `"`, "runtime": "bash"}
		run, isErr := s.call("sv_exec", runArgs)
		if isErr {
			panic("sv_exec failed: " + run.Raw)
		}
		without := toks(raw)
		with := run.total()
		res[fmt.Sprintf("%dkb", target/1024)] = map[string]any{
			"raw_bytes":                len(raw),
			"raw_lines":                strings.Count(raw, "\n"),
			"without_tokens":           without,
			"sv_exec_args_tokens":      run.ArgsTokens,
			"sv_exec_result_tokens":    run.ResultTokens,
			"with_tokens":              with,
			"saved_tokens":             without - with,
			"saved_pct":                pct(without, with),
			"sv_exec_result_text_head": head(run.Text, 300),
		}
	}
	return res
}

// ---- Scenario C ---------------------------------------------------------

// scenarioC compares three ways of running the same script N times:
//
//	no_cache:   model writes the full script into a shell call every run (no ScriptVault).
//	cold:       first use through ScriptVault = sv_save (writes script once) + sv_run.
//	warm:       every later use = sv_search + sv_run (cache hit, script not re-sent).
//
// It also measures wall-clock latency of cold vs warm calls, and prices the
// tool-definition overhead with and without provider prompt caching
// (cached input read ~0.1x, output ~5x input; relative units, not dollars).
func scenarioC(svBin string) map[string]any {
	codeBytes, err := os.ReadFile(filepath.Join("bench", "fixtures", "maintenance.sh"))
	check(err)
	code := string(codeBytes)

	s := startSession(svBin)
	defer s.cs.Close()
	for i := 1; i <= 12; i++ {
		p := filepath.Join(s.work, "logs", fmt.Sprintf("app-%d.log", i))
		check(os.MkdirAll(filepath.Dir(p), 0o755))
		check(os.WriteFile(p, []byte(fmt.Sprintf("log line %d\n", i)), 0o644))
	}

	saveArgs := map[string]any{
		"name": "cache-bench", "description": "Cache benchmark maintenance script",
		"code": code, "runtime": "bash", "tags": []string{"bench"},
		"aliases": []string{"cache bench"},
	}
	t0 := time.Now()
	save, isErr := s.call("sv_save", saveArgs)
	if isErr {
		panic("sv_save failed: " + save.Raw)
	}
	runArgs := map[string]any{"name": "cache-bench"}
	run, isErr := s.call("sv_run", runArgs)
	if isErr && strings.Contains(run.Raw, "confirmation_required") {
		s.approveAll(svBin)
		run, isErr = s.call("sv_run", runArgs)
	}
	if isErr {
		panic("sv_run failed: " + run.Raw + run.Text)
	}
	coldLatency := time.Since(t0)

	// Warm: repeat search+run several times and take the median latency.
	var lats []time.Duration
	var search, warmRun call
	for i := 0; i < 7; i++ {
		t := time.Now()
		search, _ = s.call("sv_search", map[string]any{"query": "cache benchmark maintenance"})
		warmRun, isErr = s.call("sv_run", runArgs)
		if isErr {
			panic("warm sv_run failed: " + warmRun.Raw + warmRun.Text)
		}
		lats = append(lats, time.Since(t))
	}
	sort.Slice(lats, func(i, j int) bool { return lats[i] < lats[j] })
	warmLatency := lats[len(lats)/2]

	baseArgs := toks(js(map[string]any{"command": code}))
	baseOut := run.ResultTokens // comparable stdout size
	noCachePerRun := baseArgs + baseOut
	coldTokens := save.total() + run.total()
	warmTokens := search.total() + warmRun.total()

	const cachedRead, outMult = 0.1, 5.0
	type point struct {
		Runs              int     `json:"runs"`
		NoCache           int     `json:"no_cache_tokens"`
		ScriptVault       int     `json:"scriptvault_tokens_defs_once"`
		SavedPct          float64 `json:"saved_pct_defs_once"`
		NoCacheCost       float64 `json:"no_cache_cost_units"`
		SvCostPromptCache float64 `json:"scriptvault_cost_units_prompt_cached_defs"`
		SvCostNoPrompt    float64 `json:"scriptvault_cost_units_defs_uncached_every_request"`
	}
	var pts []point
	for _, n := range []int{1, 2, 3, 5, 10, 20} {
		nc := n * noCachePerRun
		sv := s.defs + coldTokens + (n-1)*warmTokens
		// cost units: input=1, output=5 (script args written by model are output tokens).
		ncCost := float64(n) * (float64(baseArgs)*outMult + float64(baseOut))
		argsOut := float64(save.ArgsTokens+run.ArgsTokens) + float64(n-1)*float64(search.ArgsTokens+warmRun.ArgsTokens)
		resIn := float64(save.ResultTokens+run.ResultTokens) + float64(n-1)*float64(search.ResultTokens+warmRun.ResultTokens)
		base := argsOut*outMult + resIn
		reqs := float64(n) * 2
		pts = append(pts, point{n, nc, sv, pct(nc, sv), ncCost,
			base + float64(s.defs) + (reqs-1)*float64(s.defs)*cachedRead,
			base + reqs*float64(s.defs)})
	}
	return map[string]any{
		"no_cache_tokens_per_run": noCachePerRun,
		"cold_tokens_first_use":   coldTokens,
		"warm_tokens_per_reuse":   warmTokens,
		"tool_definition_tokens":  s.defs,
		"cold_latency_ms":         coldLatency.Milliseconds(),
		"warm_latency_median_ms":  warmLatency.Milliseconds(),
		"points":                  pts,
		"note":                    "cost units: input token = 1, output token = 5, cached input read = 0.1. Relative only; not real prices.",
	}
}

func head(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
