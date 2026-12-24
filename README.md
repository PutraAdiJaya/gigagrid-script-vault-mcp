# ScriptVault MCP (`sv`) — User Guide

**Language:** **English** · [Bahasa Indonesia](README.id.md) · [繁體中文](README.zh-TW.md)

ScriptVault MCP (`sv`) is a single-binary MCP server (stdio) that stores your tested scripts and CLI commands so AI assistants (Cursor, Claude Code, Claude Desktop) can **search and run them by name + typed arguments** instead of rewriting scripts from scratch every session.

Key benefits:
- **Save tokens**: reuse tested scripts with short tool calls and cap verbose command logs automatically.
- **Safer execution**: content-hash approval, risk classification (`low`/`medium`/`high`), path restrictions (`allowed_roots`), and automatic secret redaction.
- **Portable & plain-text**: every script is stored as a readable Markdown file (`~/.scriptvault/scripts/*.md`) with version history.

---

## 1. Installation

### Option A — Use a prebuilt binary
Download the `sv` (macOS/Linux) or `sv.exe` (Windows) binary from the [Releases page](https://github.com/PutraAdiJaya/gigagrid-script-vault-mcp/releases) and place it in a folder on your `PATH` (or note its full path for MCP client config).

### Option B — Build from source
Requires **Go 1.26+** (the version in `go.mod`). No C compiler is needed (`CGO_ENABLED=0`).

**Windows (PowerShell):**
```powershell
$env:CGO_ENABLED='0'
go build -ldflags="-s -w" -o sv.exe ./cmd/sv
```

**macOS / Linux:**
```bash
CGO_ENABLED=0 go build -ldflags="-s -w" -o sv ./cmd/sv
```

Verify your installation:
```bash
sv --version
sv doctor
```

---

## 2. Connect to Your AI Client

Use an **absolute path** to the binary in every client config; clients rarely share your shell `PATH`.

### Cursor
Add to `.cursor/mcp.json` (per project) or your global Cursor MCP settings:

```json
{
  "mcpServers": {
    "scriptvault": {
      "command": "D:\\path\\to\\sv.exe",
      "args": ["serve"]
    }
  }
}
```

### Claude Desktop
Add the same `mcpServers` block to `claude_desktop_config.json`:

| Install | Config file |
| --- | --- |
| Windows (installer) | `%APPDATA%\Claude\claude_desktop_config.json` |
| Windows (Microsoft Store) | `%LOCALAPPDATA%\Packages\Claude_*\LocalCache\Roaming\Claude\claude_desktop_config.json` |
| macOS | `~/Library/Application Support/Claude/claude_desktop_config.json` |

Fully quit and reopen the app afterwards. Claude Desktop has no `CLAUDE.md` or hooks, so it relies on the server `instructions` and the tool descriptions, which already tell the model to search first and to parameterize.

### Claude Code
```bash
claude mcp add --scope user scriptvault -- /path/to/sv serve
```
`--scope user` makes the server available in every project. Omit it to register it for the current project only.

### Using several clients at once
All clients that run `sv serve` share the same `SV_HOME` (default `~/.scriptvault`): scripts, versions, the search index and approvals. A script saved from Claude Code is found from Claude Desktop or Cursor, and approving it once approves it everywhere. Each client starts its own `sv serve` process; concurrent writes are protected by file locks and SQLite WAL.

Things that differ per client:
- **`allowed_roots`**: the default is `~/projects`, `~/work` and the directory the server was started in. A GUI client starts the server from another directory, so list your project folders in `config.toml` if you see `path_not_allowed`.
- **Approvals**: clients without MCP elicitation get `confirmation_required` and approve in a terminal with `sv pending` / `sv approve <id>`.

### Initialize Project Rules & Hooks (Recommended)
Inside any project directory, run:
```bash
sv init
```
This configures:
- `.cursor/rules/scriptvault.mdc` — instructs Cursor to search/use ScriptVault before writing shell scripts.
- `CLAUDE.md` — appends ScriptVault usage instructions (safely marked).
- `.claude/settings.json` — installs the `PreToolUse` Bash hook (`sv hook-check`), using the absolute path of the running binary. Running `sv init` again replaces an older entry instead of adding a second one.
- `.claude/settings.json` — also installs a `Stop` hook (`sv summary --since-last --hook`) that shows one line at the end of each turn, for example `ScriptVault: 5 runs (3 script, 2 exec) · 1 on warm PowerShell · ~80 tokens saved (est.)`. It is a `systemMessage`: shown to you, not added to the model's context, so it costs no tokens. It prints nothing when there were no runs. Runs are counted per vault, not per chat: with several chats on one `SV_HOME`, the first turn to end reports the runs of all of them. The token figure is an estimate (code size at ~4 bytes per token, minus 60 tokens of call overhead per run).
- `.gitignore` — adds `.scriptvault/` if inside a git repository.

Existing files are backed up automatically to `.bak`.

> **The hook blocks every Bash tool call in that project.** `sv hook-check` always exits with code 2 and points the model to `sv_exec`, `sv_run` and `sv_search`. To allow plain Bash again, delete the `hooks` block from `.claude/settings.json`.

---

## 3. How to Use ScriptVault

### Typical AI Workflow
1. **Search first (`sv_search`)**: the AI looks for an existing script matching the task.
2. **Run by name (`sv_run`)**: executes the script with validated typed arguments; returns concise output (or a `##SV_SUMMARY##` block if your script prints one).
3. **One-off commands (`sv_exec`)**: runs ad-hoc commands safely with output capping, risk checks, and redaction. After 3 successful runs of the same command, ScriptVault suggests saving it.
4. **Save reusable scripts (`sv_save`)**: saves a proven script with tags, aliases, typed parameters, and version tracking.
5. **Read full logs when needed (`sv_output`)**: if output was truncated (or run with `async: true`), paginate through `stdout`, `stderr`, or combined logs using `run_id`.

### Parameterize, don't copy
Prefer one script with `params` over several copies that differ in a path, a number or a URL. Declare each value that can vary as a typed param (with a `default`) and read it from the environment as `SV_ARG_<name>`:

```bash
# saved once as "copy-file" with params src (string), dest (string), count (number, default 1)
cp "$SV_ARG_src" "$SV_ARG_dest" && echo "copied $SV_ARG_count files"
```

Later the model only calls `sv_run` with `{"name":"copy-file","args":{"src":"a.txt","dest":"b/"}}`. Because arguments never change the script's content hash, new values do not ask for a new approval.

`sv_save` helps keep the library tidy:
- **Near-duplicate check**: if the code is identical to an existing script except for literal values (URLs, quoted strings, paths, numbers), nothing is saved and the response names the existing script (`near_duplicate: true`). Run it with other `args`, or save with `overwrite: true` to add params. Set `allow_similar: true` to keep both anyway. Very short snippets are never compared.
- **Param hint**: a script with no `params` but with hardcoded URLs, paths or numbers gets a warning.
- **Description hint**: the `description` is returned with every `sv_search` hit, so a description over 120 characters gets a warning. Aim for one sentence: what it does and when to use it. Param descriptions are only read through `sv_get`, so they cost nothing during search.

`sv_exec` also reports `similar` when a one-off command matches a saved script apart from its literals.

### MCP Tools Reference

| Tool | Purpose |
| --- | --- |
| `sv_search` | Search saved scripts by query and optional tags |
| `sv_run` | Run a saved script by name with typed `args`, `dry_run`, `timeout_sec`, or `async` |
| `sv_exec` | Run a one-off CLI command through the safe runner |
| `sv_get` | Inspect a script's `meta`, `params`, `code`, or `all` (optionally a specific `version`) |
| `sv_save` | Save a new script or overwrite as the next version (`overwrite: true`); warns about unparameterized literals and long descriptions, and skips near-duplicates unless `allow_similar: true` |
| `sv_manage` | Lifecycle actions: `delete`, `deprecate`, `activate`, `rollback`, `export` |
| `sv_output` | Read paginated output and status of a run by `run_id` |

### Summary Marker Tip
If a script produces verbose logs, wrap the final summary between `##SV_SUMMARY##` markers in stdout. `sv_run` will return only the summary to the AI while keeping the full log on disk for `sv_output`:

```bash
echo "##SV_SUMMARY##"
echo "backup ok: 5 files archived"
echo "##SV_SUMMARY##"
```

---

## 4. CLI Reference

You can manage and run scripts directly from your terminal (terminal commands are human-initiated and bypass MCP confirmation prompts):

| Command | Purpose |
| --- | --- |
| `sv serve` | Start the MCP server over stdio |
| `sv init [--dir <path>]` | Set up Cursor rules, `CLAUDE.md`, and Claude Code hook |
| `sv list` | List all saved scripts |
| `sv show <name> [--version n]` | View a script's metadata and code |
| `sv save <name> -d <desc> [-f file] [-r runtime] [--overwrite]` | Save a script from a file or stdin |
| `sv run <name> [--arg k=v] [--dry-run] [--timeout s]` | Run a saved script from the terminal |
| `sv trust <name>` | Trust a script and approve its current content hash |
| `sv pending` | List pending MCP approval requests |
| `sv approve <id>` / `sv deny <id>` | Approve or deny a pending MCP request |
| `sv runs [-n limit]` | View recent execution history |
| `sv diff <name> <v1> <v2>` | Compare two saved versions of a script |
| `sv secret set\|list\|delete [name]` | Manage secrets stored in your OS keychain |
| `sv stats` | Show usage statistics and estimated token savings |
| `sv summary [--since-last] [--hook]` | One-line run summary; `--since-last` reports only runs no earlier summary reported; `--hook` prints it as a Claude Code `systemMessage` |
| `sv reindex` | Rebuild `index.db` from `scripts/*.md` |
| `sv doctor` | Check runtimes, `SV_HOME`, config, and tool token budget |

---

## 5. Approvals & Security Model

- **Content-hash approval**: `approvals.json` records the approved SHA-256 hash of each script. Whenever a script is new, overwritten, rolled back, or edited manually, MCP execution requires confirmation first.
- **High-risk actions**: destructive commands (e.g., `rm -rf`, `DROP TABLE`, `git push --force`, `kubectl delete`) and `delete` actions **always** require confirmation on every run.
- **When your client does not support MCP elicitation**:
  - In `"cli"` mode (default), the tool returns `confirmation_required` with a `pending_id`. Run `sv pending`, then `sv approve <id>` (or `sv deny <id>`) in your terminal, and let the AI retry.
  - In `"deny"` mode, the action is rejected immediately.
- **Path & environment isolation**:
  - `cwd`, `path` parameters, and `export` destinations must be inside `allowed_roots`.
  - Arguments are passed via `SV_ARG_<name>` environment variables (never interpolated into shell strings) and validated by type/pattern.
  - Child processes receive a minimal environment allowlist plus declared secrets only.
- **Secrets**:
  - Store secrets with `sv secret set MY_API_KEY` (saved in Windows Credential Manager / macOS Keychain / Linux Secret Service — never in script files).
  - Declare required secret names in the script's `secrets` list.
  - Secret values and common credential patterns (Bearer tokens, GitHub/AWS/OpenAI/Slack keys, PEM keys, `password=...`) are automatically masked (`***`) in tool output and run logs.

> **Important note:** ScriptVault is defense-in-depth, not a kernel sandbox. Scripts run with your user account's permissions and network access. Always review `high`-risk commands before approving.

---

## 6. Configuration & Data Folder

By default, ScriptVault stores data in `~/.scriptvault` (override with the `SV_HOME` environment variable):

| Path | Contents |
| --- | --- |
| `scripts/<name>.md` | Active scripts (source of truth) |
| `versions/<name>/<n>.md` | Saved version snapshots |
| `index.db` | SQLite FTS5 search index + run history (cache; rebuild anytime with `sv reindex`) |
| `runs/<run_id>.log` (+ `.stdout`, `.stderr`) | Redacted run logs |
| `approvals.json` | Approved script content hashes |
| `pending/<id>.json` | CLI approval queue |
| `secrets.json` | Secret **names** only (values live in the OS keychain) |
| `config.toml` | Optional user configuration |

### Example `config.toml`

Create `~/.scriptvault/config.toml` only when you want to customize defaults:

```toml
allowed_roots = ['~/projects', '~/work', 'D:/MyProjects']
default_timeout_sec = 60
max_timeout_sec = 3600
max_output_chars = 2000
max_args_bytes = 65536
max_code_bytes = 262144
confidence_threshold = 0.8
suggest_save_after_runs = 3
log_retention_days = 14
extra_high_risk_patterns = []
warm_powershell = false   # Windows: keep one PowerShell process warm (experimental, see below)

[policy]
no_elicitation_fallback = "cli"   # "cli" | "deny"
confirm_new_or_changed = true

[runtimes]
powershell = ""   # empty = auto-detect
bash = ""
sh = ""
cmd = ""
python = ""
node = ""
```

### Faster PowerShell on Windows (experimental)

Each `sv_run` / `sv_exec` normally starts a new process. On Windows that is the slow part: a new `pwsh` takes 1–2 seconds to start, while the MCP round trip itself is about 0.1 s (`sv_search`). With `warm_powershell = true` (or the environment variable `SV_WARM_POWERSHELL=1`), `sv serve` keeps one PowerShell process running and gives every `powershell` run a fresh runspace inside it.

- Each run still starts clean: variables, functions, the current directory and `$env:` changes do not carry over to the next run.
- Exit codes, output and `SV_ARG_*` / secrets behave as in a cold run. Output is plain text, without the ANSI colour codes a cold `pwsh` adds.
- A timeout kills the worker and everything it started; a new worker starts in the background. Runs that arrive while the worker is busy, starting or broken use the normal cold spawn.
- Assemblies loaded with `Add-Type` stay loaded in the worker until `sv serve` exits.
- Other runtimes (`cmd`, `bash`, `python`, `node`) and other platforms are unchanged.

**Evidence** (`docs/evidence/latency-warm-powershell.json`, reproduce with `pwsh -File bench/latency/warm-vs-cold.ps1`): median `sv_exec` round trip over MCP, 7 runs per case, both servers side by side on the same Windows 11 machine:

| Command | Cold | Warm | Faster |
| --- | ---: | ---: | ---: |
| `Write-Output ok` | 5,198 ms | 710 ms | 7.3× |
| `Get-ChildItem \| Select-Object -First 5` | 6,754 ms | 1,101 ms | 6.1× |
| `git status --short` | 8,420 ms | 4,153 ms | 2.0× |
| output + `Write-Error` | 7,527 ms | 3,672 ms | 2.0× |

The machine's CPU was at 100% during this run, so the absolute times are high; the ratio is the point. Commands that start their own programs (such as `git`) gain less, because those programs still start fresh.

**Compared with a terminal shell** (`docs/evidence/latency-terminal-vs-mcp.json`, reproduce with `pwsh -File bench/latency/terminal-vs-mcp.ps1`): the same commands typed into an already-open `pwsh` (what a terminal panel tab does) against `sv_exec`, sv 0.3.0, median of 7:

| Command | Terminal shell | `sv_exec` cold | `sv_exec` warm |
| --- | ---: | ---: | ---: |
| `Write-Output ok` | 0.4 ms | 41,744 ms | 5,665 ms |
| `Get-ChildItem \| Select-Object -First 5` | 18 ms | 18,475 ms | 2,561 ms |
| `git status --short` | 1,535 ms | 9,776 ms | 1,432 ms |
| output + `Write-Error` | 47 ms | 3,155 ms | 995 ms |

- Warm is 3–7× faster than cold in every row.
- For commands that start another program (`git`, `go`, `npm`), warm is on par with the terminal: both wait for that program to start.
- For short pure-PowerShell commands the terminal is still much faster; warm keeps some overhead per run (a new runspace, a temp script file that antivirus scans, the run log).
- The CPU was at about 99% and its load changed during the run, so compare within a row. Agent-side costs are not counted: a terminal panel needs a call to run and another to read, and returns the full output; `sv_exec` is one call with capped, redacted output.

---

## 7. Token Savings Overview

Measured with `tiktoken-go` (`cl100k_base`) against the live MCP server over stdio. Reproduce with `go run ./bench -sv ./sv -out docs/evidence/benchmark-cache.json` (on Windows, put Git Bash's `bash` first on `PATH`). Evidence files:
- `docs/evidence/benchmark-cache.json`: current build (679-token tool definitions), includes the cache vs non-cache scenario.
- `docs/evidence/benchmark.json` and the chart below: the 0.1.0 run (630-token tool definitions).

![Token savings benchmark chart (0.1.0)](docs/evidence/token-savings-chart.png)

> The chart (and `benchmark.json`) leaves out the one-time cost of writing the script with `sv_save`, which is why it shows break-even at run 1. The table below includes that cost and is the stricter view.

**Fixed cost per session**: 679 tokens of tool definitions (budget 1,500) plus about 84 tokens of server instructions, plus roughly 200 tokens for the `CLAUDE.md` block in projects where you ran `sv init`.

**Script reuse, cache vs no cache** (57-line script, tool definitions counted once per session):

| Runs of the same script | Without ScriptVault | With ScriptVault | Saved |
| ---: | ---: | ---: | ---: |
| 1 | 870 | 1,651 | −90% |
| 2 | 1,740 | 1,846 | −6% |
| 3 | 2,610 | 2,041 | 22% |
| 5 | 4,350 | 2,431 | 44% |
| 10 | 8,700 | 3,406 | 61% |
| 20 | 17,400 | 5,356 | 69% |

The first use costs more (the script is written once, plus the tool definitions); each reuse is about **195 tokens** (`sv_search` + `sv_run`) against 870 for rewriting and re-running the script. Break-even is around the third run.

**Verbose output capping** (`sv_exec`):
- 50 KB build log: 16,592 → 1,444 tokens (91.3% saved).
- 200 KB build log: 66,334 → 1,448 tokens (97.8% saved).
- Full logs stay on disk and can be paged with `sv_output`.

**Read these numbers with care**
- They come from synthetic scenarios with one script, not from real sessions. Check your own usage with `sv stats` (its "estimated tokens saved" is a formula, not a measurement).
- If your client bills the tool definitions on every request instead of caching them, the saving shrinks and can turn negative for short sessions (see the `with_sv_overhead_*` fields in `benchmark.json`).
- Short scripts and commands you run once do not pay back the fixed cost.
- Some clients already truncate long shell output themselves, so the output-capping gain can be smaller than shown.
- Process start-up on Windows can take seconds when antivirus scans an unsigned binary; excluding the `sv.exe` folder helps.

---

## 8. Troubleshooting

- **`path_not_allowed` error**: add your workspace directory to `allowed_roots` in `~/.scriptvault/config.toml`.
- **`bash`/`sh` on Windows**: when `[runtimes]` is empty, `sv` auto-detects Git for Windows (`Program Files\Git`) and never uses `System32\bash.exe` (the WSL launcher). If Git is installed elsewhere, set the path explicitly (see below).
- **`runtime_missing` or wrong runtime picked on Windows**: set the explicit executable path under `[runtimes]` in `config.toml` (for example, `bash = "C:/Program Files/Git/bin/bash.exe"` or `python = "C:/Python312/python.exe"`), then run `sv doctor` to verify.
- **Search results out of sync after editing `.md` files manually**: run `sv reindex` to rebuild `index.db`.
- **Slow first startup on Windows**: Windows Defender may scan unsigned Go binaries on first run; excluding your `sv.exe` folder in Windows Security improves startup time.

---

## 9. License

MIT — see [LICENSE](LICENSE). Copyright (c) 2026 Putra Adi Jaya.
