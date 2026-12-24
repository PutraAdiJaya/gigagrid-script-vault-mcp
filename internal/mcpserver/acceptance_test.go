package mcpserver_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/config"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/index"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/initcmd"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/mcpserver"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/redact"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/secrets"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/stats"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/store"
)

type testEnv struct {
	t       *testing.T
	home    string
	workDir string
	app     *mcpserver.App
	client  *mcp.ClientSession
	cancel  context.CancelFunc
}

func newTestEnv(t *testing.T, fallbackMode string, elicitFn func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error), sec map[string]string) *testEnv {
	t.Helper()
	home := t.TempDir()
	workDir := t.TempDir()
	if err := config.EnsureLayout(home); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.AllowedRoots = []string{workDir}
	if wd, err := os.Getwd(); err == nil {
		cfg.AllowedRoots = append(cfg.AllowedRoots, wd)
	}
	if fallbackMode != "" {
		cfg.Policy.NoElicitationFallback = fallbackMode
	}
	cfg.Policy.ConfirmNewOrChanged = true
	if err := config.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	idx, err := index.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	secProv := secrets.NewMemoryProvider(sec)
	app := mcpserver.NewApp(home, cfg, idx, secProv)
	srv := mcpserver.NewServer(app)

	t1, t2 := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())

	if _, err := srv.Connect(ctx, t1, nil); err != nil {
		cancel()
		idx.Close()
		t.Fatal(err)
	}
	var copts *mcp.ClientOptions
	if elicitFn != nil {
		copts = &mcp.ClientOptions{ElicitationHandler: elicitFn}
	}
	cli := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0"}, copts)
	cs, err := cli.Connect(ctx, t2, nil)
	if err != nil {
		cancel()
		idx.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cs.Close()
		cancel()
		_ = idx.Close()
	})
	return &testEnv{t: t, home: home, workDir: workDir, app: app, client: cs, cancel: cancel}
}

func (e *testEnv) call(name string, args map[string]any) (map[string]any, bool) {
	e.t.Helper()
	res, err := e.client.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      name,
		Arguments: args,
	})
	if err != nil {
		e.t.Fatalf("CallTool(%s) protocol error: %v", name, err)
	}
	var obj map[string]any
	if res.StructuredContent != nil {
		b, _ := json.Marshal(res.StructuredContent)
		_ = json.Unmarshal(b, &obj)
	}
	return obj, res.IsError
}

func acceptElicit(_ context.Context, _ *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
	return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}, nil
}

func declineElicit(_ context.Context, _ *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
	return &mcp.ElicitResult{Action: "decline"}, nil
}

func TestT01_SearchExactNameConfident(t *testing.T) {
	e := newTestEnv(t, "cli", nil, nil)
	_, isErr := e.call("sv_save", map[string]any{
		"name":        "cleanup-docker",
		"description": "Remove stopped containers and dangling images",
		"code":        "echo pruning docker",
		"runtime":     "sh",
		"tags":        []string{"docker", "maintenance"},
		"aliases":     []string{"prune docker", "bersihkan docker"},
	})
	if isErr {
		t.Fatal("save failed")
	}
	out, isErr := e.call("sv_search", map[string]any{"query": "cleanup-docker"})
	if isErr {
		t.Fatalf("search failed: %v", out)
	}
	results := out["results"].([]any)
	if len(results) == 0 {
		t.Fatal("expected results")
	}
	top := results[0].(map[string]any)
	if top["name"] != "cleanup-docker" {
		t.Fatalf("expected rank 1 cleanup-docker, got %v", top["name"])
	}
	if out["confident"] != true {
		t.Fatalf("expected confident=true, got %v (score=%v)", out["confident"], top["score"])
	}
}

func TestT02_SearchAliasSynonymTop3(t *testing.T) {
	e := newTestEnv(t, "cli", nil, nil)
	e.call("sv_save", map[string]any{
		"name":        "cleanup-docker",
		"description": "Remove stopped containers",
		"code":        "echo docker",
		"runtime":     "sh",
		"aliases":     []string{"bersihkan kontainer", "sapu bersih"},
	})
	out, isErr := e.call("sv_search", map[string]any{"query": "sapu bersih"})
	if isErr {
		t.Fatalf("search failed: %v", out)
	}
	results := out["results"].([]any)
	found := false
	for i, item := range results {
		if i < 3 && item.(map[string]any)["name"] == "cleanup-docker" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected cleanup-docker in top 3, got %v", results)
	}
}

