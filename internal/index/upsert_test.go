package index

import (
	"fmt"
	"testing"

	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/store"
)

// more is true only when matches exist past the page: a page that exactly
// holds every match must not claim more.
func TestSearch_MoreFlagAtPageBoundary(t *testing.T) {
	idx, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	var scripts []*store.Script
	for i := 0; i < 6; i++ {
		scripts = append(scripts, &store.Script{
			ScriptMeta: store.ScriptMeta{
				Name: fmt.Sprintf("gadget-%03d", i), Description: "gadget maintenance task",
				Runtime: "sh", Risk: "low", Status: "active", Trust: "trusted", Version: 1,
			},
			Code: fmt.Sprintf("echo %d", i),
		})
	}
	if err := idx.Reindex(scripts); err != nil {
		t.Fatal(err)
	}
	res, more, err := idx.Search("maintenance", nil, 5, false)
	if err != nil || len(res) != 5 || !more {
		t.Fatalf("limit 5: want 5 results and more=true, got %d more=%v (err %v)", len(res), more, err)
	}
	res, more, err = idx.Search("maintenance", nil, 6, false)
	if err != nil || len(res) != 6 || more {
		t.Fatalf("limit 6: want 6 results and more=false, got %d more=%v (err %v)", len(res), more, err)
	}
}

// Two sv processes can save one script and then upsert the index in the
// opposite order. The older version must not replace the newer row.
func TestUpsertScript_IgnoresOlderVersion(t *testing.T) {
	idx, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()

	mk := func(v int, desc string) *store.Script {
		return &store.Script{
			ScriptMeta: store.ScriptMeta{
				Name: "racy", Description: desc, Runtime: "sh", Risk: "low",
				Status: "active", Trust: "trusted", Version: v,
			},
			Code: "echo " + desc,
			Hash: store.HashCode("echo " + desc),
		}
	}
	if err := idx.UpsertScript(mk(3, "newer")); err != nil {
		t.Fatal(err)
	}
	if err := idx.UpsertScript(mk(2, "older")); err != nil {
		t.Fatal(err)
	}

	var version int
	var desc string
	if err := idx.db.QueryRow(`SELECT version, description FROM scripts WHERE name = 'racy'`).Scan(&version, &desc); err != nil {
		t.Fatal(err)
	}
	if version != 3 || desc != "newer" {
		t.Fatalf("index regressed to v%d %q", version, desc)
	}
	if res, _, err := idx.Search("older", nil, 5, false); err != nil || len(res) != 0 {
		t.Fatalf("stale FTS text indexed: %v (err %v)", res, err)
	}

	// A same-version update (deprecate/activate) still applies.
	dep := mk(3, "newer")
	dep.Status = "deprecated"
	if err := idx.UpsertScript(dep); err != nil {
		t.Fatal(err)
	}
	var status string
	_ = idx.db.QueryRow(`SELECT status FROM scripts WHERE name = 'racy'`).Scan(&status)
	if status != "deprecated" {
		t.Fatalf("same-version status update lost: %q", status)
	}
}
