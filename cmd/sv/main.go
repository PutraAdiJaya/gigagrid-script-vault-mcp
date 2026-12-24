package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/config"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/index"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/initcmd"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/lint"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/mcpserver"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/policy"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/runner"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/secrets"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/stats"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/store"
)

// version is overridden at release time: -ldflags "-X main.version=<x.y.z>".
var version = "dev"

func openApp() (*mcpserver.App, error) {
	home, err := config.HomeDir()
	if err != nil {
		return nil, err
	}
	if err := config.EnsureLayout(home); err != nil {
		return nil, err
	}
	cfg, err := config.Load(home)
	if err != nil {
		return nil, err
	}
	idx, err := index.Open(home)
	if err != nil {
		return nil, err
	}
	sec := secrets.NewKeyringProvider(home)
	return mcpserver.NewApp(home, cfg, idx, sec), nil
}

func main() {
	root := &cobra.Command{
		Use:     "sv",
		Short:   "ScriptVault MCP — reusable script cache & safe runner for AI agents",
		Version: version,
	}

	root.AddCommand(
		cmdServe(),
		cmdInit(),
		cmdHookCheck(),
		cmdList(),
		cmdShow(),
		cmdRun(),
		cmdSave(),
		cmdTrust(),
		cmdApprove(),
		cmdPending(),
		cmdDeny(),
		cmdRuns(),
		cmdDiff(),
		cmdSecret(),
		cmdStats(),
		cmdSummary(),
		cmdReindex(),
		cmdDoctor(),
	)

	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func cmdServe() *cobra.Command {
	return &cobra.Command{
		Use:   "serve",
		Short: "Run ScriptVault MCP server over stdio",
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp()
			if err != nil {
				return err
			}
			defer app.Index.Close()
			app.Runner.Prewarm()
			defer app.Runner.Close()

			srv := mcpserver.NewServer(app)
			return srv.Run(context.Background(), &mcp.StdioTransport{})
		},
	}
}

func cmdInit() *cobra.Command {
	var dir string
	c := &cobra.Command{
		Use:   "init",
		Short: "Configure Claude Code hooks, CLAUDE.md, and .cursor/rules/scriptvault.mdc",
		RunE: func(cmd *cobra.Command, args []string) error {
			if dir == "" {
				var err error
				dir, err = os.Getwd()
				if err != nil {
					return err
				}
			}
			exe, _ := os.Executable()
			if exe == "" {
				exe = "sv"
			}
			// Full path: the hook runs from arbitrary shells where a bare "sv" is
			// usually not on PATH.
			rep, err := initcmd.Run(dir, exe)
			if err != nil {
				return err
			}
			for _, b := range rep.Backed {
				fmt.Printf("Backed up: %s\n", b)
			}
			for _, ch := range rep.Changed {
				fmt.Printf("Updated:   %s\n", ch)
			}
			return nil
		},
	}
	c.Flags().StringVar(&dir, "dir", "", "Target project directory (default: cwd)")
	return c
}

func cmdHookCheck() *cobra.Command {
	return &cobra.Command{
		Use:   "hook-check",
		Short: "Claude Code PreToolUse Bash hook: redirects shell calls to sv_search/sv_exec",
		Run: func(cmd *cobra.Command, args []string) {
			if app, err := openApp(); err == nil {
				_ = app.Index.IncrementMetric("hook_blocked")
				_ = app.Index.Close()
			}
			fmt.Fprintln(os.Stderr, "Blocked direct Bash execution: use ScriptVault MCP instead — call sv_search first, sv_run for saved scripts, or sv_exec for one-off commands.")
			os.Exit(2)
		},
	}
}

func cmdList() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List saved scripts",
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp()
			if err != nil {
				return err
			}
			defer app.Index.Close()
			scripts, err := app.Store.List()
			if err != nil {
				return err
			}
			if len(scripts) == 0 {
				fmt.Println("No scripts saved yet.")
				return nil
			}
			w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(w, "NAME\tVER\tRUNTIME\tRISK\tSTATUS\tAPPROVED\tDESCRIPTION")
			for _, sc := range scripts {
				appr := "no"
				if app.Approvals.IsApproved(sc.Name, sc.Hash) {
					appr = "yes"
				}
				fmt.Fprintf(w, "%s\tv%d\t%s\t%s\t%s\t%s\t%s\n",
					sc.Name, sc.Version, sc.Runtime, sc.Risk, sc.Status, appr, sc.Description)
			}
			return w.Flush()
		},
	}
}

