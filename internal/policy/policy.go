package policy

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/gofrs/flock"
)

type RiskLevel string

const (
	RiskLow    RiskLevel = "low"
	RiskMedium RiskLevel = "medium"
	RiskHigh   RiskLevel = "high"
)

func RiskRank(r RiskLevel) int {
	switch r {
	case RiskHigh:
		return 3
	case RiskMedium:
		return 2
	default:
		return 1
	}
}

func MaxRisk(a, b RiskLevel) RiskLevel {
	if RiskRank(a) >= RiskRank(b) {
		return a
	}
	return b
}

func ValidRisk(r string) bool {
	return r == string(RiskLow) || r == string(RiskMedium) || r == string(RiskHigh)
}

var highRiskPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\brm\s+([^\n]*(-[a-zA-Z]*r[a-zA-Z]*f|-[a-zA-Z]*f[a-zA-Z]*r|-r\s+[^\n]*-f|-f\s+[^\n]*-r|--recursive[^\n]*--force|--force[^\n]*--recursive))`),
	regexp.MustCompile(`(?i)\b(Remove-Item|ri|del|erase|rd|rmdir)\b[^\n]*-(Recurse|r)\b`),
	regexp.MustCompile(`(?i)\b(rmdir|rd)\b[^\n]*/s\b`),
	regexp.MustCompile(`(?i)\bfind\b[^\n]*-delete\b`),
	regexp.MustCompile(`(?i)\bDROP\s+(TABLE|DATABASE|SCHEMA|INDEX|VIEW)\b`),
	regexp.MustCompile(`(?i)\bTRUNCATE\s+(TABLE\s+)?\w+`),
	regexp.MustCompile(`(?i)\bgit\s+push\b[^\n]*(--force\b|--force-with-lease\b|\s-f\b)`),
	regexp.MustCompile(`(?i)\bgit\s+reset\s+--hard\b`),
	regexp.MustCompile(`(?i)\b(diskpart|mkfs(\.\w+)?|fdisk|parted)\b`),
	regexp.MustCompile(`(?i)\bformat\s+[A-Za-z]:`),
	regexp.MustCompile(`(?i)\bdd\b[^\n]*\bof=/dev/`),
	regexp.MustCompile(`(?i)\b(shutdown|reboot|poweroff|Stop-Computer|Restart-Computer)\b`),
	regexp.MustCompile(`(?i)\bkubectl\s+delete\b`),
	regexp.MustCompile(`(?i)\bterraform\s+destroy\b`),
	regexp.MustCompile(`(?i)\breg\s+delete\b`),
	regexp.MustCompile(`(?i)\bchmod\s+-R\s+777\b`),
	regexp.MustCompile(`(?i)(curl|wget|irm|iwr|Invoke-RestMethod|Invoke-WebRequest)\b[^\n|]*\|\s*(sudo\s+)?(bash|sh|zsh|pwsh|powershell|iex|Invoke-Expression)\b`),
	regexp.MustCompile(`(?i)\b(Invoke-Expression|iex)\b`),
	regexp.MustCompile(`(?i)\b(pwsh|powershell(\.exe)?)\b[^\n]*-(EncodedCommand|enc|ec)\b`),
	regexp.MustCompile(`(?i)\bshutil\.rmtree\s*\(`),
	regexp.MustCompile(`(?i)\bfs\.(rmSync|rm|rmdirSync)\s*\([^\n]*recursive\s*:\s*true`),
}

var sqlDeleteRe = regexp.MustCompile(`(?i)\bDELETE\s+FROM\s+\w+`)
var sqlWhereRe = regexp.MustCompile(`(?i)\bWHERE\b`)

var mediumRiskPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bgit\s+(commit|push|merge|rebase|checkout|switch|stash|clean|tag)\b`),
	regexp.MustCompile(`(?i)\b(npm|pnpm|yarn|pip|pip3|go|cargo|apt|apt-get|brew|choco|winget|scoop)\s+(install|uninstall|remove|upgrade|update|publish|add|run)\b`),
	regexp.MustCompile(`(?i)\bdocker\s+(run|exec|build|rm|rmi|prune|stop|kill|compose|container\s+prune|image\s+prune|volume\s+prune)\b`),
	regexp.MustCompile(`(?i)\b(mv|cp|mkdir|touch|chmod|chown|rm|Set-Content|Add-Content|Out-File|New-Item|Copy-Item|Move-Item)\b`),
	regexp.MustCompile(`(?i)\bsed\s+-i\b`),
	regexp.MustCompile(`(^|[^2&>])>{1,2}\s*[^&]`),
}