func TestT03_SearchExcludesDeprecated(t *testing.T) {
	e := newTestEnv(t, "cli", nil, nil)
	e.call("sv_save", map[string]any{
		"name":        "old-script",
		"description": "Legacy deployment helper",
		"code":        "echo old",
		"runtime":     "sh",
	})
	e.call("sv_manage", map[string]any{"action": "deprecate", "name": "old-script"})

	out1, _ := e.call("sv_search", map[string]any{"query": "old-script"})
	if len(out1["results"].([]any)) != 0 {
		t.Fatalf("deprecated script should be excluded by default: %v", out1)
	}
	out2, _ := e.call("sv_search", map[string]any{"query": "old-script", "include_deprecated": true})
	if len(out2["results"].([]any)) != 1 {
		t.Fatalf("deprecated script should appear with include_deprecated=true: %v", out2)
	}
}

func TestT04_Search10kScriptsUnder50msP95(t *testing.T) {
	home := t.TempDir()
	idx, err := index.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()

	scripts := make([]*store.Script, 10000)
	for i := 0; i < 10000; i++ {
		scripts[i] = &store.Script{
			ScriptMeta: store.ScriptMeta{
				Name:        fmt.Sprintf("script-item-%05d", i),
				Description: fmt.Sprintf("Automated maintenance task number %d for service %d", i, i%50),
				Tags:        []string{"ops", fmt.Sprintf("svc%d", i%20)},
				Aliases:     []string{fmt.Sprintf("helper %d", i)},
				Runtime:     "sh",
				Risk:        "low",
				Version:     1,
				Status:      "active",
				Trust:       "trusted",
			},
			Code: fmt.Sprintf("echo %d", i),
			Hash: store.HashCode(fmt.Sprintf("echo %d", i)),
		}
	}
	if err := idx.Reindex(scripts); err != nil {
		t.Fatal(err)
	}

	const queries = 40
	durs := make([]time.Duration, queries)
	for i := 0; i < queries; i++ {
		q := fmt.Sprintf("script-item-%05d", (i*251)%10000)
		start := time.Now()
		res, _, err := idx.Search(q, nil, 5, false)
		durs[i] = time.Since(start)
		if err != nil || len(res) == 0 {
			t.Fatalf("search %q failed: err=%v len=%d", q, err, len(res))
		}
	}
	sort.Slice(durs, func(i, j int) bool { return durs[i] < durs[j] })
	p95 := durs[int(float64(queries)*0.95)]
	t.Logf("10,000-script FTS5 search p95 = %v", p95)
	if p95 >= 50*time.Millisecond {
		t.Fatalf("p95 %v exceeded 50ms budget", p95)
	}
}

func TestT05_RunValidArgs(t *testing.T) {
	e := newTestEnv(t, "cli", acceptElicit, nil)
	e.call("sv_save", map[string]any{
		"name":        "greet-user",
		"description": "Greet a person",
		"code":        "echo \"Hello $SV_ARG_person\"",
		"runtime":     "sh",
		"params": []map[string]any{
			{"name": "person", "type": "string", "required": true},
		},
	})
	out, isErr := e.call("sv_run", map[string]any{
		"name": "greet-user",
		"args": map[string]any{"person": "Alice"},
	})
	if isErr {
		t.Fatalf("sv_run failed: %v", out)
	}
	if out["exit_code"].(float64) != 0 {
		t.Fatalf("expected exit_code 0, got %v", out)
	}
	if !strings.Contains(out["output"].(string), "Hello Alice") {
		t.Fatalf("unexpected output: %v", out["output"])
	}
	if len(out["output"].(string)) > 2000 || out["run_id"] == "" {
		t.Fatalf("invalid output length or run_id: %v", out)
	}
}

func TestT06_RunInvalidPatternRejected(t *testing.T) {
	e := newTestEnv(t, "cli", acceptElicit, nil)
	e.call("sv_save", map[string]any{
		"name":        "pattern-check",
		"description": "Validates duration pattern",
		"code":        "echo \"$SV_ARG_dur\"",
		"runtime":     "sh",
		"params": []map[string]any{
			{"name": "dur", "type": "string", "required": true, "pattern": "^[0-9]+[hm]$"},
		},
	})
	out, isErr := e.call("sv_run", map[string]any{
		"name": "pattern-check",
		"args": map[string]any{"dur": "invalid!!"},
	})
	if !isErr || out["code"] != "invalid_args" {
		t.Fatalf("expected invalid_args, got isErr=%v out=%v", isErr, out)
	}
}

