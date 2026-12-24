package store

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gofrs/flock"
	"gopkg.in/yaml.v3"

	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/config"
)

var (
	ErrNotFound    = errors.New("script not found")
	ErrExists      = errors.New("script already exists")
	ErrInvalidName = errors.New("invalid script name")
)

var (
	scriptNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	paramNameRe  = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
)

var validRuntimes = map[string]bool{
	"bash": true, "sh": true, "powershell": true, "cmd": true, "python": true, "node": true,
}

var validParamTypes = map[string]bool{
	"string": true, "number": true, "bool": true, "enum": true, "path": true,
}

type ParamSpec struct {
	Name        string   `yaml:"name" json:"name"`
	Type        string   `yaml:"type" json:"type"`
	Required    bool     `yaml:"required,omitempty" json:"required,omitempty"`
	Default     any      `yaml:"default,omitempty" json:"default,omitempty"`
	Values      []string `yaml:"values,omitempty" json:"values,omitempty"`
	Pattern     string   `yaml:"pattern,omitempty" json:"pattern,omitempty"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
}

type EnvSpec struct {
	OS       []string `yaml:"os,omitempty" json:"os,omitempty"`
	Requires []string `yaml:"requires,omitempty" json:"requires,omitempty"`
}

type ScriptMeta struct {
	Name        string      `yaml:"name" json:"name"`
	Description string      `yaml:"description" json:"description"`
	Tags        []string    `yaml:"tags,omitempty" json:"tags,omitempty"`
	Aliases     []string    `yaml:"aliases,omitempty" json:"aliases,omitempty"`
	Runtime     string      `yaml:"runtime" json:"runtime"`
	Risk        string      `yaml:"risk" json:"risk"`
	Params      []ParamSpec `yaml:"params,omitempty" json:"params,omitempty"`
	Secrets     []string    `yaml:"secrets,omitempty" json:"secrets,omitempty"`
	Env         EnvSpec     `yaml:"env,omitempty" json:"env,omitempty"`
	Version     int         `yaml:"version" json:"version"`
	Status      string      `yaml:"status" json:"status"`
	Trust       string      `yaml:"trust" json:"trust"`
}

type Script struct {
	ScriptMeta
	Code string `yaml:"-" json:"code"`
	Hash string `yaml:"-" json:"hash"`
	Path string `yaml:"-" json:"path,omitempty"`
}

func ValidateName(name string) error {
	if !scriptNameRe.MatchString(name) {
		return ErrInvalidName
	}
	return nil
}

func ValidRuntime(rt string) bool {
	return validRuntimes[strings.ToLower(strings.TrimSpace(rt))]
}

func HashCode(code string) string {
	norm := strings.ReplaceAll(code, "\r\n", "\n")
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:])
}

// NormalizeParamsSpec trims and lower-cases each param type in place and gives
// a param with no type the type "string", the common case callers leave out.
func NormalizeParamsSpec(params []ParamSpec) {
	for i := range params {
		t := strings.ToLower(strings.TrimSpace(params[i].Type))
		if t == "" {
			t = "string"
		}
		params[i].Type = t
	}
}

func ValidateParamsSpec(params []ParamSpec) error {
	seenLower := make(map[string]string)
	for _, p := range params {
		if !paramNameRe.MatchString(p.Name) {
			return fmt.Errorf("invalid param name %q: must match ^[a-zA-Z_][a-zA-Z0-9_]*$", p.Name)
		}
		lower := strings.ToLower(p.Name)
		if prev, exists := seenLower[lower]; exists {
			return fmt.Errorf("param name collision (case-insensitive on Windows): %q and %q", prev, p.Name)
		}
		seenLower[lower] = p.Name
		if !validParamTypes[p.Type] {
			return fmt.Errorf("invalid param type %q for %q", p.Type, p.Name)
		}
		if p.Type == "enum" && len(p.Values) == 0 {
			return fmt.Errorf("enum param %q must specify values", p.Name)
		}
		if p.Pattern != "" {
			if _, err := regexp.Compile(p.Pattern); err != nil {
				return fmt.Errorf("invalid pattern for param %q: %w", p.Name, err)
			}
		}
	}
	return nil
}

type ArgValidationError struct {
	Code    string
	Message string
	Hint    string
}

func (e *ArgValidationError) Error() string { return e.Message }

// ValidateAndResolveArgs validates incoming args against ParamSpec and returns string values
// ready for SV_ARG_<name> environment variables.
func ValidateAndResolveArgs(params []ParamSpec, args map[string]any, cfg *config.Config) (map[string]string, error) {
	specByName := make(map[string]ParamSpec, len(params))
	for _, p := range params {
		specByName[p.Name] = p
	}
	for k := range args {
		if _, ok := specByName[k]; !ok {
			return nil, &ArgValidationError{
				Code:    "invalid_args",
				Message: fmt.Sprintf("unknown argument %q", k),
				Hint:    "Check script params with sv_get(section='params').",
			}
		}
	}

	resolved := make(map[string]string, len(params))
	totalBytes := 0
	for _, p := range params {
		val, provided := args[p.Name]
		if !provided || val == nil {
			if p.Default != nil {
				val = p.Default
			} else if p.Required {
				return nil, &ArgValidationError{
					Code:    "invalid_args",
					Message: fmt.Sprintf("missing required argument %q", p.Name),
					Hint:    "Provide all required params; inspect with sv_get(section='params').",
				}
			} else {
				continue
			}
		}

		var strVal string
		switch p.Type {
		case "string", "":
			strVal = fmt.Sprint(val)
		case "number":
			switch n := val.(type) {
			case float64:
				strVal = strconv.FormatFloat(n, 'f', -1, 64)
			case int:
				strVal = strconv.Itoa(n)
			case int64:
				strVal = strconv.FormatInt(n, 10)
			case string:
				if _, err := strconv.ParseFloat(n, 64); err != nil {
					return nil, &ArgValidationError{
						Code:    "invalid_args",
						Message: fmt.Sprintf("argument %q must be a number", p.Name),
						Hint:    "Pass a numeric value.",
					}
				}
				strVal = n
			default:
				return nil, &ArgValidationError{
					Code:    "invalid_args",
					Message: fmt.Sprintf("argument %q must be a number", p.Name),
					Hint:    "Pass a numeric value.",
				}
			}
		case "bool":
			switch b := val.(type) {
			case bool:
				strVal = strconv.FormatBool(b)
			case string:
				parsed, err := strconv.ParseBool(b)
				if err != nil {
					return nil, &ArgValidationError{
						Code:    "invalid_args",
						Message: fmt.Sprintf("argument %q must be a boolean", p.Name),
						Hint:    "Pass true or false.",
					}
				}
				strVal = strconv.FormatBool(parsed)
			default:
				return nil, &ArgValidationError{
					Code:    "invalid_args",
					Message: fmt.Sprintf("argument %q must be a boolean", p.Name),
					Hint:    "Pass true or false.",
				}
			}
		case "enum":
			strVal = fmt.Sprint(val)
			matched := false
			for _, allowed := range p.Values {
				if strVal == allowed {
					matched = true
					break
				}
			}
			if !matched {
				return nil, &ArgValidationError{
					Code:    "invalid_args",
					Message: fmt.Sprintf("argument %q=%q not in allowed values %v", p.Name, strVal, p.Values),
					Hint:    "Use one of the enum values from sv_get(section='params').",
				}
			}
		case "path":
			strVal = fmt.Sprint(val)
			if cfg != nil {
				ok, clean, err := cfg.IsPathAllowed(strVal)
				if err != nil || !ok {
					return nil, &ArgValidationError{
						Code:    "path_not_allowed",
						Message: fmt.Sprintf("path argument %q=%q is outside allowed_roots", p.Name, strVal),
						Hint:    "Use a path under allowed_roots or update config.toml.",
					}
				}
				strVal = clean
			}
		}

		if p.Pattern != "" {
			re, err := regexp.Compile(p.Pattern)
			if err != nil || !re.MatchString(strVal) {
				return nil, &ArgValidationError{
					Code:    "invalid_args",
					Message: fmt.Sprintf("argument %q=%q does not match pattern %q", p.Name, strVal, p.Pattern),
					Hint:    "Match the parameter regex pattern.",
				}
			}
		}

		totalBytes += len(p.Name) + len(strVal)
		if cfg != nil && cfg.MaxArgsBytes > 0 && totalBytes > cfg.MaxArgsBytes {
			return nil, &ArgValidationError{
				Code:    "too_large",
				Message: fmt.Sprintf("total arguments exceed max_args_bytes (%d)", cfg.MaxArgsBytes),
				Hint:    "Reduce argument size or pass a file path instead.",
			}
		}
		resolved[p.Name] = strVal
	}
	return resolved, nil
}

type Store struct {
	home string
}

func New(home string) *Store {
	return &Store{home: home}
}

func (s *Store) Home() string { return s.home }

func (s *Store) scriptPath(name string) string {
	return filepath.Join(s.home, "scripts", name+".md")
}

func (s *Store) versionDir(name string) string {
	return filepath.Join(s.home, "versions", name)
}

func (s *Store) versionPath(name string, version int) string {
	return filepath.Join(s.versionDir(name), fmt.Sprintf("%d.md", version))
}

// highestVersion returns the largest snapshot number in the script's version
// directory, or 0 when there is none. Callers hold the store lock.
func (s *Store) highestVersion(name string) int {
	entries, err := os.ReadDir(s.versionDir(name))
	if err != nil {
		return 0
	}
	hv := 0
	for _, e := range entries {
		n, err := strconv.Atoi(strings.TrimSuffix(e.Name(), ".md"))
		if err == nil && strings.HasSuffix(e.Name(), ".md") && n > hv {
			hv = n
		}
	}
	return hv
}

func (s *Store) lock() (*flock.Flock, error) {
	if err := config.EnsureLayout(s.home); err != nil {
		return nil, err
	}
	fl := flock.New(filepath.Join(s.home, ".store.lock"))
	if err := fl.Lock(); err != nil {
		return nil, err
	}
	return fl, nil
}

func Marshal(sc *Script) ([]byte, error) {
	metaBytes, err := yaml.Marshal(&sc.ScriptMeta)
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	b.WriteString("---\n")
	b.Write(metaBytes)
	if !strings.HasSuffix(string(metaBytes), "\n") {
		b.WriteString("\n")
	}
	b.WriteString("---\n")
	b.WriteString(sc.Code)
	if !strings.HasSuffix(sc.Code, "\n") {
		b.WriteString("\n")
	}
	return []byte(b.String()), nil
}

func Parse(raw []byte, path string) (*Script, error) {
	content := strings.ReplaceAll(string(raw), "\r\n", "\n")
	if !strings.HasPrefix(content, "---\n") {
		return nil, fmt.Errorf("missing YAML frontmatter opening in %s", path)
	}
	rest := content[4:]
	idx := strings.Index(rest, "\n---\n")
	var yamlPart, codePart string
	if idx >= 0 {
		yamlPart = rest[:idx]
		codePart = rest[idx+5:]
	} else if strings.HasSuffix(rest, "\n---") {
		yamlPart = rest[:len(rest)-4]
		codePart = ""
	} else {
		return nil, fmt.Errorf("missing YAML frontmatter closing in %s", path)
	}
	var meta ScriptMeta
	if err := yaml.Unmarshal([]byte(yamlPart), &meta); err != nil {
		return nil, fmt.Errorf("parse frontmatter %s: %w", path, err)
	}
	codePart = strings.TrimSuffix(codePart, "\n")
	sc := &Script{
		ScriptMeta: meta,
		Code:       codePart,
		Hash:       HashCode(codePart),
		Path:       path,
	}
	return sc, nil
}

func (s *Store) Save(sc *Script, overwrite bool) (*Script, error) {
	if err := ValidateName(sc.Name); err != nil {
		return nil, err
	}
	if !ValidRuntime(sc.Runtime) {
		return nil, fmt.Errorf("unsupported runtime %q", sc.Runtime)
	}
	NormalizeParamsSpec(sc.Params)
	if err := ValidateParamsSpec(sc.Params); err != nil {
		return nil, err
	}

	fl, err := s.lock()
	if err != nil {
		return nil, err
	}
	defer func() { _ = fl.Unlock() }()

	activePath := s.scriptPath(sc.Name)
	existing, err := s.readFile(activePath)
	if err == nil {
		if !overwrite {
			return nil, ErrExists
		}
		sc.Version = existing.Version + 1
		// Vaults written by older releases may hold snapshots above the active
		// version (rollback used to reuse numbers): never overwrite one.
		if hv := s.highestVersion(sc.Name); hv >= sc.Version {
			sc.Version = hv + 1
		}
	} else if errors.Is(err, ErrNotFound) {
		sc.Version = 1
	} else {
		return nil, err
	}

	if sc.Status == "" {
		sc.Status = "active"
	}
	if sc.Trust == "" {
		sc.Trust = "trusted"
	}
	sc.Hash = HashCode(sc.Code)
	sc.Path = activePath

	data, err := Marshal(sc)
	if err != nil {
		return nil, err
	}

	// Write version snapshot first
	if err := os.MkdirAll(s.versionDir(sc.Name), 0o700); err != nil {
		return nil, err
	}
	if err := writeFileAtomic(s.versionDir(sc.Name), s.versionPath(sc.Name, sc.Version), data); err != nil {
		return nil, err
	}
	if err := writeFileAtomic(filepath.Join(s.home, "scripts"), activePath, data); err != nil {
		return nil, err
	}
	return sc, nil
}

func (s *Store) Get(name string, version int) (*Script, error) {
	if err := ValidateName(name); err != nil {
		return nil, ErrNotFound
	}
	if version > 0 {
		return s.readFile(s.versionPath(name, version))
	}
	return s.readFile(s.scriptPath(name))
}

func (s *Store) readFile(path string) (*Script, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return Parse(data, path)
}

func (s *Store) List() ([]*Script, error) {
	dir := filepath.Join(s.home, "scripts")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []*Script
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		sc, err := s.readFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		out = append(out, sc)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s *Store) Delete(name string) error {
	if err := ValidateName(name); err != nil {
		return ErrNotFound
	}
	fl, err := s.lock()
	if err != nil {
		return err
	}
	defer func() { _ = fl.Unlock() }()

	p := s.scriptPath(name)
	if _, err := os.Stat(p); os.IsNotExist(err) {
		return ErrNotFound
	}
	if err := os.Remove(p); err != nil {
		return err
	}
	_ = os.RemoveAll(s.versionDir(name))
	return nil
}

func (s *Store) UpdateMeta(name string, fn func(*Script)) (*Script, error) {
	if err := ValidateName(name); err != nil {
		return nil, ErrNotFound
	}
	fl, err := s.lock()
	if err != nil {
		return nil, err
	}
	defer func() { _ = fl.Unlock() }()

	sc, err := s.readFile(s.scriptPath(name))
	if err != nil {
		return nil, err
	}
	fn(sc)
	data, err := Marshal(sc)
	if err != nil {
		return nil, err
	}
	if err := writeFileAtomic(filepath.Join(s.home, "scripts"), s.scriptPath(name), data); err != nil {
		return nil, err
	}
	return sc, nil
}

func (s *Store) Rollback(name string, version int) (*Script, error) {
	if err := ValidateName(name); err != nil {
		return nil, ErrNotFound
	}
	fl, err := s.lock()
	if err != nil {
		return nil, err
	}
	defer func() { _ = fl.Unlock() }()

	current, err := s.readFile(s.scriptPath(name))
	if err != nil {
		return nil, err
	}
	target, err := s.readFile(s.versionPath(name, version))
	if err != nil {
		return nil, err
	}
	// A rollback is a new version carrying the old content: version numbers only
	// grow, so the next save never overwrites a snapshot that already exists.
	next := current.Version
	if hv := s.highestVersion(name); hv > next {
		next = hv
	}
	target.Version = next + 1
	target.Status = current.Status
	data, err := Marshal(target)
	if err != nil {
		return nil, err
	}
	if err := writeFileAtomic(s.versionDir(name), s.versionPath(name, target.Version), data); err != nil {
		return nil, err
	}
	if err := writeFileAtomic(filepath.Join(s.home, "scripts"), s.scriptPath(name), data); err != nil {
		return nil, err
	}
	target.Path = s.scriptPath(name)
	return target, nil
}

func (s *Store) Export(name, destPath string) (string, error) {
	sc, err := s.Get(name, 0)
	if err != nil {
		return "", err
	}
	data, err := Marshal(sc)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(destPath)
	outPath := destPath
	if err == nil && info.IsDir() {
		outPath = filepath.Join(destPath, sc.Name+".md")
	} else {
		if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
			return "", err
		}
	}
	if err := writeFileAtomic(filepath.Dir(outPath), outPath, data); err != nil {
		return "", err
	}
	return outPath, nil
}

// Diff produces a unified-style diff between two saved versions of a script.
func (s *Store) Diff(name string, v1, v2 int) (string, error) {
	s1, err := s.Get(name, v1)
	if err != nil {
		return "", fmt.Errorf("version %d: %w", v1, err)
	}
	s2, err := s.Get(name, v2)
	if err != nil {
		return "", fmt.Errorf("version %d: %w", v2, err)
	}
	d1, _ := Marshal(s1)
	d2, _ := Marshal(s2)
	return unifiedDiff(
		fmt.Sprintf("%s@v%d", name, v1),
		fmt.Sprintf("%s@v%d", name, v2),
		strings.Split(strings.TrimSuffix(string(d1), "\n"), "\n"),
		strings.Split(strings.TrimSuffix(string(d2), "\n"), "\n"),
	), nil
}

func unifiedDiff(labelA, labelB string, a, b []string) string {
	// Classic LCS-based unified diff
	m, n := len(a), len(b)
	dp := make([][]int, m+1)
	for i := range dp {
		dp[i] = make([]int, n+1)
	}
	for i := m - 1; i >= 0; i-- {
		for j := n - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	var out strings.Builder
	out.WriteString("--- " + labelA + "\n")
	out.WriteString("+++ " + labelB + "\n")
	i, j := 0, 0
	diffs := 0
	for i < m || j < n {
		if i < m && j < n && a[i] == b[j] {
			out.WriteString(" " + a[i] + "\n")
			i++
			j++
		} else if j < n && (i == m || dp[i][j+1] >= dp[i+1][j]) {
			out.WriteString("+" + b[j] + "\n")
			diffs++
			j++
		} else {
			out.WriteString("-" + a[i] + "\n")
			diffs++
			i++
		}
	}
	if diffs == 0 {
		return fmt.Sprintf("No differences between %s and %s.\n", labelA, labelB)
	}
	return out.String()
}

func writeFileAtomic(dir, dest string, data []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".sv-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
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
	if err := renameRetry(tmpName, dest); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// renameRetry retries a failed rename for a short while. Readers do not take the
// store lock, and on Windows a rename onto a file another sv process has open
// fails with "Access is denied" until that reader closes it.
func renameRetry(src, dest string) error {
	var err error
	delay := 5 * time.Millisecond
	for attempt := 0; attempt < 8; attempt++ {
		if err = os.Rename(src, dest); err == nil || !os.IsPermission(err) {
			return err
		}
		time.Sleep(delay)
		delay *= 2
	}
	return err
}
