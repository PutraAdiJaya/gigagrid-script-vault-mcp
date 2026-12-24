package initcmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func hookCommands(t *testing.T, dir string) []string {
	return eventCommands(t, dir, "PreToolUse")
}

func eventCommands(t *testing.T, dir, event string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, ".claude", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	var cmds []string
	for _, e := range s.Hooks[event] {
		for _, h := range e.Hooks {
			cmds = append(cmds, h.Command)
		}
	}
	return cmds
}

func TestRun_HookUsesGivenPathQuotedAndIsReplacedOnRerun(t *testing.T) {
	dir := t.TempDir()
	if _, err := Run(dir, `C:\Program Files\sv\sv.exe`); err != nil {
		t.Fatal(err)
	}
	if got := hookCommands(t, dir); len(got) != 1 || got[0] != `"C:\Program Files\sv\sv.exe" hook-check` {
		t.Fatalf("expected one quoted hook command, got %v", got)
	}

	// A second run (e.g. after moving the binary, or fixing an old bare "sv.exe")
	// must replace the entry, not keep a stale one and not duplicate it.
	if _, err := Run(dir, `D:\tools\sv.exe`); err != nil {
		t.Fatal(err)
	}
	if got := hookCommands(t, dir); len(got) != 1 || got[0] != `D:\tools\sv.exe hook-check` {
		t.Fatalf("expected the hook to be replaced, got %v", got)
	}
}

// The Stop hook is added once, replaced on rerun, and leaves other tools' Stop
// hooks alone.
func TestRun_StopHookSummaryKeepsOtherStopHooks(t *testing.T) {
	dir := t.TempDir()
	settings := filepath.Join(dir, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	other := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"notify-done"}]}]}}`
	if err := os.WriteFile(settings, []byte(other), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, bin := range []string{"sv", `D:\tools\sv.exe`} {
		if _, err := Run(dir, bin); err != nil {
			t.Fatal(err)
		}
	}
	got := eventCommands(t, dir, "Stop")
	want := []string{"notify-done", `D:\tools\sv.exe summary --since-last --hook`}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("Stop hooks = %v, want %v", got, want)
	}
}

func TestRun_SnippetsCarryParameterizeGuidance(t *testing.T) {
	dir := t.TempDir()
	if _, err := Run(dir, "sv"); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"CLAUDE.md", filepath.Join(".cursor", "rules", "scriptvault.mdc")} {
		b, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), "SV_ARG_<name>") || !strings.Contains(string(b), "near-copy") {
			t.Fatalf("%s lacks parameterize guidance:\n%s", f, b)
		}
	}
}