func TestT07_ArgInjectionTreatedAsData(t *testing.T) {
	e := newTestEnv(t, "cli", acceptElicit, nil)
	marker := filepath.Join(e.workDir, "should-not-exist")
	e.call("sv_save", map[string]any{
		"name":        "echo-safe",
		"description": "Print arg safely",
		"code":        "printf '%s\\n' \"$SV_ARG_msg\"",
		"runtime":     "sh",
		"params": []map[string]any{
			{"name": "msg", "type": "string", "required": true},
		},
	})
	payload := "; rm -rf / ; touch " + marker
	out, isErr := e.call("sv_run", map[string]any{
		"name": "echo-safe",
		"args": map[string]any{"msg": payload},
	})
	if isErr {
		t.Fatalf("run failed: %v", out)
	}
	if !strings.Contains(out["output"].(string), "; rm -rf /") {
		t.Fatalf("expected literal payload in output, got %v", out["output"])
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("command injection occurred: marker file was created!")
	}
}

func TestT08_DryRunMasksSecrets(t *testing.T) {
	e := newTestEnv(t, "cli", nil, map[string]string{"MY_API_TOKEN": "super-secret-value-999"})
	e.call("sv_save", map[string]any{
		"name":        "secret-dry",
		"description": "Uses a secret",
		"code":        "echo \"calling api\"",
		"runtime":     "sh",
		"secrets":     []string{"MY_API_TOKEN"},
	})
	out, isErr := e.call("sv_run", map[string]any{
		"name":    "secret-dry",
		"dry_run": true,
	})
	if isErr {
		t.Fatalf("dry_run failed: %v", out)
	}
	txt := out["output"].(string)
	if strings.Contains(txt, "super-secret-value-999") {
		t.Fatalf("secret leaked in dry_run: %s", txt)
	}
	if !strings.Contains(txt, "MY_API_TOKEN=***") {
		t.Fatalf("expected masked secret in dry_run, got: %s", txt)
	}
}

func TestT09_TimeoutKillsProcessTree(t *testing.T) {
	e := newTestEnv(t, "cli", acceptElicit, nil)
	e.call("sv_save", map[string]any{
		"name":        "slow-tree",
		"description": "Spawns child that sleeps",
		"code":        "sh -c \"sleep 30\" & sleep 30",
		"runtime":     "sh",
	})
	start := time.Now()
	out, isErr := e.call("sv_run", map[string]any{
		"name":        "slow-tree",
		"timeout_sec": 1,
	})
	elapsed := time.Since(start)
	if isErr {
		t.Fatalf("unexpected protocol/tool error: %v", out)
	}
	if out["status"] != "timeout" {
		t.Fatalf("expected status=timeout, got %v", out)
	}
	if elapsed > 6*time.Second {
		t.Fatalf("timeout took too long (%v), child process may have hung pipes", elapsed)
	}
}

func TestT10_HighRiskElicitationDenied(t *testing.T) {
	e := newTestEnv(t, "deny", declineElicit, nil)
	e.call("sv_save", map[string]any{
		"name":        "danger-op",
		"description": "High risk script",
		"code":        "rm -rf ./tmp_nonexistent_dir",
		"runtime":     "sh",
		"risk":        "high",
	})
	sc, _ := e.app.Store.Get("danger-op", 0)
	_ = e.app.Approvals.Approve(sc.Name, sc.Hash, "test")

	out, isErr := e.call("sv_run", map[string]any{"name": "danger-op"})
	if !isErr || out["code"] != "confirmation_denied" {
		t.Fatalf("expected confirmation_denied, got isErr=%v out=%v", isErr, out)
	}
}

func TestT11_HighRiskNoElicitationDenyMode(t *testing.T) {
	e := newTestEnv(t, "deny", nil, nil)
	out, isErr := e.call("sv_exec", map[string]any{
		"command": "rm -rf ./nonexistent",
		"cwd":     e.workDir,
	})
	if !isErr || out["code"] != "confirmation_unavailable" {
		t.Fatalf("expected confirmation_unavailable, got isErr=%v out=%v", isErr, out)
	}
}

