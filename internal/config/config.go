package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/gofrs/flock"
)

type RuntimeConfig struct {
	PowerShell string `toml:"powershell"`
	Bash       string `toml:"bash"`
	Sh         string `toml:"sh"`
	Cmd        string `toml:"cmd"`
	Python     string `toml:"python"`
	Node       string `toml:"node"`
}

type PolicyConfig struct {
	// NoElicitationFallback controls behavior when an MCP client does not support elicitation:
	// "cli" (default): create pending request and instruct user to run "sv approve <id>"
	// "deny": immediately reject with confirmation_unavailable
	NoElicitationFallback string `toml:"no_elicitation_fallback"`
	// ConfirmNewOrChanged requires confirmation when a script's content hash is not in approvals.json.
	ConfirmNewOrChanged bool `toml:"confirm_new_or_changed"`
}

type Config struct {
	AllowedRoots          []string `toml:"allowed_roots"`
	DefaultTimeoutSec     int      `toml:"default_timeout_sec"`
	MaxTimeoutSec         int      `toml:"max_timeout_sec"`
	MaxOutputChars        int      `toml:"max_output_chars"`
	MaxArgsBytes          int      `toml:"max_args_bytes"`
	MaxCodeBytes          int      `toml:"max_code_bytes"`
	ConfidenceThreshold   float64  `toml:"confidence_threshold"`
	SuggestSaveAfterRuns  int      `toml:"suggest_save_after_runs"`
	LogRetentionDays      int      `toml:"log_retention_days"`
	ExtraHighRiskPatterns []string `toml:"extra_high_risk_patterns"`
	// WarmPowerShell keeps one PowerShell process alive in `sv serve` (Windows only)
	// so powershell runs skip process startup. Experimental; off by default.
	// The SV_WARM_POWERSHELL=1 environment variable also turns it on.
	WarmPowerShell bool          `toml:"warm_powershell"`
	Policy         PolicyConfig  `toml:"policy"`
	Runtimes       RuntimeConfig `toml:"runtimes"`
}

func Default() *Config {
	roots := []string{"~/projects", "~/work"}
	if cwd, err := os.Getwd(); err == nil && cwd != "" {
		roots = append(roots, cwd)
	}
	return &Config{
		AllowedRoots:          roots,
		DefaultTimeoutSec:     60,
		MaxTimeoutSec:         3600,
		MaxOutputChars:        2000,
		MaxArgsBytes:          64 * 1024,
		MaxCodeBytes:          256 * 1024,
		ConfidenceThreshold:   0.8,
		SuggestSaveAfterRuns:  3,
		LogRetentionDays:      14,
		ExtraHighRiskPatterns: []string{},
		Policy: PolicyConfig{
			NoElicitationFallback: "cli",
			ConfirmNewOrChanged:   true,
		},
	}
}

func HomeDir() (string, error) {
	if v := strings.TrimSpace(os.Getenv("SV_HOME")); v != "" {
		return ExpandPath(v)
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve user home: %w", err)
	}
	return filepath.Join(h, ".scriptvault"), nil
}

func ExpandPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", nil
	}
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "~\\") {
		h, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		if p == "~" {
			p = h
		} else {
			p = filepath.Join(h, p[2:])
		}
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}

func EnsureLayout(home string) error {
	dirs := []string{
		home,
		filepath.Join(home, "scripts"),
		filepath.Join(home, "versions"),
		filepath.Join(home, "runs"),
		filepath.Join(home, "pending"),
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	return nil
}

func Load(home string) (*Config, error) {
	cfg := Default()
	path := filepath.Join(home, "config.toml")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return nil, err
	}
	if _, err := toml.Decode(string(data), cfg); err != nil {
		return nil, fmt.Errorf("parse config.toml: %w", err)
	}
	applyDefaults(cfg)
	return cfg, nil
}

func applyDefaults(cfg *Config) {
	def := Default()
	if cfg.DefaultTimeoutSec <= 0 {
		cfg.DefaultTimeoutSec = def.DefaultTimeoutSec
	}
	if cfg.MaxTimeoutSec <= 0 {
		cfg.MaxTimeoutSec = def.MaxTimeoutSec
	}
	if cfg.MaxOutputChars <= 0 {
		cfg.MaxOutputChars = def.MaxOutputChars
	}
	if cfg.MaxArgsBytes <= 0 {
		cfg.MaxArgsBytes = def.MaxArgsBytes
	}
	if cfg.MaxCodeBytes <= 0 {
		cfg.MaxCodeBytes = def.MaxCodeBytes
	}
	if cfg.ConfidenceThreshold <= 0 || cfg.ConfidenceThreshold > 1 {
		cfg.ConfidenceThreshold = def.ConfidenceThreshold
	}
	if cfg.SuggestSaveAfterRuns <= 0 {
		cfg.SuggestSaveAfterRuns = def.SuggestSaveAfterRuns
	}
	if cfg.LogRetentionDays <= 0 {
		cfg.LogRetentionDays = def.LogRetentionDays
	}
	if cfg.Policy.NoElicitationFallback == "" {
		cfg.Policy.NoElicitationFallback = "cli"
	}
}

func Save(home string, cfg *Config) error {
	if err := EnsureLayout(home); err != nil {
		return err
	}
	lockPath := filepath.Join(home, ".config.lock")
	fl := flock.New(lockPath)
	if err := fl.Lock(); err != nil {
		return err
	}
	defer func() { _ = fl.Unlock() }()

	path := filepath.Join(home, "config.toml")
	tmp, err := os.CreateTemp(home, "config.*.toml.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	enc := toml.NewEncoder(tmp)
	if err := enc.Encode(cfg); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	_ = os.Chmod(tmpName, 0o600)
	return os.Rename(tmpName, path)
}

// IsPathAllowed checks whether target resides under one of the configured allowed_roots,
// resolving symlinks and cleaning ".." segments.
func (c *Config) IsPathAllowed(target string) (bool, string, error) {
	if len(c.AllowedRoots) == 0 {
		abs, err := ExpandPath(target)
		return true, abs, err
	}
	resolvedTarget, err := resolvePath(target)
	if err != nil {
		return false, "", err
	}
	for _, root := range c.AllowedRoots {
		resolvedRoot, err := resolvePath(root)
		if err != nil {
			continue
		}
		if isSubPath(resolvedTarget, resolvedRoot) {
			return true, resolvedTarget, nil
		}
	}
	return false, resolvedTarget, nil
}

func resolvePath(p string) (string, error) {
	abs, err := ExpandPath(p)
	if err != nil {
		return "", err
	}
	if eval, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(eval), nil
	}
	// If target doesn't exist yet, walk up to the deepest existing ancestor and resolve symlinks there.
	var tail []string
	cur := abs
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if eval, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{eval}, tail...)
			return filepath.Clean(filepath.Join(parts...)), nil
		}
	}
	return abs, nil
}

func isSubPath(target, root string) bool {
	if runtime.GOOS == "windows" {
		target = strings.ToLower(target)
		root = strings.ToLower(root)
	}
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != ".."
}
