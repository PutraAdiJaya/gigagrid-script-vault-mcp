# Changelog

All notable changes to **ScriptVault MCP** (`sv`) are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.4.0] - 2026-12-24

### Added
- `sv summary [--since-last] [--hook]`: one-line run summary (runs, script/exec, warm PowerShell, failed, estimated tokens saved). `sv init` installs it as a Claude Code `Stop` hook; the line is a `systemMessage`, shown to the user and not added to the model's context.
- `sv_search` returns `more: true` when matches were cut off by `limit` (one extra row fetched; no count query). `total` is the number of results returned.
- The `runs` table records whether a run used the warm PowerShell worker (`warm`).

### Fixed
- Saving a param without `type` failed with `invalid param type ""`; it now defaults to `string`.
- `sv_manage rollback` reused an existing version number; it now writes a new version.
- A save could reuse a version number when snapshots above the active version already existed.
- Two processes upserting the same script in the opposite order could leave the older version in the index.
- Atomic file writes retry the rename when Windows briefly denies it (another process holding the file).

## [0.3.1] - 2026-12-23

Documentation and benchmark only; the binaries are built from the same code as 0.3.0.

### Added
- Benchmark `bench/latency/terminal-vs-mcp.ps1`: the same PowerShell commands in an already-open terminal shell, through `sv_exec` cold, and through `sv_exec` with the warm worker. Results in `docs/evidence/latency-terminal-vs-mcp.json`.
- README (English, Bahasa Indonesia, 繁體中文): "Compared with a terminal shell" table. Warm is 3–7× faster than cold in every case and on par with the terminal for commands that start another program (`git status --short`: terminal 1,535 ms, warm 1,432 ms); for short pure-PowerShell commands the terminal is still much faster.

## [0.3.0] - 2026-12-22

### Added
- **Warm PowerShell worker (Windows, experimental, off by default).** With `warm_powershell = true` in `config.toml` or `SV_WARM_POWERSHELL=1`, `sv serve` keeps one PowerShell process running and executes each `powershell` run in a fresh runspace inside it, so runs skip the 1–2 s process start. Measured over MCP on the same machine: `Write-Output ok` 5,198 → 710 ms (7.3×), `Get-ChildItem | Select-Object -First 5` 6,754 → 1,101 ms (6.1×), `git status --short` 8,420 → 4,153 ms (2.0×). Evidence in `docs/evidence/latency-warm-powershell.json`; reproduce with `bench/latency/warm-vs-cold.ps1`.
  - Runs stay isolated: variables, functions, the current directory and `$env:` changes are reset after each run.
  - Exit codes follow `pwsh -Command` (`exit N`, terminating errors, `$?` of the last statement). Requests travel on a private pipe, so child processes still get an empty stdin.
  - A timeout kills the worker's whole process tree and a replacement starts in the background. Runs that find the worker busy, starting or broken fall back to the normal cold spawn.
- Tests: `TestWarmMatchesCold` (17 snippets compared with the cold path), `TestWarmAllowsUsingStatement`, `TestWarmUsesWorkerAndIsolatesRuns`, `TestWarmTimeoutRecovers`.
- Latency benchmark `bench/latency/warm-vs-cold.ps1` (MCP JSON-RPC client in PowerShell; cold and warm servers side by side).

### Notes
- With the warm worker, output is plain text; a cold `pwsh` adds ANSI colour codes.
- With the warm worker, code that starts with `using namespace` works. On the cold path it still fails, because the UTF-8 console setup is put in front of the code.
- Assemblies loaded with `Add-Type` stay in the warm worker until `sv serve` exits.

## [0.2.1] - 2026-12-19

### Fixed
- `sv doctor` now resolves runtimes with the same logic as `sv_run` / `sv_exec`. Before, it used a plain `PATH` lookup, so on Windows it listed the WSL launcher (`System32\bash.exe`) as `bash`, reported `sh` as missing even with Git for Windows installed, and showed the Microsoft Store `python3` stub as OK. It now shows Git Bash, honours `[runtimes]` in `config.toml`, and warns about Store stubs.

## [0.2.0] - 2026-12-19

First public release.