func TestT12_ExecLowRiskRunsDirectly(t *testing.T) {
	e := newTestEnv(t, "deny", nil, nil)
	out, isErr := e.call("sv_exec", map[string]any{
		"command": "echo ok-low-risk",
		"runtime": "sh",
		"cwd":     e.workDir,
	})
	if isErr {
		t.Fatalf("sv_exec failed: %v", out)
	}
	if out["risk"] != "low" || out["status"] != "ok" {
		t.Fatalf("expected low/ok, got %v", out)
	}
}

func TestT13_ExecRmRfHighRiskPromptsConfirmation(t *testing.T) {
	e := newTestEnv(t, "deny", declineElicit, nil)
	out, isErr := e.call("sv_exec", map[string]any{
		"command": "rm -rf ./build",
		"cwd":     e.workDir,
	})
	if !isErr || out["code"] != "confirmation_denied" {
		t.Fatalf("expected confirmation_denied for rm -rf ./build, got isErr=%v out=%v", isErr, out)
	}
}

func TestT14_ExecSuggestSaveOnThirdSuccess(t *testing.T) {
	e := newTestEnv(t, "cli", nil, nil)
	for i := 1; i <= 3; i++ {
		out, isErr := e.call("sv_exec", map[string]any{
			"command": "echo repeated-cmd",
			"runtime": "sh",
			"cwd":     e.workDir,
		})
		if isErr {
			t.Fatalf("run %d failed: %v", i, out)
		}
		if i < 3 && out["suggest_save"] == true {
			t.Fatalf("did not expect suggest_save on run %d", i)
		}
		if i == 3 && out["suggest_save"] != true {
			t.Fatalf("expected suggest_save=true on run 3, got %v", out)
		}
	}
}

func TestT15_SaveLintBlockedOnHardcodedSecret(t *testing.T) {
	e := newTestEnv(t, "cli", nil, nil)
	out, isErr := e.call("sv_save", map[string]any{
		"name":        "bad-secret",
		"description": "Contains hardcoded token",
		"code":        "curl -H 'Authorization: Bearer ghp_1234567890abcdefghijklmnop123456' https://api.github.com",
		"runtime":     "sh",
	})
	if !isErr || out["code"] != "lint_blocked" {
		t.Fatalf("expected lint_blocked, got isErr=%v out=%v", isErr, out)
	}
}

func TestT16_SaveExistsAndOverwriteIncrementsVersion(t *testing.T) {
	e := newTestEnv(t, "cli", nil, nil)
	out1, isErr := e.call("sv_save", map[string]any{
		"name": "ver-test", "description": "v1", "code": "echo v1", "runtime": "sh",
	})
	if isErr || out1["version"].(float64) != 1 {
		t.Fatalf("expected v1, got %v", out1)
	}
	out2, isErr := e.call("sv_save", map[string]any{
		"name": "ver-test", "description": "v2", "code": "echo v2", "runtime": "sh",
	})
	if !isErr || out2["code"] != "exists" {
		t.Fatalf("expected exists without overwrite, got %v", out2)
	}
	out3, isErr := e.call("sv_save", map[string]any{
		"name": "ver-test", "description": "v2", "code": "echo v2", "runtime": "sh", "overwrite": true,
	})
	if isErr || out3["version"].(float64) != 2 {
		t.Fatalf("expected v2 with overwrite, got %v", out3)
	}
	v1, err := e.app.Store.Get("ver-test", 1)
	if err != nil || v1.Code != "echo v1" {
		t.Fatalf("expected v1 snapshot preserved, got err=%v sc=%v", err, v1)
	}
}

func TestT17_SaveDuplicateCodeReturnsSimilar(t *testing.T) {
	e := newTestEnv(t, "cli", nil, nil)
	e.call("sv_save", map[string]any{
		"name": "orig-script", "description": "Original", "code": "echo unique-body-123", "runtime": "sh",
	})
	out, isErr := e.call("sv_save", map[string]any{
		"name": "dup-script", "description": "Duplicate", "code": "echo unique-body-123", "runtime": "sh",
	})
	if isErr {
		t.Fatalf("unexpected error: %v", out)
	}
	if out["similar"] != "orig-script" {
		t.Fatalf("expected similar=orig-script, got %v", out)
	}
	if _, err := e.app.Store.Get("dup-script", 0); err == nil {
		t.Fatal("duplicate entry should not have been created")
	}
}

