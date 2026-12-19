package index

import (
	"database/sql"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	_ "modernc.org/sqlite"

	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/store"
)

type Index struct {
	db   *sql.DB
	path string
	// backfill is set when an existing database gained the norm_hash column and
	// its old rows must be repopulated from the script files (see NeedsBackfill).
	backfill bool
}

// NeedsBackfill reports whether the index was upgraded in place and should be
// rebuilt from scripts/*.md (the source of truth) so norm_hash is filled in.
func (idx *Index) NeedsBackfill() bool { return idx != nil && idx.backfill }

type SearchResult struct {
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Runtime     string  `json:"runtime"`
	Risk        string  `json:"risk"`
	Score       float64 `json:"score"`
}

type RunRecord struct {
	RunID        string `json:"run_id"`
	Kind         string `json:"kind"` // "script" | "exec"
	ScriptName   string `json:"script_name"`
	CmdHash      string `json:"cmd_hash"`
	ArgsRedacted string `json:"args_redacted"`
	ExitCode     int    `json:"exit_code"`
	Status       string `json:"status"` // "pending" | "ok" | "failed" | "timeout"
	DurationMS   int64  `json:"duration_ms"`
	OutBytes     int64  `json:"out_bytes"`
	Truncated    bool   `json:"truncated"`
	OS           string `json:"os"`
	StartedAt    string `json:"started_at"`
}

func Open(home string) (*Index, error) {
	if err := os.MkdirAll(home, 0o700); err != nil {
		return nil, err
	}
	dbPath := filepath.Join(home, "index.db")
	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)", filepath.ToSlash(dbPath))
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	idx := &Index{db: db, path: dbPath}
	if err := idx.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return idx, nil
}

func (idx *Index) Close() error {
	if idx == nil || idx.db == nil {
		return nil
	}
	return idx.db.Close()
}

func (idx *Index) migrate() error {
	schema := `
CREATE TABLE IF NOT EXISTS scripts (
  name TEXT PRIMARY KEY,
  description TEXT,
  tags TEXT,
  runtime TEXT,
  risk TEXT,
  status TEXT,
  trust TEXT,
  version INTEGER,
  hash TEXT,
  path TEXT,
  updated_at TEXT,
  norm_hash TEXT
);
CREATE INDEX IF NOT EXISTS scripts_hash ON scripts(hash);
CREATE VIRTUAL TABLE IF NOT EXISTS scripts_fts USING fts5(
  name, description, tags, aliases, tokenize = 'unicode61 remove_diacritics 2'
);
CREATE TABLE IF NOT EXISTS runs (
  run_id TEXT PRIMARY KEY,
  kind TEXT,
  script_name TEXT,
  cmd_hash TEXT,
  args_redacted TEXT,
  exit_code INTEGER,
  status TEXT,
  duration_ms INTEGER,
  out_bytes INTEGER,
  truncated INTEGER,
  os TEXT,
  started_at TEXT
);
CREATE INDEX IF NOT EXISTS runs_cmd_hash ON runs(cmd_hash);
CREATE INDEX IF NOT EXISTS runs_started_at ON runs(started_at DESC);
CREATE TABLE IF NOT EXISTS metrics (
  key TEXT PRIMARY KEY,
  val INTEGER NOT NULL DEFAULT 0
);
`
	if _, err := idx.db.Exec(schema); err != nil {
		return err
	}
	return idx.ensureNormHash()
}