### Added
- **Parameterize by default.** `sv_save` and the instructions written by `sv init` now tell the model to put every value that can vary in typed `params` (read as `SV_ARG_<name>`) and to reuse an existing script with different `args` instead of saving a copy.
- **Near-duplicate detection** in `sv_save`: code that is identical to an active script except for literal values (URLs, quoted strings, paths, numbers) is not saved; the response carries `near_duplicate: true` and `similar`. New `allow_similar` flag keeps both; `overwrite` replaces. Snippets under 24 normalized characters are never compared. `sv_exec` reports `similar` and a hint for the same case.
- **Lint hints** on `sv_save`: a script without `params` that embeds URLs, paths or numbers, and a `description` longer than 120 characters (it is returned with every `sv_search` hit).
- **Index migration**: databases created before this release gain a `norm_hash` column in place and are repopulated from `scripts/*.md` on the next start.
- **Git Bash auto-detection on Windows** for the `bash` and `sh` runtimes (`Program Files\Git`, then `PATH`). The WSL launcher in `System32` is never picked implicitly. Git's `usr\bin` is added to the child process `PATH` so `sleep`, `sed`, `grep` and friends resolve.
- Benchmark scenario C, cache vs non-cache (`docs/evidence/benchmark-cache.json`), and a restructured "Token Savings Overview" in the README with break-even and caveats.
- README: client setup for Claude Desktop (including the Microsoft Store location), Claude Code (`--scope user`) and Cursor; sharing one `SV_HOME` across clients; the "Parameterize, don't copy" guide.
- Token-savings evidence: reproducible benchmark (`bench/`, `tiktoken-go` cl100k_base) with results in `docs/evidence/benchmark.json`, screenshots `docs/evidence/token-savings-chart.png` and `docs/evidence/cli-evidence.png`, and a "Token Savings Evidence" section in `README.md`.
- README translations: Bahasa Indonesia (`README.id.md`) and Traditional Chinese (`README.zh-TW.md`), with a language switcher at the top of each README. English stays the default and the reference.
- Release workflow (`.github/workflows/release.yml`): pushing a `v*` tag builds Windows, Linux and macOS (amd64 and arm64) archives with `SHA256SUMS.txt` and publishes them to GitHub Releases, using the matching CHANGELOG section as notes. `sv --version` reports the tag version.
- MIT `LICENSE` file (Copyright (c) 2026 Putra Adi Jaya).

### Changed
- Tool definitions grew from 630 to 679 tokens (budget 1,500); server instructions from 36 to 84 tokens.
- `sv_search` tries exact tokens first and widens to prefix matching only when fewer than `limit` results come back and the best hit is not a confident name match. About 3x faster on a 10,000-script library; partial words still work.
- After a bulk `sv reindex`, FTS5 segments are merged and the WAL is checkpointed so the first queries are not slow.
- `sv init` writes the hook with the absolute path of the running binary (quoted when it contains spaces) and replaces an older `hook-check` entry instead of keeping it.

### Fixed
- CI pinned Go 1.25 while `go.mod` requires 1.26.0; it now reads the version from `go.mod`, and the README states the same requirement.
- `sv reindex` / index rebuild was O(n²): every row ran a full-table-scan `DELETE` on the FTS5 table. A 10,000-script rebuild went from not finishing within 10 minutes to about 18 seconds.
- `sv init` wrote `sv.exe hook-check` without a path, which does not run when the binary is not on `PATH`.
- `sv stats` re-parsed the tiktoken table for every script; the encoder is now loaded once.
- Benchmark scenario B quoted nothing around the log path, so on paths containing spaces it measured an error message instead of the log.

### Known issues
- On Windows, `TestT19` needs a real Python (the Microsoft Store stub does not count) and `TestT24`'s one-second start-up budget depends on the host (antivirus scanning, CPU load). `TestT04` and `TestExtra_AsyncStatusInSvOutputAndDiff` have time budgets that can fail on a heavily loaded machine.

### Notes for the next release
- Code signing for Windows binaries (SmartScreen) and packaging for winget / scoop / Homebrew.

## [0.1.0] - 2026-12-18

First MVP release.

### Added

#### MCP server (stdio)
- Seven MCP tools, combined tool definitions **630 tokens** (budget 1,500, measured with `tiktoken-go`, cl100k_base):
  - `sv_search`: SQLite FTS5 + tags, bm25 ranking normalised to 0..1, `confident` flag.
  - `sv_run`: run a saved script with typed args, `dry_run`, `timeout_sec`, `async`.
  - `sv_exec`: one-off CLI command through the same runner, with `risk`, `suggest_save` (after 3 identical successful runs) and `similar`.
  - `sv_get`: read `meta`, `params`, `code` or `all`, optionally a specific version.
  - `sv_save`: new script or new version, lint, duplicate detection, risk auto-detection.
  - `sv_manage`: `delete` (confirmed), `deprecate`, `activate`, `rollback`, `export`.
  - `sv_output`: paginated run output; also returns `status`, `exit_code`, `duration_ms`, `total_bytes`.
- Structured errors `{code, message, hint}` with `isError: true`; stdout carries only MCP messages, logs go to stderr.
- Server `instructions` telling the model to search first, run saved scripts with `sv_run`, and use `sv_exec` for one-off commands.

#### Storage
- Git-friendly file store: `SV_HOME/scripts/<name>.md` (YAML frontmatter + code) and `SV_HOME/versions/<name>/<n>.md`.
- Rebuildable SQLite FTS5 index (`index.db`) with `unicode61 remove_diacritics 2` tokenizer, safe query sanitiser (punctuation never causes FTS syntax errors), AND search with OR fallback.
- Full run logs in `runs/` (stdout, stderr, combined), pruned after `log_retention_days` (default 14).
- Concurrency safety: `gofrs/flock` plus atomic temp-file-and-rename writes for scripts, versions, `approvals.json` and `config.toml`.