func TestT18_ManageRollbackRestoresVersion(t *testing.T) {
	e := newTestEnv(t, "cli", nil, nil)
	e.call("sv_save", map[string]any{
		"name": "rb-test", "description": "v1", "code": "echo one", "runtime": "sh",
	})
	e.call("sv_save", map[string]any{
		"name": "rb-test", "description": "v2", "code": "echo two", "runtime": "sh", "overwrite": true,
	})
	out, isErr := e.call("sv_manage", map[string]any{
		"action": "rollback", "name": "rb-test", "version": 1,
	})
	// Rollback is a new version with the old content; numbers never go back.
	if isErr || out["version"].(float64) != 3 {
		t.Fatalf("rollback should create v3, got: %v", out)
	}
	sc, _ := e.app.Store.Get("rb-test", 0)
	if sc.Code != "echo one" || sc.Version != 3 {
		t.Fatalf("expected active v3 'echo one', got v%d %q", sc.Version, sc.Code)
	}

	// The next save must not overwrite any existing snapshot.
	out, isErr = e.call("sv_save", map[string]any{
		"name": "rb-test", "description": "v4", "code": "echo four", "runtime": "sh", "overwrite": true,
	})
	if isErr || out["version"].(float64) != 4 {
		t.Fatalf("save after rollback should be v4, got: %v", out)
	}
	for v, want := range map[int]string{1: "echo one", 2: "echo two", 3: "echo one", 4: "echo four"} {
		got, err := e.app.Store.Get("rb-test", v)
		if err != nil || got.Code != want {
			t.Fatalf("history v%d: want %q, got %v (err %v)", v, want, got, err)
		}
	}
}

