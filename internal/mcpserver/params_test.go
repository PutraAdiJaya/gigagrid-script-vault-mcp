package mcpserver_test

import (
	"strings"
	"testing"
)

const (
	copyOne = `cp "/data/one.txt" "/backup/one.txt" && echo copied 10 files`
	copyTwo = `cp "/data/two.txt" "/backup/two.txt" && echo copied 20 files`
)

func TestParams_NearDuplicateIsNotSavedAndSuggestsRun(t *testing.T) {
	e := newTestEnv(t, "cli", nil, nil)
	out, isErr := e.call("sv_save", map[string]any{
		"name": "copy-one", "description": "copy a file to backup", "code": copyOne, "runtime": "sh",
	})
	if isErr || out["version"].(float64) != 1 {
		t.Fatalf("first save should succeed, got %v", out)
	}

	out, isErr = e.call("sv_save", map[string]any{
		"name": "copy-two", "description": "copy another file", "code": copyTwo, "runtime": "sh",
	})
	if isErr {
		t.Fatalf("near-duplicate is advice, not an error: %v", out)
	}
	if out["saved"] != false || out["near_duplicate"] != true || out["similar"] != "copy-one" {
		t.Fatalf("expected near-duplicate pointing at copy-one, got %v", out)
	}
	if got, err := e.app.Store.Get("copy-two", 0); err == nil && got != nil {
		t.Fatalf("copy-two must not have been written")
	}
}

func TestParams_AllowSimilarKeepsBoth(t *testing.T) {
	e := newTestEnv(t, "cli", nil, nil)
	e.call("sv_save", map[string]any{"name": "copy-one", "description": "d", "code": copyOne, "runtime": "sh"})
	out, isErr := e.call("sv_save", map[string]any{
		"name": "copy-two", "description": "d", "code": copyTwo, "runtime": "sh", "allow_similar": true,
	})
	if isErr || out["name"] != "copy-two" || out["version"].(float64) != 1 {
		t.Fatalf("allow_similar should save a separate script, got %v", out)
	}
}

func TestParams_OverwriteWithParamsReplacesLiterals(t *testing.T) {
	e := newTestEnv(t, "cli", nil, nil)
	e.call("sv_save", map[string]any{"name": "copy-file", "description": "d", "code": copyOne, "runtime": "sh"})
	out, isErr := e.call("sv_save", map[string]any{
		"name": "copy-file", "description": "copy SRC to DEST and report how many files", "runtime": "sh", "overwrite": true,
		"code": `cp "$SV_ARG_src" "$SV_ARG_dest" && echo copied "$SV_ARG_count" files`,
		"params": []map[string]any{
			{"name": "src", "type": "string", "required": true},
			{"name": "dest", "type": "string", "required": true},
			{"name": "count", "type": "number", "default": 1},
		},
	})
	if isErr || out["version"].(float64) != 2 {
		t.Fatalf("overwrite with params should create v2, got %v", out)
	}
	if w, _ := out["warnings"].([]any); len(w) != 0 {
		t.Fatalf("parameterized script should not warn, got %v", w)
	}
}

func TestParams_WarnsWhenLiteralsHaveNoParams(t *testing.T) {
	e := newTestEnv(t, "cli", nil, nil)
	out, isErr := e.call("sv_save", map[string]any{
		"name": "fetch-status", "description": "check a service", "runtime": "sh",
		"code": `curl -fsS https://example.com/health --max-time 30`,
	})
	if isErr {
		t.Fatalf("save failed: %v", out)
	}
	w, _ := out["warnings"].([]any)
	found := false
	for _, x := range w {
		if s, _ := x.(string); strings.Contains(s, "no params declared") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a no-params warning, got %v", out["warnings"])
	}
}

func TestParams_WarnsOnLongDescription(t *testing.T) {
	e := newTestEnv(t, "cli", nil, nil)
	long := strings.Repeat("describes everything in far too much detail ", 4) // > 120 chars, < 200
	out, isErr := e.call("sv_save", map[string]any{
		"name": "wordy", "description": long, "code": "echo ok", "runtime": "sh",
	})
	if isErr {
		t.Fatalf("a long description is advice, not an error: %v", out)
	}
	found := false
	for _, x := range out["warnings"].([]any) {
		if s, _ := x.(string); strings.Contains(s, "sv_search hit") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a description-length warning, got %v", out["warnings"])
	}

	out, _ = e.call("sv_save", map[string]any{
		"name": "terse", "description": "Copy a file to backup; use for the daily archive.", "code": "echo ok", "runtime": "sh",
	})
	if w, _ := out["warnings"].([]any); len(w) != 0 {
		t.Fatalf("a short description must not warn, got %v", w)
	}
}

func TestParams_ExecSuggestsSavedScript(t *testing.T) {
	e := newTestEnv(t, "cli", acceptElicit, nil)
	e.call("sv_save", map[string]any{"name": "copy-one", "description": "d", "code": copyOne, "runtime": "sh"})

	// Same code as copy-one with different literals. The cp itself fails (the paths
	// do not exist), which is fine: the similarity hint does not depend on success.
	out, isErr := e.call("sv_exec", map[string]any{
		"command": `cp "/data/zzz.txt" "/backup/zzz.txt" && echo copied 99 files`, "runtime": "sh",
	})
	if isErr {
		t.Fatalf("sv_exec returned a tool error: %v", out)
	}
	if out["similar"] != "copy-one" {
		t.Fatalf("expected similar=copy-one for a command with the same code, got %v", out["similar"])
	}
}

func TestParams_ShortCommandsAreNeverNearDuplicates(t *testing.T) {
	e := newTestEnv(t, "cli", nil, nil)
	e.call("sv_save", map[string]any{"name": "echo-a", "description": "d", "code": "echo 1", "runtime": "sh"})
	out, isErr := e.call("sv_save", map[string]any{"name": "echo-b", "description": "d", "code": "echo 2", "runtime": "sh"})
	if isErr || out["name"] != "echo-b" || out["version"].(float64) != 1 {
		t.Fatalf("short scripts must save independently, got %v", out)
	}
}