func cmdShow() *cobra.Command {
	var ver int
	c := &cobra.Command{
		Use:   "show <name>",
		Short: "Show script metadata and code",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp()
			if err != nil {
				return err
			}
			defer app.Index.Close()
			sc, err := app.Store.Get(args[0], ver)
			if err != nil {
				return err
			}
			raw, err := store.Marshal(sc)
			if err != nil {
				return err
			}
			fmt.Print(string(raw))
			return nil
		},
	}
	c.Flags().IntVar(&ver, "version", 0, "Specific version to display")
	return c
}

func cmdRun() *cobra.Command {
	var argPairs []string
	var dryRun bool
	var timeoutSec int
	c := &cobra.Command{
		Use:   "run <name>",
		Short: "Run a saved script from the terminal",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp()
			if err != nil {
				return err
			}
			defer app.Index.Close()
			sc, err := app.Store.Get(args[0], 0)
			if err != nil {
				return err
			}
			rawArgs := map[string]any{}
			for _, kv := range argPairs {
				k, v, ok := strings.Cut(kv, "=")
				if !ok {
					return fmt.Errorf("invalid --arg %q, expected key=value", kv)
				}
				rawArgs[k] = v
			}
			resolved, err := store.ValidateAndResolveArgs(sc.Params, rawArgs, app.Cfg)
			if err != nil {
				return err
			}
			res, err := app.Runner.Run(context.Background(), runner.Request{
				Kind:       "script",
				ScriptName: sc.Name,
				Code:       sc.Code,
				Runtime:    sc.Runtime,
				Args:       resolved,
				RawArgs:    rawArgs,
				Secrets:    sc.Secrets,
				TimeoutSec: timeoutSec,
				DryRun:     dryRun,
			})
			if err != nil {
				return err
			}
			fmt.Println(res.Output)
			if res.ExitCode != 0 {
				os.Exit(res.ExitCode)
			}
			return nil
		},
	}
	c.Flags().StringArrayVar(&argPairs, "arg", nil, "Script argument key=value (repeatable)")
	c.Flags().BoolVar(&dryRun, "dry-run", false, "Preview without executing")
	c.Flags().IntVar(&timeoutSec, "timeout", 0, "Timeout in seconds")
	return c
}

func cmdSave() *cobra.Command {
	var file, desc, rt, risk string
	var tags, aliases, secNames []string
	var overwrite bool
	c := &cobra.Command{
		Use:   "save <name>",
		Short: "Save a script from a file or stdin",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp()
			if err != nil {
				return err
			}
			defer app.Index.Close()

			var codeBytes []byte
			if file != "" {
				codeBytes, err = os.ReadFile(file)
			} else {
				codeBytes, err = io.ReadAll(os.Stdin)
			}
			if err != nil {
				return err
			}
			code := string(codeBytes)
			lr := lint.Check(code, rt)
			if len(lr.Blocked) > 0 {
				return fmt.Errorf("lint blocked: %s", strings.Join(lr.Blocked, "; "))
			}
			detected := policy.Classify(code, app.Cfg.ExtraHighRiskPatterns)
			finalRisk := detected
			if risk != "" {
				finalRisk = policy.MaxRisk(detected, policy.RiskLevel(risk))
			}
			sc := &store.Script{
				ScriptMeta: store.ScriptMeta{
					Name:        args[0],
					Description: desc,
					Runtime:     rt,
					Risk:        string(finalRisk),
					Tags:        tags,
					Aliases:     aliases,
					Secrets:     secNames,
					Status:      "active",
					Trust:       "trusted",
				},
				Code: code,
			}
			saved, err := app.Store.Save(sc, overwrite)
			if err != nil {
				return err
			}
			_ = app.Index.UpsertScript(saved)
			_ = app.Approvals.Approve(saved.Name, saved.Hash, "cli-save")
			fmt.Printf("Saved %s v%d (hash=%s, risk=%s)\n", saved.Name, saved.Version, saved.Hash[:12], saved.Risk)
			for _, w := range lr.Warnings {
				fmt.Fprintf(os.Stderr, "Warning: %s\n", w)
			}
			return nil
		},
	}
	c.Flags().StringVarP(&file, "file", "f", "", "Script source file (default: stdin)")
	c.Flags().StringVarP(&desc, "desc", "d", "", "Short description")
	c.Flags().StringVarP(&rt, "runtime", "r", "bash", "Runtime (bash|sh|powershell|cmd|python|node)")
	c.Flags().StringVar(&risk, "risk", "", "Risk level (low|medium|high)")
	c.Flags().StringSliceVar(&tags, "tags", nil, "Comma-separated tags")
	c.Flags().StringSliceVar(&aliases, "aliases", nil, "Comma-separated aliases")
	c.Flags().StringSliceVar(&secNames, "secrets", nil, "Comma-separated secret names")
	c.Flags().BoolVar(&overwrite, "overwrite", false, "Overwrite existing script as next version")
	_ = c.MarkFlagRequired("desc")
	return c
}