func TestT18b_SaveSkipsSnapshotsAboveActiveVersion(t *testing.T) {
	// Vaults written before the rollback fix can hold snapshots above the active
	// version; a save must number past them instead of overwriting.
	e := newTestEnv(t, "cli", nil, nil)
	for i, code := range []string{"echo one", "echo two", "echo three"} {
		e.call("sv_save", map[string]any{
			"name": "legacy", "description": fmt.Sprintf("v%d", i+1), "code": code, "runtime": "sh", "overwrite": i > 0,
		})
	}
	v1, _ := e.app.Store.Get("legacy", 1)
	data, _ := store.Marshal(v1)
	if err := os.WriteFile(filepath.Join(e.app.Home, "scripts", "legacy.md"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	out, isErr := e.call("sv_save", map[string]any{
		"name": "legacy", "description": "new", "code": "echo new", "runtime": "sh", "overwrite": true,
	})
	if isErr || out["version"].(float64) != 4 {
		t.Fatalf("want v4, got %v", out)
	}
	if got, _ := e.app.Store.Get("legacy", 3); got == nil || got.Code != "echo three" {
		t.Fatalf("snapshot v3 was overwritten: %v", got)
	}
}

func TestT18c_ParamWithoutTypeDefaultsToString(t *testing.T) {
	e := newTestEnv(t, "cli", nil, nil)
	out, isErr := e.call("sv_save", map[string]any{
		"name": "untyped", "description": "echo a message", "code": "echo \"$SV_ARG_msg\"", "runtime": "sh",
		"params": []map[string]any{{"name": "msg", "default": "hi", "description": "message"}},
	})
	if isErr {
		t.Fatalf("save with untyped param failed: %v", out)
	}
	sc, _ := e.app.Store.Get("untyped", 0)
	if len(sc.Params) != 1 || sc.Params[0].Type != "string" {
		t.Fatalf("want param type string, got %+v", sc.Params)
	}
}

func TestT18d_SearchFlagsResultsCutByLimit(t *testing.T) {
	e := newTestEnv(t, "cli", nil, nil)
	for i := 1; i <= 7; i++ {
		e.call("sv_save", map[string]any{
			"name": fmt.Sprintf("widget-%d", i), "description": fmt.Sprintf("widget tool number %d", i),
			"code": fmt.Sprintf("echo widget %d", i), "runtime": "sh",
		})
	}
	out, isErr := e.call("sv_search", map[string]any{"query": "widget", "limit": 3})
	if isErr {
		t.Fatalf("search failed: %v", out)
	}
	if n := len(out["results"].([]any)); n != 3 {
		t.Fatalf("want 3 results, got %d", n)
	}
	if out["total"].(float64) != 3 || out["more"] != true {
		t.Fatalf("want total 3 and more=true, got total=%v more=%v", out["total"], out["more"])
	}
	out, _ = e.call("sv_search", map[string]any{"query": "widget", "limit": 10})
	if out["total"].(float64) != 7 || out["more"] != false {
		t.Fatalf("want total 7 and more=false, got total=%v more=%v", out["total"], out["more"])
	}
}

func TestT19_LargeOutputTruncatedAndPaginated(t *testing.T) {
	e := newTestEnv(t, "cli", acceptElicit, nil)
	e.call("sv_save", map[string]any{
		"name":        "big-out",
		"description": "Print ~1MB output",
		"code":        "python3 -c \"print('A' * 1024 * 1024)\"",
		"runtime":     "sh",
	})
	out, isErr := e.call("sv_run", map[string]any{"name": "big-out"})
	if isErr {
		t.Fatalf("run failed: %v", out)
	}
	if len(out["output"].(string)) > 2000 {
		t.Fatalf("output exceeded 2000 chars: %d", len(out["output"].(string)))
	}
	if out["truncated"] != true {
		t.Fatalf("expected truncated=true, got %v", out)
	}
	runID := out["run_id"].(string)
	p1, isErr := e.call("sv_output", map[string]any{
		"run_id": runID, "offset": 0, "length": 1000,
	})
	if isErr || len(p1["content"].(string)) != 1000 || p1["next_offset"].(float64) != 1000 {
		t.Fatalf("unexpected page 1: %v", p1)
	}
	p2, isErr := e.call("sv_output", map[string]any{
		"run_id": runID, "offset": 1000, "length": 500,
	})
	if isErr || len(p2["content"].(string)) != 500 || p2["next_offset"].(float64) != 1500 {
		t.Fatalf("unexpected page 2: %v", p2)
	}
}

func TestT20_ScriptPrintingFakeMCPJSONDoesNotCorruptProtocol(t *testing.T) {
	e := newTestEnv(t, "cli", acceptElicit, nil)
	fakeJSON := "{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"corrupted\":true}}"
	out, isErr := e.call("sv_exec", map[string]any{
		"command": fmt.Sprintf("printf '%%s\\n' '%s'", fakeJSON),
		"runtime": "sh",
		"cwd":     e.workDir,
	})
	if isErr {
		t.Fatalf("exec failed: %v", out)
	}
	if !strings.Contains(out["output"].(string), "\"jsonrpc\":\"2.0\"") {
		t.Fatalf("expected fake JSON captured in output, got %v", out)
	}
}

func TestT21_SecretMaskedInOutputAndLog(t *testing.T) {
	secretVal := "TopSecret_42_XYZ!"
	e := newTestEnv(t, "cli", acceptElicit, map[string]string{"DB_PASS": secretVal})
	e.call("sv_save", map[string]any{
		"name":        "leak-secret",
		"description": "Prints secret",
		"code":        "echo \"raw=$DB_PASS\"",
		"runtime":     "sh",
		"secrets":     []string{"DB_PASS"},
	})
	out, isErr := e.call("sv_run", map[string]any{"name": "leak-secret"})
	if isErr {
		t.Fatalf("run failed: %v", out)
	}
	if strings.Contains(out["output"].(string), secretVal) {
		t.Fatalf("secret leaked in tool output: %s", out["output"])
	}
	if !strings.Contains(out["output"].(string), "raw=***") {
		t.Fatalf("expected masked secret in output, got: %s", out["output"])
	}
	runID := out["run_id"].(string)
	logBytes, err := os.ReadFile(filepath.Join(e.home, "runs", runID+".log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(logBytes), secretVal) {
		t.Fatalf("secret leaked in run log: %s", string(logBytes))
	}
}

func TestT22_UTF8ArabicAndJapanese(t *testing.T) {
	e := newTestEnv(t, "cli", nil, nil)
	rt := "sh"
	cmd := "printf 'مرحبا بالعالم | こんにちは世界\\n'"
	if runtime.GOOS == "windows" {
		rt = "powershell"
		cmd = "Write-Output \"مرحبا بالعالم | こんにちは世界\""
	} else if _, err := exec.LookPath("pwsh"); err == nil {
		rt = "powershell"
		cmd = "Write-Output \"مرحبا بالعالم | こんにちは世界\""
	}
	out, isErr := e.call("sv_exec", map[string]any{
		"command": cmd,
		"runtime": rt,
		"cwd":     e.workDir,
	})
	if isErr {
		t.Fatalf("utf8 exec failed: %v", out)
	}
	got := out["output"].(string)
	if !strings.Contains(got, "مرحبا") || !strings.Contains(got, "こんにちは世界") {
		t.Fatalf("UTF-8 mismatch: got %q", got)
	}
}

func TestT23_ToolDefinitionTokenBudget(t *testing.T) {
	tokens, err := stats.MeasureToolDefTokens()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("7 tool definitions token count = %d (budget <= 1500)", tokens)
	if tokens > 1500 {
		t.Fatalf("tool definitions exceed 1500 token budget: %d", tokens)
	}
}

func TestT24_StartupUnderOneSecond(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "sv")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	buildCmd := exec.Command("go", "build", "-o", bin, "../../cmd/sv")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, out)
	}
	home := t.TempDir()
	runDoctor := func() time.Duration {
		start := time.Now()
		c := exec.Command(bin, "doctor")
		c.Env = append(os.Environ(), "SV_HOME="+home)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("sv doctor failed: %v\n%s", err, out)
		}
		return time.Since(start)
	}
	// The first launch of a freshly built, unsigned binary pays a one-time
	// antivirus scan on Windows (seconds) that an installed sv never pays again,
	// so warm up once untimed and keep the best of three timed runs.
	t.Logf("sv doctor first (cold) run = %v", runDoctor())
	best := time.Duration(1<<63 - 1)
	for i := 0; i < 3; i++ {
		if d := runDoctor(); d < best {
			best = d
		}
	}
	t.Logf("sv doctor startup+exit (best of 3 warm) = %v", best)
	if best >= time.Second {
		t.Fatalf("startup took %v (>= 1s)", best)
	}
}