// ensureNormHash upgrades databases created before near-duplicate detection.
func (idx *Index) ensureNormHash() error {
	rows, err := idx.db.Query(`PRAGMA table_info(scripts)`)
	if err != nil {
		return err
	}
	has := false
	for rows.Next() {
		var (
			cid     int
			name    string
			typ     string
			notnull int
			dflt    sql.NullString
			pk      int
		)
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			_ = rows.Close()
			return err
		}
		if name == "norm_hash" {
			has = true
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	if !has {
		if _, err := idx.db.Exec(`ALTER TABLE scripts ADD COLUMN norm_hash TEXT`); err != nil {
			return err
		}
		idx.backfill = true
	}
	_, err = idx.db.Exec(`CREATE INDEX IF NOT EXISTS scripts_norm_hash ON scripts(norm_hash)`)
	return err
}

func (idx *Index) UpsertScript(sc *store.Script) error {
	tx, err := idx.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := upsertScriptTx(tx, sc, true); err != nil {
		return err
	}
	return tx.Commit()
}

// upsertScriptTx writes one script. removeOldFTS must be false only when the FTS
// table is known to hold no row for sc.Name (e.g. right after a full wipe in
// Reindex): FTS5 has no index on name, so each DELETE is a full table scan.
func upsertScriptTx(tx *sql.Tx, sc *store.Script, removeOldFTS bool) error {
	tagsJoined := strings.Join(sc.Tags, " ")
	aliasesJoined := strings.Join(sc.Aliases, " ")
	tagsCSV := "," + strings.ToLower(strings.Join(sc.Tags, ",")) + ","
	now := time.Now().UTC().Format(time.RFC3339)

	normHash, _ := store.NormalizedHash(sc.Code) // "" when too short to compare
	var normArg any
	if normHash != "" {
		normArg = normHash
	}
	_, err := tx.Exec(`
INSERT INTO scripts(name, description, tags, runtime, risk, status, trust, version, hash, path, updated_at, norm_hash)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(name) DO UPDATE SET
  description=excluded.description,
  tags=excluded.tags,
  runtime=excluded.runtime,
  risk=excluded.risk,
  status=excluded.status,
  trust=excluded.trust,
  version=excluded.version,
  hash=excluded.hash,
  path=excluded.path,
  updated_at=excluded.updated_at,
  norm_hash=excluded.norm_hash
`, sc.Name, sc.Description, tagsCSV, sc.Runtime, sc.Risk, sc.Status, sc.Trust, sc.Version, sc.Hash, sc.Path, now, normArg)
	if err != nil {
		return err
	}
	if removeOldFTS {
		if _, err := tx.Exec(`DELETE FROM scripts_fts WHERE name = ?`, sc.Name); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`INSERT INTO scripts_fts(name, description, tags, aliases) VALUES(?, ?, ?, ?)`,
		sc.Name, sc.Description, tagsJoined, aliasesJoined)
	return err
}

func (idx *Index) DeleteScript(name string) error {
	tx, err := idx.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`DELETE FROM scripts WHERE name = ?`, name); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM scripts_fts WHERE name = ?`, name); err != nil {
		return err
	}
	return tx.Commit()
}

func (idx *Index) Reindex(scripts []*store.Script) error {
	tx, err := idx.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`DELETE FROM scripts`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM scripts_fts`); err != nil {
		return err
	}
	// Tables were just emptied, so only duplicate names in the input need the FTS delete.
	seen := make(map[string]struct{}, len(scripts))
	for _, sc := range scripts {
		_, dup := seen[sc.Name]
		seen[sc.Name] = struct{}{}
		if err := upsertScriptTx(tx, sc, dup); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	idx.compact()
	return nil
}

// compact merges FTS5 segments and checkpoints the WAL after a bulk load, so the
// first queries afterwards do not pay for hundreds of unmerged segments.
// Best effort: failures only cost speed, never correctness.
func (idx *Index) compact() {
	_, _ = idx.db.Exec(`INSERT INTO scripts_fts(scripts_fts) VALUES('optimize')`)
	_, _ = idx.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
}

// FindSimilarByNorm returns the name of an active script whose code is identical
// to the given normalized hash (same code, different literal values), or "".
func (idx *Index) FindSimilarByNorm(normHash, excludeName string) (string, error) {
	if normHash == "" {
		return "", nil
	}
	var name string
	err := idx.db.QueryRow(`SELECT name FROM scripts WHERE norm_hash = ? AND name != ? AND status = 'active' ORDER BY name LIMIT 1`, normHash, excludeName).Scan(&name)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return name, nil
}

func (idx *Index) FindSimilarByHash(hash, excludeName string) (string, error) {
	var name string
	err := idx.db.QueryRow(`SELECT name FROM scripts WHERE hash = ? AND name != ? LIMIT 1`, hash, excludeName).Scan(&name)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return name, err
}

