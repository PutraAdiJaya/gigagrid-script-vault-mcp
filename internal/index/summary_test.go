package index

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

// A claimed run is reported once; pending runs wait until they finish; warm is
// kept across the pending -> finished upsert.
func TestSummaryRuns_ClaimReportsEachFinishedRunOnce(t *testing.T) {
	idx, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	rec := func(id, status string, warm bool) {
		t.Helper()
		if err := idx.RecordRun(RunRecord{RunID: id, Kind: "exec", Status: status, Warm: warm, StartedAt: "2026-01-01T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
	}
	rec("a", "pending", false)
	rec("a", "ok", true)
	rec("b", "pending", false)

	got, err := idx.SummaryRuns(true)
	if err != nil || len(got) != 1 || !got[0].Warm {
		t.Fatalf("first claim: want run a (warm), got %+v err %v", got, err)
	}
	if got, _ := idx.SummaryRuns(true); len(got) != 0 {
		t.Fatalf("second claim must be empty, got %+v", got)
	}
	rec("b", "failed", false)
	if got, _ := idx.SummaryRuns(true); len(got) != 1 || got[0].Status != "failed" {
		t.Fatalf("finished pending run must be claimed next, got %+v", got)
	}
	if got, _ := idx.SummaryRuns(false); len(got) != 2 {
		t.Fatalf("unclaimed listing must see all finished runs, got %+v", got)
	}
}

// Upgrading a database that predates summaries must not report its old runs.
func TestEnsureRunColumns_OldRunsCountAsReported(t *testing.T) {
	home := t.TempDir()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(home, "index.db")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE runs (run_id TEXT PRIMARY KEY, kind TEXT, script_name TEXT, cmd_hash TEXT,
		args_redacted TEXT, exit_code INTEGER, status TEXT, duration_ms INTEGER, out_bytes INTEGER,
		truncated INTEGER, os TEXT, started_at TEXT)`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := db.Exec(`INSERT INTO runs(run_id, kind, status) VALUES(?, 'exec', 'ok')`, fmt.Sprint("old", i)); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()

	idx, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	if got, _ := idx.SummaryRuns(true); len(got) != 0 {
		t.Fatalf("old runs must not be reported after upgrade, got %d", len(got))
	}
	if err := idx.RecordRun(RunRecord{RunID: "new", Kind: "exec", Status: "ok"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := idx.SummaryRuns(true); len(got) != 1 {
		t.Fatalf("new run must be reported, got %d", len(got))
	}
}