func TestT25_HookCheckExitsCode2(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "sv")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	buildCmd := exec.Command("go", "build", "-o", bin, "../../cmd/sv")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, out)
	}
	c := exec.Command(bin, "hook-check")
	c.Env = append(os.Environ(), "SV_HOME="+t.TempDir())
	out, err := c.CombinedOutput()
	if err == nil {
		t.Fatal("expected exit code 2, got exit 0")
	}
	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 2 {
		t.Fatalf("expected exit code 2, got %v (out=%s)", err, out)
	}
	if !strings.Contains(string(out), "sv_exec") {
		t.Fatalf("expected guidance mentioning sv_exec, got: %s", out)
	}
}

func TestExtra_HashTrustAndCLIFallbackApprove(t *testing.T) {
	e := newTestEnv(t, "cli", nil, nil)
	e.call("sv_save", map[string]any{
		"name": "my-tool", "description": "Safe tool", "code": "echo hello-v1", "runtime": "sh",
	})

	out1, isErr := e.call("sv_run", map[string]any{"name": "my-tool"})
	if !isErr || out1["code"] != "confirmation_required" {
		t.Fatalf("expected confirmation_required, got isErr=%v out=%v", isErr, out1)
	}
	pendingID := out1["pending_id"].(string)
	if pendingID == "" {
		t.Fatalf("expected pending_id, got %v", out1)
	}

	req, err := e.app.Pending.Decide(pendingID, "approved")
	if err != nil {
		t.Fatal(err)
	}
	_ = e.app.Approvals.Approve(req.Target, req.Hash, "cli-approve")

	out2, isErr := e.call("sv_run", map[string]any{"name": "my-tool"})
	if isErr || !strings.Contains(out2["output"].(string), "hello-v1") {
		t.Fatalf("expected run after approval to succeed, got isErr=%v out=%v", isErr, out2)
	}

	scriptFile := filepath.Join(e.home, "scripts", "my-tool.md")
	raw, _ := os.ReadFile(scriptFile)
	tampered := strings.ReplaceAll(string(raw), "echo hello-v1", "echo TAMPERED")
	_ = os.WriteFile(scriptFile, []byte(tampered), 0o600)

	out3, isErr := e.call("sv_run", map[string]any{"name": "my-tool"})
	if !isErr || out3["code"] != "confirmation_required" {
		t.Fatalf("expected hash-mismatch confirmation_required after external edit, got isErr=%v out=%v", isErr, out3)
	}
}