// sanitizeFTSTokens splits a raw query into safe alphanumeric tokens so FTS5 syntax
// characters (", *, -, :, parentheses, AND/OR/NOT) never cause SQLite syntax errors.
func sanitizeFTSTokens(q string) []string {
	var tokens []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			tokens = append(tokens, cur.String())
			cur.Reset()
		}
	}
	for _, r := range q {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur.WriteRune(unicode.ToLower(r))
		} else {
			flush()
		}
	}
	flush()
	return tokens
}

// confidentNameScore is the score at/above which an exact-token hit is treated
// as a confident match and prefix widening is skipped (exact name => 0.98).
const confidentNameScore = 0.85

func buildFTSQuery(tokens []string, op string, prefix bool) string {
	suffix := ""
	if prefix {
		suffix = "*"
	}
	parts := make([]string, 0, len(tokens))
	for _, t := range tokens {
		escaped := strings.ReplaceAll(t, `"`, `""`)
		parts = append(parts, `"`+escaped+`"`+suffix)
	}
	return strings.Join(parts, " "+op+" ")
}

func (idx *Index) Search(query string, tags []string, limit int, includeDeprecated bool) ([]SearchResult, int, error) {
	if limit <= 0 {
		limit = 5
	}
	if limit > 10 {
		limit = 10
	}
	tokens := sanitizeFTSTokens(query)
	if len(tokens) == 0 {
		return nil, 0, nil
	}

	raw := strings.ToLower(strings.TrimSpace(query))
	// Exact-token match first: prefix expansion ("tok"*) is ~3x slower on large
	// libraries. Widen to prefix matching only when exact tokens fill fewer than
	// `limit` slots AND the best hit is not already a confident name match, so
	// partial words ("backu") still find "backup".
	results, err := idx.runFTSSearch(raw, tokens, "AND", false, tags, limit, includeDeprecated)
	if err != nil {
		return nil, 0, err
	}
	if len(results) < limit && (len(results) == 0 || results[0].Score < confidentNameScore) {
		results, err = idx.runFTSSearch(raw, tokens, "AND", true, tags, limit, includeDeprecated)
		if err != nil {
			return nil, 0, err
		}
	}
	if len(results) == 0 && len(tokens) > 1 {
		results, err = idx.runFTSSearch(raw, tokens, "OR", true, tags, limit, includeDeprecated)
		if err != nil {
			return nil, 0, err
		}
	}
	return results, len(results), nil
}