func Classify(code string, extraHighPatterns []string) RiskLevel {
	for _, re := range highRiskPatterns {
		if re.MatchString(code) {
			return RiskHigh
		}
	}
	if sqlDeleteRe.MatchString(code) && !sqlWhereRe.MatchString(code) {
		return RiskHigh
	}
	for _, pat := range extraHighPatterns {
		if strings.TrimSpace(pat) == "" {
			continue
		}
		if re, err := regexp.Compile(pat); err == nil && re.MatchString(code) {
			return RiskHigh
		}
	}
	for _, re := range mediumRiskPatterns {
		if re.MatchString(code) {
			return RiskMedium
		}
	}
	return RiskLow
}

// ApprovalStore persists content-hash approvals in ~/.scriptvault/approvals.json.
type ApprovalRecord struct {
	Hash       string `json:"hash"`
	ApprovedAt string `json:"approved_at"`
	ApprovedBy string `json:"approved_by"`
}

type ApprovalStore struct {
	home string
}

func NewApprovalStore(home string) *ApprovalStore {
	return &ApprovalStore{home: home}
}

func (a *ApprovalStore) path() string {
	return filepath.Join(a.home, "approvals.json")
}

func (a *ApprovalStore) loadAll() (map[string]ApprovalRecord, error) {
	res := make(map[string]ApprovalRecord)
	data, err := os.ReadFile(a.path())
	if err != nil {
		if os.IsNotExist(err) {
			return res, nil
		}
		return nil, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return res, nil
	}
	if err := json.Unmarshal(data, &res); err != nil {
		return nil, err
	}
	return res, nil
}

func (a *ApprovalStore) IsApproved(name, hash string) bool {
	recs, err := a.loadAll()
	if err != nil {
		return false
	}
	rec, ok := recs[name]
	return ok && rec.Hash != "" && rec.Hash == hash
}

func (a *ApprovalStore) Approve(name, hash, by string) error {
	if err := os.MkdirAll(a.home, 0o700); err != nil {
		return err
	}
	fl := flock.New(filepath.Join(a.home, ".approvals.lock"))
	if err := fl.Lock(); err != nil {
		return err
	}
	defer func() { _ = fl.Unlock() }()

	recs, err := a.loadAll()
	if err != nil {
		recs = make(map[string]ApprovalRecord)
	}
	recs[name] = ApprovalRecord{
		Hash:       hash,
		ApprovedAt: time.Now().UTC().Format(time.RFC3339),
		ApprovedBy: by,
	}
	return writeJSONAtomic(a.home, a.path(), recs)
}

func (a *ApprovalStore) Revoke(name string) error {
	if err := os.MkdirAll(a.home, 0o700); err != nil {
		return err
	}
	fl := flock.New(filepath.Join(a.home, ".approvals.lock"))
	if err := fl.Lock(); err != nil {
		return err
	}
	defer func() { _ = fl.Unlock() }()

	recs, err := a.loadAll()
	if err != nil {
		return nil
	}
	delete(recs, name)
	return writeJSONAtomic(a.home, a.path(), recs)
}

// PendingRequest tracks a CLI fallback approval when an MCP client lacks elicitation.
type PendingRequest struct {
	ID        string         `json:"id"`
	Action    string         `json:"action"` // "run", "exec", "delete"
	Target    string         `json:"target"` // script name or command hash
	Hash      string         `json:"hash"`
	Command   string         `json:"command,omitempty"`
	Args      map[string]any `json:"args,omitempty"`
	Risk      string         `json:"risk"`
	Reason    string         `json:"reason"`
	Status    string         `json:"status"` // "pending", "approved", "denied", "consumed"
	CreatedAt string         `json:"created_at"`
	DecidedAt string         `json:"decided_at,omitempty"`
}

var ErrPendingNotFound = errors.New("pending approval not found")

var pendingIDRe = regexp.MustCompile(`^apr_[a-f0-9]{12}$`)

type PendingStore struct {
	home string
}