func cmdTrust() *cobra.Command {
	return &cobra.Command{
		Use:   "trust <name>",
		Short: "Mark a script trusted and approve its current content hash",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp()
			if err != nil {
				return err
			}
			defer app.Index.Close()
			sc, err := app.Store.UpdateMeta(args[0], func(s *store.Script) {
				s.Trust = "trusted"
			})
			if err != nil {
				return err
			}
			if err := app.Approvals.Approve(sc.Name, sc.Hash, "cli-trust"); err != nil {
				return err
			}
			_ = app.Index.UpsertScript(sc)
			fmt.Printf("Trusted %s v%d (hash=%s)\n", sc.Name, sc.Version, sc.Hash[:12])
			return nil
		},
	}
}

func cmdPending() *cobra.Command {
	return &cobra.Command{
		Use:   "pending",
		Short: "List pending CLI approval requests",
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp()
			if err != nil {
				return err
			}
			defer app.Index.Close()
			list, err := app.Pending.List()
			if err != nil {
				return err
			}
			w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(w, "ID\tSTATUS\tACTION\tTARGET\tRISK\tREASON\tCREATED")
			for _, p := range list {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
					p.ID, p.Status, p.Action, p.Target, p.Risk, p.Reason, p.CreatedAt)
			}
			return w.Flush()
		},
	}
}

func cmdApprove() *cobra.Command {
	return &cobra.Command{
		Use:   "approve <id>",
		Short: "Approve a pending confirmation request",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp()
			if err != nil {
				return err
			}
			defer app.Index.Close()
			req, err := app.Pending.Decide(args[0], "approved")
			if err != nil {
				return err
			}
			if req.Action == "run" && req.Target != "" && req.Hash != "" {
				_ = app.Approvals.Approve(req.Target, req.Hash, "cli-approve")
			}
			fmt.Printf("Approved %s (%s %s). Retry the MCP tool call to execute.\n", req.ID, req.Action, req.Target)
			return nil
		},
	}
}

func cmdDeny() *cobra.Command {
	return &cobra.Command{
		Use:   "deny <id>",
		Short: "Deny a pending confirmation request",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp()
			if err != nil {
				return err
			}
			defer app.Index.Close()
			req, err := app.Pending.Decide(args[0], "denied")
			if err != nil {
				return err
			}
			fmt.Printf("Denied %s (%s %s).\n", req.ID, req.Action, req.Target)
			return nil
		},
	}
}

func cmdRuns() *cobra.Command {
	var limit int
	c := &cobra.Command{
		Use:   "runs",
		Short: "List recent script and command runs",
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp()
			if err != nil {
				return err
			}
			defer app.Index.Close()
			runs, err := app.Index.ListRuns(limit)
			if err != nil {
				return err
			}
			if len(runs) == 0 {
				fmt.Println("No runs recorded yet.")
				return nil
			}
			w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(w, "RUN_ID\tKIND\tTARGET\tSTATUS\tEXIT\tDUR_MS\tSTARTED_AT")
			for _, r := range runs {
				target := r.ScriptName
				if target == "" {
					target = r.CmdHash
					if len(target) > 12 {
						target = target[:12]
					}
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\t%d\t%s\n",
					r.RunID, r.Kind, target, r.Status, r.ExitCode, r.DurationMS, r.StartedAt)
			}
			return w.Flush()
		},
	}
	c.Flags().IntVarP(&limit, "limit", "n", 20, "Number of recent runs to show")
	return c
}

