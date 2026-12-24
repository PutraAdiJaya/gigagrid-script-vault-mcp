package initcmd

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const claudeMarkerStart = "<!-- scriptvault:start -->"
const claudeMarkerEnd = "<!-- scriptvault:end -->"

const claudeSnippet = claudeMarkerStart + "\n## ScriptVault MCP\n" +
	"- Before writing a shell script or repeating a command, call `sv_search`.\n" +
	"- Run saved scripts via `sv_run`; run one-off CLI commands via `sv_exec`.\n" +
	"- If a script succeeds and will be reused, save it via `sv_save` with 3-5 search aliases.\n" +
	"- Parameterize by default: every value that can differ between uses (path, name, URL, count, flag) goes in `params` with a `default`; read it as `$SV_ARG_<name>` (PowerShell: `$env:SV_ARG_<name>`; python/node: the env var).\n" +
	"- Never save a near-copy with different literals. If `sv_search` or `sv_save` reports a similar script, call `sv_run` with other `args`, or `sv_save` with `overwrite=true` to add params.\n" +
	"- Write `description` as what the script does and when to use it, and give each param a `description`.\n" +
	claudeMarkerEnd

const cursorRuleContent = "---\n" +
	"description: Use ScriptVault MCP before writing or running shell commands\n" +
	"alwaysApply: true\n" +
	"---\n" +
	"# ScriptVault MCP Rules\n" +
	"- Before writing a script for a recurring task, call `sv_search` first.\n" +
	"- Run matching scripts with `sv_run(name, args)`; inspect code only if needed via `sv_get`.\n" +
	"- Run one-off commands through `sv_exec` so output truncation, risk checks, and redaction apply.\n" +
	"- Save proven reusable scripts via `sv_save` with clear `aliases` and typed `params`.\n" +
	"- Parameterize by default: values that can differ between uses (path, name, URL, count, flag) go in `params` with a `default`, read as `$SV_ARG_<name>`.\n" +
	"- Never save a near-copy with different literals; if a similar script exists, call `sv_run` with other `args` or `sv_save` with `overwrite=true` to add params.\n" +
	"- Write `description` as what the script does and when to use it, and describe each param.\n"

type Report struct {
	Changed []string
	Backed  []string
}

func Run(projectDir string, svBin string) (*Report, error) {
	if svBin == "" {
		svBin = "sv"
	}
	rep := &Report{}

	// 1. Safely merge .claude/settings.json with PreToolUse Bash hook
	claudeDir := filepath.Join(projectDir, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		return nil, err
	}
	settingsPath := filepath.Join(claudeDir, "settings.json")
	if err := mergeClaudeSettings(settingsPath, svBin, rep); err != nil {
		return nil, err
	}

	// 2. Safely append/update CLAUDE.md
	claudeMD := filepath.Join(projectDir, "CLAUDE.md")
	if err := mergeMarkedFile(claudeMD, claudeSnippet, rep); err != nil {
		return nil, err
	}

	// 3. Create .cursor/rules/scriptvault.mdc
	cursorRulesDir := filepath.Join(projectDir, ".cursor", "rules")
	if err := os.MkdirAll(cursorRulesDir, 0o755); err != nil {
		return nil, err
	}
	rulePath := filepath.Join(cursorRulesDir, "scriptvault.mdc")
	if err := os.WriteFile(rulePath, []byte(cursorRuleContent), 0o644); err != nil {
		return nil, err
	}
	rep.Changed = append(rep.Changed, rulePath)

	// 4. Ensure .scriptvault/ is in .gitignore if projectDir is a git repo
	if _, err := os.Stat(filepath.Join(projectDir, ".git")); err == nil {
		giPath := filepath.Join(projectDir, ".gitignore")
		if err := ensureGitignoreEntry(giPath, ".scriptvault/", rep); err != nil {
			return nil, err
		}
	}

	return rep, nil
}