func NewPendingStore(home string) *PendingStore {
	return &PendingStore{home: home}
}

func (p *PendingStore) dir() string {
	return filepath.Join(p.home, "pending")
}

func (p *PendingStore) itemPath(id string) string {
	return filepath.Join(p.dir(), id+".json")
}

func isValidPendingID(id string) bool {
	return pendingIDRe.MatchString(id)
}

func newID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "apr_" + hex.EncodeToString(b)
}

func (p *PendingStore) Create(req PendingRequest) (PendingRequest, error) {
	if err := os.MkdirAll(p.dir(), 0o700); err != nil {
		return PendingRequest{}, err
	}
	fl := flock.New(filepath.Join(p.home, ".pending.lock"))
	if err := fl.Lock(); err != nil {
		return PendingRequest{}, err
	}
	defer func() { _ = fl.Unlock() }()

	// Reuse existing pending request for identical action/target/hash if still pending
	existing, _ := p.listLocked()
	for _, e := range existing {
		if e.Status == "pending" && e.Action == req.Action && e.Target == req.Target && e.Hash == req.Hash {
			return e, nil
		}
	}

	req.ID = newID()
	req.Status = "pending"
	req.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	if err := writeJSONAtomic(p.dir(), p.itemPath(req.ID), req); err != nil {
		return PendingRequest{}, err
	}
	return req, nil
}

func (p *PendingStore) Get(id string) (PendingRequest, error) {
	var req PendingRequest
	if !isValidPendingID(id) {
		return req, ErrPendingNotFound
	}
	data, err := os.ReadFile(p.itemPath(id))
	if err != nil {
		if os.IsNotExist(err) {
			return req, ErrPendingNotFound
		}
		return req, err
	}
	if err := json.Unmarshal(data, &req); err != nil {
		return req, err
	}
	return req, nil
}

func (p *PendingStore) List() ([]PendingRequest, error) {
	return p.listLocked()
}

func (p *PendingStore) listLocked() ([]PendingRequest, error) {
	entries, err := os.ReadDir(p.dir())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []PendingRequest
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(p.dir(), e.Name()))
		if err != nil {
			continue
		}
		var req PendingRequest
		if err := json.Unmarshal(data, &req); err == nil {
			out = append(out, req)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	return out, nil
}

func (p *PendingStore) Decide(id, status string) (PendingRequest, error) {
	if !isValidPendingID(id) {
		return PendingRequest{}, ErrPendingNotFound
	}
	if err := os.MkdirAll(p.dir(), 0o700); err != nil {
		return PendingRequest{}, err
	}
	fl := flock.New(filepath.Join(p.home, ".pending.lock"))
	if err := fl.Lock(); err != nil {
		return PendingRequest{}, err
	}
	defer func() { _ = fl.Unlock() }()

	req, err := p.Get(id)
	if err != nil {
		return PendingRequest{}, err
	}
	req.Status = status
	req.DecidedAt = time.Now().UTC().Format(time.RFC3339)
	if err := writeJSONAtomic(p.dir(), p.itemPath(id), req); err != nil {
		return PendingRequest{}, err
	}
	return req, nil
}

// ConsumeApproved checks whether an approved CLI request exists for (action, target, hash)
// and marks it consumed so one-time high-risk/delete confirmations cannot be replayed indefinitely.
func (p *PendingStore) ConsumeApproved(action, target, hash string) (bool, error) {
	if err := os.MkdirAll(p.dir(), 0o700); err != nil {
		return false, err
	}
	fl := flock.New(filepath.Join(p.home, ".pending.lock"))
	if err := fl.Lock(); err != nil {
		return false, err
	}
	defer func() { _ = fl.Unlock() }()

	list, err := p.listLocked()
	if err != nil {
		return false, err
	}
	for _, req := range list {
		if req.Status == "approved" && req.Action == action && req.Target == target && req.Hash == hash {
			req.Status = "consumed"
			req.DecidedAt = time.Now().UTC().Format(time.RFC3339)
			_ = writeJSONAtomic(p.dir(), p.itemPath(req.ID), req)
			return true, nil
		}
	}
	return false, nil
}

func writeJSONAtomic(dir, dest string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "sv.*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("write temp: %w", err)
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
	return os.Rename(tmpName, dest)
}