func cmdDiff() *cobra.Command {
	return &cobra.Command{
		Use:   "diff <name> <v1> <v2>",
		Short: "Show unified diff between two saved versions of a script",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp()
			if err != nil {
				return err
			}
			defer app.Index.Close()
			v1, err := strconv.Atoi(args[1])
			if err != nil {
				return fmt.Errorf("invalid v1: %w", err)
			}
			v2, err := strconv.Atoi(args[2])
			if err != nil {
				return fmt.Errorf("invalid v2: %w", err)
			}
			diff, err := app.Store.Diff(args[0], v1, v2)
			if err != nil {
				return err
			}
			fmt.Print(diff)
			return nil
		},
	}
}

func cmdSecret() *cobra.Command {
	secCmd := &cobra.Command{
		Use:   "secret",
		Short: "Manage secrets stored in the OS keychain",
	}

	setCmd := &cobra.Command{
		Use:   "set <name>",
		Short: "Store a secret value in the OS keychain (reads hidden prompt or stdin)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if err := secrets.ValidateName(name); err != nil {
				return err
			}
			home, err := config.HomeDir()
			if err != nil {
				return err
			}
			var val string
			fd := int(os.Stdin.Fd())
			if term.IsTerminal(fd) {
				fmt.Fprintf(os.Stderr, "Enter secret value for %s: ", name)
				b, err := term.ReadPassword(fd)
				fmt.Fprintln(os.Stderr)
				if err != nil {
					return err
				}
				val = string(b)
			} else {
				rd := bufio.NewReader(os.Stdin)
				line, err := rd.ReadString('\n')
				if err != nil && err != io.EOF {
					return err
				}
				val = strings.TrimRight(line, "\r\n")
			}
			if val == "" {
				return fmt.Errorf("secret value cannot be empty")
			}
			prov := secrets.NewKeyringProvider(home)
			if err := prov.Set(name, val); err != nil {
				return err
			}
			fmt.Printf("Stored secret %q in OS keychain.\n", name)
			return nil
		},
	}

	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List stored secret names (values are never shown)",
		RunE: func(cmd *cobra.Command, args []string) error {
			home, err := config.HomeDir()
			if err != nil {
				return err
			}
			prov := secrets.NewKeyringProvider(home)
			names, err := prov.List()
			if err != nil {
				return err
			}
			if len(names) == 0 {
				fmt.Println("No secrets stored.")
				return nil
			}
			for _, n := range names {
				fmt.Println(n)
			}
			return nil
		},
	}

	delCmd := &cobra.Command{
		Use:   "delete <name>",
		Short: "Delete a secret from the OS keychain",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			home, err := config.HomeDir()
			if err != nil {
				return err
			}
			prov := secrets.NewKeyringProvider(home)
			if err := prov.Delete(args[0]); err != nil {
				return err
			}
			fmt.Printf("Deleted secret %q.\n", args[0])
			return nil
		},
	}

	secCmd.AddCommand(setCmd, listCmd, delCmd)
	return secCmd
}

func cmdStats() *cobra.Command {
	return &cobra.Command{
		Use:   "stats",
		Short: "Display usage statistics and estimated token savings",
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp()
			if err != nil {
				return err
			}
			defer app.Index.Close()
			s, err := stats.Compute(app.Store, app.Index)
			if err != nil {
				return err
			}
			fmt.Printf("Scripts:              %d\n", s.TotalScripts)
			fmt.Printf("Total runs:           %d (exec: %d)\n", s.TotalRuns, s.ExecRuns)
			fmt.Printf("Hook-blocked Bash:    %d\n", s.HookBlocked)
			fmt.Printf("Tool def overhead:    %d tokens (budget <= 1500)\n", s.ToolDefTokens)
			fmt.Printf("Est. tokens saved:    %d\n", s.EstTokensSaved)
			if len(s.TopScripts) > 0 {
				fmt.Println("\nTop scripts:")
				for _, sc := range s.TopScripts {
					if sc.Runs == 0 {
						continue
					}
					fmt.Printf("  %-24s runs=%-4d code_tokens=%-4d est_saved=%d\n", sc.Name, sc.Runs, sc.CodeTokens, sc.TokensSaved)
				}
			}
			if len(s.UnusedScripts) > 0 {
				fmt.Printf("\nUnused scripts (%d): %s\n", len(s.UnusedScripts), strings.Join(s.UnusedScripts, ", "))
			}
			return nil
		},
	}
}