func mergeClaudeSettings(path, svBin string, rep *Report) error {
	data := map[string]any{}
	if raw, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		bak := path + ".bak"
		_ = os.WriteFile(bak, raw, 0o644)
		rep.Backed = append(rep.Backed, bak)
		if err := json.Unmarshal(raw, &data); err != nil {
			return fmt.Errorf("parse existing %s: %w", path, err)
		}
	}

	hooksMap, _ := data["hooks"].(map[string]any)
	if hooksMap == nil {
		hooksMap = map[string]any{}
	}
	bin := quoteIfSpaced(svBin)
	setHook(hooksMap, "PreToolUse", "hook-check", map[string]any{
		"matcher": "Bash",
		"hooks": []map[string]any{
			{"type": "command", "command": bin + " hook-check"},
		},
	})
	// Stop: a one-line run summary at the end of each turn. Its systemMessage is
	// shown to the user, not added to the model's context, so it costs no tokens.
	setHook(hooksMap, "Stop", "summary --since-last", map[string]any{
		"hooks": []map[string]any{
			{"type": "command", "command": bin + " summary --since-last --hook"},
		},
	})
	data["hooks"] = hooksMap

	out, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, append(out, '\n'), 0o644); err != nil {
		return err
	}
	rep.Changed = append(rep.Changed, path)
	return nil
}

// setHook drops any earlier ScriptVault entry for event (found by marker; it may
// point at a bare, non-PATH name) and appends entry, which uses the current
// binary. Other tools' hooks are kept.
func setHook(hooksMap map[string]any, event, marker string, entry map[string]any) {
	list, _ := hooksMap[event].([]any)
	kept := make([]any, 0, len(list)+1)
	for _, item := range list {
		if m, ok := item.(map[string]any); ok {
			if b, _ := json.Marshal(m); strings.Contains(string(b), marker) {
				continue
			}
		}
		kept = append(kept, item)
	}
	hooksMap[event] = append(kept, entry)
}

func quoteIfSpaced(p string) string {
	if strings.ContainsAny(p, " \t") && !strings.HasPrefix(p, `"`) {
		return `"` + p + `"`
	}
	return p
}

func mergeMarkedFile(path, snippet string, rep *Report) error {
	existing := ""
	if raw, err := os.ReadFile(path); err == nil {
		existing = string(raw)
		bak := path + ".bak"
		_ = os.WriteFile(bak, raw, 0o644)
		rep.Backed = append(rep.Backed, bak)
	}
	var updated string
	if sIdx := strings.Index(existing, claudeMarkerStart); sIdx >= 0 {
		if eIdx := strings.Index(existing[sIdx:], claudeMarkerEnd); eIdx >= 0 {
			end := sIdx + eIdx + len(claudeMarkerEnd)
			updated = existing[:sIdx] + snippet + existing[end:]
		} else {
			updated = existing + "\n\n" + snippet + "\n"
		}
	} else if strings.TrimSpace(existing) == "" {
		updated = snippet + "\n"
	} else {
		updated = strings.TrimRight(existing, "\n") + "\n\n" + snippet + "\n"
	}
	if err := os.WriteFile(path, []byte(updated), 0o644); err != nil {
		return err
	}
	rep.Changed = append(rep.Changed, path)
	return nil
}

func ensureGitignoreEntry(path, entry string, rep *Report) error {
	existing := ""
	if raw, err := os.ReadFile(path); err == nil {
		existing = string(raw)
	}
	for _, line := range strings.Split(existing, "\n") {
		if strings.TrimSpace(line) == entry {
			return nil
		}
	}
	updated := strings.TrimRight(existing, "\n")
	if updated != "" {
		updated += "\n"
	}
	updated += entry + "\n"
	if err := os.WriteFile(path, []byte(updated), 0o644); err != nil {
		return err
	}
	rep.Changed = append(rep.Changed, path)
	return nil
}