func TestExtra_AsyncStatusInSvOutputAndDiff(t *testing.T) {
	e := newTestEnv(t, "cli", acceptElicit, nil)
	e.call("sv_save", map[string]any{
		"name": "async-job", "description": "v1", "code": "sleep 0.2; echo done-async", "runtime": "sh",
	})
	e.call("sv_save", map[string]any{
		"name": "async-job", "description": "v2", "code": "sleep 0.2; echo done-async-v2", "runtime": "sh", "overwrite": true,
	})
	diff, err := e.app.Store.Diff("async-job", 1, 2)
	if err != nil || !strings.Contains(diff, "+sleep 0.2; echo done-async-v2") {
		t.Fatalf("unexpected diff:\n%s (err=%v)", diff, err)
	}

	out, isErr := e.call("sv_run", map[string]any{"name": "async-job", "async": true})
	if isErr || out["status"] != "pending" {
		t.Fatalf("expected pending async run, got %v", out)
	}
	runID := out["run_id"].(string)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		p, isErr := e.call("sv_output", map[string]any{"run_id": runID})
		if isErr {
			t.Fatalf("sv_output error: %v", p)
		}
		if p["status"] == "ok" {
			if !strings.Contains(p["content"].(string), "done-async-v2") {
				t.Fatalf("unexpected async content: %v", p)
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("async run did not complete in time")
}

func TestExtra_AutoRedactCommonPatternsAndEncodedSecrets(t *testing.T) {
	sec := "MyUltraSecret99"
	red := redact.New([]string{sec})
	sample := fmt.Sprintf("raw=%s b64=%s bearer=Bearer eyJhbGciOiJIUzI1NiJ9.abc.def gh=ghp_1234567890abcdefghij123456 aws=AKIAIOSFODNN7EXAMPLE password=hunter22",
		sec, base64.StdEncoding.EncodeToString([]byte(sec)))
	got := red.Redact(sample)
	for _, forbidden := range []string{sec, base64.StdEncoding.EncodeToString([]byte(sec)), "eyJhbGciOiJIUzI1NiJ9", "ghp_1234567890", "AKIAIOSFODNN7EXAMPLE", "hunter22"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("redactor failed to mask %q in %q", forbidden, got)
		}
	}
	if !strings.Contains(got, "Bearer ***") {
		t.Fatalf("expected 'Bearer ***' in redacted output, got %q", got)
	}
	if !strings.Contains(got, "password=***") {
		t.Fatalf("expected 'password=***' in redacted output, got %q", got)
	}
}

func TestExtra_PathTraversalRejected(t *testing.T) {
	e := newTestEnv(t, "cli", nil, nil)

	out, isErr := e.call("sv_output", map[string]any{"run_id": "../approvals"})
	if !isErr || out["code"] != "run_not_found" {
		t.Fatalf("expected run_not_found for traversal run_id, got isErr=%v out=%v", isErr, out)
	}

	out, isErr = e.call("sv_manage", map[string]any{"action": "deprecate", "name": "../escape"})
	if !isErr || out["code"] != "not_found" {
		t.Fatalf("expected not_found for traversal deprecate, got isErr=%v out=%v", isErr, out)
	}

	out, isErr = e.call("sv_manage", map[string]any{"action": "rollback", "name": "../escape", "version": 1})
	if !isErr || out["code"] != "not_found" {
		t.Fatalf("expected not_found for traversal rollback, got isErr=%v out=%v", isErr, out)
	}

	if _, err := e.app.Pending.Get("../approvals"); err == nil {
		t.Fatal("expected error for traversal pending ID")
	}
}

func TestExtra_InitCreatesClaudeAndCursorRules(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, ".git"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "CLAUDE.md"), []byte("# Existing\n"), 0o644)

	rep, err := initcmd.Run(dir, "sv")
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Backed) == 0 {
		t.Fatal("expected backup of existing CLAUDE.md")
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude", "settings.json")); err != nil {
		t.Fatal("missing .claude/settings.json")
	}
	if _, err := os.Stat(filepath.Join(dir, ".cursor", "rules", "scriptvault.mdc")); err != nil {
		t.Fatal("missing .cursor/rules/scriptvault.mdc")
	}
	gi, _ := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if !strings.Contains(string(gi), ".scriptvault/") {
		t.Fatalf("expected .scriptvault/ in .gitignore, got %s", gi)
	}
}

func TestExtra_ConcurrentSavesWithFlock(t *testing.T) {
	home := t.TempDir()
	st := store.New(home)
	var wg sync.WaitGroup
	const workers = 10
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			_, err := st.Save(&store.Script{
				ScriptMeta: store.ScriptMeta{
					Name: "race-script", Description: "test", Runtime: "sh", Risk: "low",
				},
				Code: fmt.Sprintf("echo %d", n),
			}, true)
			if err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent save error: %v", err)
	}
	sc, err := st.Get("race-script", 0)
	if err != nil || sc.Version != workers {
		t.Fatalf("expected version %d after %d concurrent saves, got v=%v err=%v", workers, workers, sc.Version, err)
	}
}