func cmdSummary() *cobra.Command {
	var sinceLast, hook bool
	c := &cobra.Command{
		Use:   "summary",
		Short: "One-line run summary; with --hook, a Claude Code Stop hook message that costs no model tokens",
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp()
			if err != nil {
				if hook {
					return nil // a broken vault must never stop the turn from ending
				}
				return err
			}
			defer app.Index.Close()
			runs, err := app.Index.SummaryRuns(sinceLast)
			if err != nil {
				if hook {
					return nil
				}
				return err
			}
			line := stats.SummarizeRuns(app.Store, runs).Line()
			if hook {
				// systemMessage is shown to the user and not added to the model's
				// context. Print nothing when there is nothing to report.
				if line != "" {
					out, _ := json.Marshal(map[string]string{"systemMessage": line})
					fmt.Println(string(out))
				}
				return nil
			}
			if line == "" {
				line = "ScriptVault: no runs to report."
			}
			fmt.Println(line)
			return nil
		},
	}
	c.Flags().BoolVar(&sinceLast, "since-last", false, "Only runs no earlier --since-last summary reported, and mark them reported")
	c.Flags().BoolVar(&hook, "hook", false, `Print {"systemMessage": ...} for a Claude Code Stop hook; silent when empty and on errors`)
	return c
}

func cmdReindex() *cobra.Command {
	return &cobra.Command{
		Use:   "reindex",
		Short: "Rebuild index.db from script files",
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := openApp()
			if err != nil {
				return err
			}
			defer app.Index.Close()
			scripts, err := app.Store.List()
			if err != nil {
				return err
			}
			if err := app.Index.Reindex(scripts); err != nil {
				return err
			}
			fmt.Printf("Reindexed %d script(s).\n", len(scripts))
			return nil
		},
	}
}

func cmdDoctor() *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check runtimes, SV_HOME permissions, and git-repo safety",
		RunE: func(cmd *cobra.Command, args []string) error {
			home, err := config.HomeDir()
			if err != nil {
				return err
			}
			if err := config.EnsureLayout(home); err != nil {
				return err
			}
			cfg, err := config.Load(home)
			if err != nil {
				return err
			}
			fmt.Printf("SV_HOME: %s\n", home)
			if isInsideGitRepo(home) {
				fmt.Println("WARNING: SV_HOME appears to be inside a git repository! Move SV_HOME outside git or add it to .gitignore.")
			} else {
				fmt.Println("Git check: OK (SV_HOME is outside git repos)")
			}
			fmt.Printf("Allowed roots: %v\n", cfg.AllowedRoots)
			fmt.Printf("No-elicitation fallback: %s\n", cfg.Policy.NoElicitationFallback)
			fmt.Printf("Confirm new/changed scripts: %v\n", cfg.Policy.ConfirmNewOrChanged)

			// Resolve runtimes with the runner's own logic so doctor reports
			// exactly what sv_run / sv_exec will launch (Git Bash detection,
			// [runtimes] overrides from config.toml, Store stub handling).
			fmt.Println("\nRuntimes:")
			rn := runner.New(home, cfg, nil, nil)
			for _, rt := range []string{"powershell", "bash", "sh", "cmd", "python", "node"} {
				p, _, err := rn.ResolveRuntime(rt)
				switch {
				case err != nil:
					fmt.Printf("  %-12s missing (%v)\n", rt, err)
				case runner.IsWindowsStoreStub(p):
					fmt.Printf("  %-12s WARNING Microsoft Store stub, not a real install (%s); set [runtimes].%s in config.toml\n", rt, p, rt)
				default:
					fmt.Printf("  %-12s OK (%s)\n", rt, p)
				}
			}
			toks, _ := stats.MeasureToolDefTokens()
			fmt.Printf("\nTool definition tokens: %d / 1500\n", toks)
			return nil
		},
	}
}

func isInsideGitRepo(dir string) bool {
	cur := dir
	for {
		if _, err := os.Stat(filepath.Join(cur, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return false
		}
		cur = parent
	}
}
