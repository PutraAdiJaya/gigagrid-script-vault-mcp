package stats

import (
	"fmt"
	"strings"

	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/index"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/store"
)

// avgCallOverhead is the estimated token cost of the sv_search + sv_run calls
// that replace writing a saved script out again.
const avgCallOverhead = 60

// RunSummary is a short usage report over a set of finished runs.
type RunSummary struct {
	Runs           int
	ScriptRuns     int
	ExecRuns       int
	WarmRuns       int
	Failed         int
	EstTokensSaved int
}

// SummarizeRuns counts runs and estimates the tokens the saved-script runs
// avoided. Code size is estimated at ~4 bytes per token rather than with the
// tokenizer: this runs from a Stop hook at the end of every turn, where loading
// the tokenizer would cost more than the estimate is worth.
func SummarizeRuns(st *store.Store, runs []index.SummaryRun) RunSummary {
	var s RunSummary
	codeTokens := map[string]int{}
	for _, r := range runs {
		s.Runs++
		if r.Warm {
			s.WarmRuns++
		}
		if r.Status != "ok" {
			s.Failed++
		}
		switch r.Kind {
		case "exec":
			s.ExecRuns++
		case "script":
			s.ScriptRuns++
			toks, seen := codeTokens[r.ScriptName]
			if !seen {
				if sc, err := st.Get(r.ScriptName, 0); err == nil && sc != nil {
					toks = (len(sc.Code) + 3) / 4
				}
				codeTokens[r.ScriptName] = toks
			}
			if net := toks - avgCallOverhead; net > 0 {
				s.EstTokensSaved += net
			}
		}
	}
	return s
}

// Line renders the summary as one line, or "" when there were no runs.
func (s RunSummary) Line() string {
	if s.Runs == 0 {
		return ""
	}
	parts := []string{fmt.Sprintf("%d %s (%d script, %d exec)", s.Runs, plural(s.Runs, "run", "runs"), s.ScriptRuns, s.ExecRuns)}
	if s.WarmRuns > 0 {
		parts = append(parts, fmt.Sprintf("%d on warm PowerShell", s.WarmRuns))
	}
	if s.Failed > 0 {
		parts = append(parts, fmt.Sprintf("%d failed", s.Failed))
	}
	if s.EstTokensSaved > 0 {
		parts = append(parts, fmt.Sprintf("~%d tokens saved (est.)", s.EstTokensSaved))
	}
	return "ScriptVault: " + strings.Join(parts, " · ")
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