#### Runner
- Runtimes: `bash`, `sh`, `powershell` (`pwsh` preferred, else `powershell -NoProfile -ExecutionPolicy Bypass`), `cmd`, `python`, `node`.
- Arguments passed as `SV_ARG_<name>` environment variables, never interpolated into the shell string.
- Typed params (`string`, `number`, `bool`, `enum`, `path`) with `pattern` validation; `path` params and `cwd` checked against `allowed_roots` (symlinks and `..` resolved).
- Environment allowlist that keeps essential Windows variables (`USERPROFILE`, `APPDATA`, `LOCALAPPDATA`, `SystemRoot`, `ComSpec`, `PATHEXT`, `ProgramData`, `TEMP`, `TMP`, ...).
- Timeout kills the whole process tree: Windows Job Object (`TerminateJobObject`, kill-on-close), Unix process group (`SIGKILL`). Output pipes get a read deadline after kill so orphaned children cannot hang the server.
- UTF-8 forcing for PowerShell (`[Console]::OutputEncoding`, `$OutputEncoding`), cmd (`chcp 65001`) and Python (`PYTHONUTF8=1`).
- Output truncation (default 2,000 chars), `##SV_SUMMARY##` support, last lines on success / stderr tail on failure.

#### Security & policy
- Risk classification (`low` / `medium` / `high`) combining declared risk and pattern detection, including `rm -r -f`, `rm --recursive`, `find ... -delete`, PowerShell `Remove-Item -Recurse`, `iex`, `-EncodedCommand`, SQL `DROP`/`TRUNCATE`/`DELETE` without `WHERE`, and more. `high` always requires human confirmation.
- **Content-hash trust**: approved SHA-256 hashes live in `SV_HOME/approvals.json` (separate from the rebuildable index). A new, overwritten, rolled-back, or externally edited script requires confirmation or `sv trust <name>` on its next run.
- Confirmation via MCP elicitation: SEP-2322 multi-round-trip `InputRequests`/`InputResponses` on protocol 2026-07-28 and legacy server-initiated elicitation.
- **CLI fallback** when the client has no elicitation: `policy.no_elicitation_fallback = "cli"` (default) creates a pending request in `SV_HOME/pending/` and returns `confirmation_required` with `pending_id`; `"deny"` returns `confirmation_unavailable` and does not execute.
- Lint on save: hardcoded secrets (tokens, private keys, password assignments) block saving; downloaded-content-to-shell, risky `rm -rf`, machine-specific paths and unquoted `$SV_ARG_` produce warnings.
- Param names validated with `^[a-zA-Z_][a-zA-Z0-9_]*$` and case-insensitive collision check.

#### Secrets
- `go-keyring` backed secret storage (Windows Credential Manager, macOS Keychain, Linux Secret Service); only secret names are kept in `secrets.json`.
- Scripts declare `secrets`; values are injected into the script environment at runtime and masked in `dry_run`, output and logs.
- Auto-redaction of declared secret values (exact, base64, URL-encoded) and common patterns (Bearer tokens, GitHub `ghp_`/`github_pat_`, AWS `AKIA`/`ASIA`, `sk-` keys, Slack tokens, PEM private keys, `password=`/`token=`/`api_key=` values).

#### CLI
- `sv serve`, `sv init`, `sv hook-check`, `sv list`, `sv show`, `sv run`, `sv save`, `sv trust`.
- Approvals: `sv pending`, `sv approve <id>`, `sv deny <id>`.
- `sv runs` (recent runs) and `sv diff <name> <v1> <v2>` (unified diff between saved versions).
- `sv secret set|list|delete`, `sv stats`, `sv reindex`, `sv doctor`.
- `sv init` merges a Claude Code `PreToolUse` Bash hook into `.claude/settings.json`, adds a marked block to `CLAUDE.md` (with `.bak` backup), writes `.cursor/rules/scriptvault.mdc`, and adds `.scriptvault/` to `.gitignore` inside git repos.
- `sv hook-check` exits with code 2 and points to `sv_search` / `sv_exec`.

#### Quality
- 30 automated tests: `TestT01`..`TestT25` (spec acceptance criteria) plus extras for hash trust + CLI approval, async status + diff, auto-redaction, `sv init`, and concurrent saves.
- GitHub Actions CI for Linux, macOS and Windows (`.github/workflows/ci.yml`).

### Verified
- Linux (box): `go vet ./...` clean, 30/30 tests pass. T04: 10,000-script FTS5 search p95 = 2.67 ms. T23: 630 tokens. T24: startup 88.8 ms.
- Windows: `sv.exe --version` startup 723 ms; PowerShell UTF-8 Arabic/Japanese output correct (T22); timeout kills the child process tree (T09); `sv hook-check` exit code 2 (T25).
