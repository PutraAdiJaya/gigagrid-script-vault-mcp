package stats

import (
	"strings"
	"testing"

	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/index"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/store"
)

func TestSummarizeRuns_CountsAndEstimate(t *testing.T) {
	st := store.New(t.TempDir())
	// 400 bytes of code ~ 100 tokens, minus 60 call overhead = 40 saved per run.
	if _, err := st.Save(&store.Script{
		ScriptMeta: store.ScriptMeta{Name: "big-script", Description: "test", Runtime: "sh", Risk: "low"},
		Code:       strings.Repeat("x", 400),
	}, false); err != nil {
		t.Fatal(err)
	}
	s := SummarizeRuns(st, []index.SummaryRun{
		{Kind: "script", ScriptName: "big-script", Status: "ok"},
		{Kind: "script", ScriptName: "big-script", Status: "ok"},
		{Kind: "script", ScriptName: "gone-script", Status: "ok"}, // deleted: no estimate
		{Kind: "exec", Status: "ok", Warm: true},
		{Kind: "exec", Status: "failed"},
	})
	if s.Runs != 5 || s.ScriptRuns != 3 || s.ExecRuns != 2 || s.WarmRuns != 1 || s.Failed != 1 || s.EstTokensSaved != 80 {
		t.Fatalf("unexpected summary %+v", s)
	}
	want := "ScriptVault: 5 runs (3 script, 2 exec) · 1 on warm PowerShell · 1 failed · ~80 tokens saved (est.)"
	if got := s.Line(); got != want {
		t.Fatalf("line:\n got %q\nwant %q", got, want)
	}
	if got := SummarizeRuns(st, nil).Line(); got != "" {
		t.Fatalf("no runs must render empty, got %q", got)
	}
}
