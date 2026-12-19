package index

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/store"
)

// An index created before near-duplicate detection has no norm_hash column. Open
// must upgrade it in place and flag that a backfill from scripts/*.md is needed.
func TestOpen_UpgradesOldSchemaAndFlagsBackfill(t *testing.T) {
	home := t.TempDir()
	old, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(home, "index.db")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(`CREATE TABLE scripts (name TEXT PRIMARY KEY, description TEXT, tags TEXT, runtime TEXT, risk TEXT, status TEXT, trust TEXT, version INTEGER, hash TEXT, path TEXT, updated_at TEXT)`); err != nil {
		t.Fatal(err)
	}
	_ = old.Close()

	idx, err := Open(home)
	if err != nil {
		t.Fatalf("Open on old schema: %v", err)
	}
	defer idx.Close()
	if !idx.NeedsBackfill() {
		t.Fatal("expected NeedsBackfill after in-place upgrade")
	}

	code := `cp "/data/one.txt" "/backup/one.txt" && echo copied 10 files`
	sc := &store.Script{ScriptMeta: store.ScriptMeta{Name: "copy-one", Description: "d", Runtime: "sh", Status: "active", Version: 1}, Code: code, Hash: store.HashCode(code)}
	if err := idx.Reindex([]*store.Script{sc}); err != nil {
		t.Fatal(err)
	}
	nh, _ := store.NormalizedHash(`cp "/other/x" "/other/y" && echo copied 77 files`)
	if got, err := idx.FindSimilarByNorm(nh, ""); err != nil || got != "copy-one" {
		t.Fatalf("FindSimilarByNorm = %q, %v", got, err)
	}
	if got, _ := idx.FindSimilarByNorm(nh, "copy-one"); got != "" {
		t.Fatalf("excludeName must be honoured, got %q", got)
	}
}

func TestOpen_FreshIndexNeedsNoBackfill(t *testing.T) {
	idx, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	if idx.NeedsBackfill() {
		t.Fatal("a fresh index must not request a backfill")
	}
}