func (idx *Index) runFTSSearch(rawLower string, tokens []string, op string, prefix bool, tags []string, limit int, includeDeprecated bool) ([]SearchResult, error) {
	ftsExpr := buildFTSQuery(tokens, op, prefix)
	var where []string
	var args []any
	where = append(where, "scripts_fts MATCH ?")
	args = append(args, ftsExpr)
	if !includeDeprecated {
		where = append(where, "s.status = 'active'")
	}
	for _, t := range tags {
		t = strings.ToLower(strings.TrimSpace(t))
		if t == "" {
			continue
		}
		where = append(where, "s.tags LIKE ?")
		args = append(args, "%,"+t+",%")
	}
	args = append(args, limit)

	sqlStr := fmt.Sprintf(`
SELECT s.name, s.description, s.runtime, s.risk, bm25(scripts_fts, 10.0, 3.0, 5.0, 8.0) AS rank
FROM scripts_fts
JOIN scripts s ON s.name = scripts_fts.name
WHERE %s
ORDER BY rank ASC
LIMIT ?
`, strings.Join(where, " AND "))

	rows, err := idx.db.Query(sqlStr, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	slugQuery := strings.Join(tokens, "-")
	var out []SearchResult
	for rows.Next() {
		var r SearchResult
		var bm float64
		if err := rows.Scan(&r.Name, &r.Description, &r.Runtime, &r.Risk, &bm); err != nil {
			return nil, err
		}
		r.Score = normalizeBM25(bm, r.Name, rawLower, slugQuery)
		out = append(out, r)
	}
	return out, rows.Err()
}

func normalizeBM25(bm float64, name, rawLower, slugQuery string) float64 {
	nameLower := strings.ToLower(name)
	if nameLower == rawLower || nameLower == slugQuery {
		return 0.98
	}
	// bm25 is negative (more negative = better)
	pos := -bm
	if pos < 0 {
		pos = 0
	}
	// Smooth saturation into [0.1, 0.92]
	score := pos / (pos + 4.0)
	if strings.Contains(nameLower, slugQuery) && len(slugQuery) >= 3 {
		score = math.Max(score, 0.85)
	}
	if score < 0.05 {
		score = 0.05
	}
	if score > 0.95 {
		score = 0.95
	}
	return math.Round(score*100) / 100
}

func (idx *Index) RecordRun(rec RunRecord) error {
	trunc := 0
	if rec.Truncated {
		trunc = 1
	}
	_, err := idx.db.Exec(`
INSERT INTO runs(run_id, kind, script_name, cmd_hash, args_redacted, exit_code, status, duration_ms, out_bytes, truncated, os, started_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(run_id) DO UPDATE SET
  exit_code=excluded.exit_code,
  status=excluded.status,
  duration_ms=excluded.duration_ms,
  out_bytes=excluded.out_bytes,
  truncated=excluded.truncated
`, rec.RunID, rec.Kind, rec.ScriptName, rec.CmdHash, rec.ArgsRedacted, rec.ExitCode, rec.Status, rec.DurationMS, rec.OutBytes, trunc, rec.OS, rec.StartedAt)
	return err
}

func (idx *Index) GetRun(runID string) (*RunRecord, error) {
	var rec RunRecord
	var trunc int
	err := idx.db.QueryRow(`
SELECT run_id, kind, script_name, cmd_hash, args_redacted, exit_code, status, duration_ms, out_bytes, truncated, os, started_at
FROM runs WHERE run_id = ?
`, runID).Scan(&rec.RunID, &rec.Kind, &rec.ScriptName, &rec.CmdHash, &rec.ArgsRedacted, &rec.ExitCode, &rec.Status, &rec.DurationMS, &rec.OutBytes, &trunc, &rec.OS, &rec.StartedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rec.Truncated = trunc != 0
	return &rec, nil
}

func (idx *Index) ListRuns(limit int) ([]RunRecord, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := idx.db.Query(`
SELECT run_id, kind, script_name, cmd_hash, args_redacted, exit_code, status, duration_ms, out_bytes, truncated, os, started_at
FROM runs ORDER BY started_at DESC LIMIT ?
`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunRecord
	for rows.Next() {
		var rec RunRecord
		var trunc int
		if err := rows.Scan(&rec.RunID, &rec.Kind, &rec.ScriptName, &rec.CmdHash, &rec.ArgsRedacted, &rec.ExitCode, &rec.Status, &rec.DurationMS, &rec.OutBytes, &trunc, &rec.OS, &rec.StartedAt); err != nil {
			return nil, err
		}
		rec.Truncated = trunc != 0
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (idx *Index) CountSuccessfulCmdHash(cmdHash string) (int, error) {
	var n int
	err := idx.db.QueryRow(`SELECT COUNT(*) FROM runs WHERE kind = 'exec' AND cmd_hash = ? AND status = 'ok'`, cmdHash).Scan(&n)
	return n, err
}

func (idx *Index) ScriptRunCounts() (map[string]int, int, int, error) {
	counts := make(map[string]int)
	rows, err := idx.db.Query(`SELECT script_name, COUNT(*) FROM runs WHERE kind = 'script' GROUP BY script_name`)
	if err != nil {
		return nil, 0, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var c int
		if err := rows.Scan(&name, &c); err == nil {
			counts[name] = c
		}
	}
	var totalRuns, execRuns int
	_ = idx.db.QueryRow(`SELECT COUNT(*) FROM runs`).Scan(&totalRuns)
	_ = idx.db.QueryRow(`SELECT COUNT(*) FROM runs WHERE kind = 'exec'`).Scan(&execRuns)
	return counts, totalRuns, execRuns, nil
}

func (idx *Index) IncrementMetric(key string) error {
	_, err := idx.db.Exec(`
INSERT INTO metrics(key, val) VALUES(?, 1)
ON CONFLICT(key) DO UPDATE SET val = val + 1
`, key)
	return err
}

func (idx *Index) GetMetric(key string) int {
	var v int
	_ = idx.db.QueryRow(`SELECT val FROM metrics WHERE key = ?`, key).Scan(&v)
	return v
}
