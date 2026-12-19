package stats

import (
	"encoding/json"
	"sort"
	"sync"

	"github.com/pkoukk/tiktoken-go"

	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/index"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/mcpserver"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/store"
)

type ScriptStat struct {
	Name        string
	Runs        int
	CodeTokens  int
	TokensSaved int
}

type Summary struct {
	TotalScripts   int
	TotalRuns      int
	ExecRuns       int
	HookBlocked    int
	ToolDefTokens  int
	EstTokensSaved int
	TopScripts     []ScriptStat
	UnusedScripts  []string
}

var (
	encOnce sync.Once
	encInst *tiktoken.Tiktoken
	encErr  error
)

// encoder loads the cl100k_base table once; parsing it per call made `sv stats`
// re-read the ~1.7 MB BPE table for every script.
func encoder() (*tiktoken.Tiktoken, error) {
	encOnce.Do(func() { encInst, encErr = tiktoken.GetEncoding("cl100k_base") })
	return encInst, encErr
}

func CountTokens(text string) int {
	enc, err := encoder()
	if err != nil {
		// Fallback heuristic ~4 chars/token if offline encoding fails
		return (len(text) + 3) / 4
	}
	return len(enc.Encode(text, nil, nil))
}

func MeasureToolDefTokens() (int, error) {
	defs := mcpserver.ToolDefinitions()
	raw, err := json.Marshal(defs)
	if err != nil {
		return 0, err
	}
	return CountTokens(string(raw)), nil
}

func Compute(st *store.Store, idx *index.Index) (*Summary, error) {
	scripts, err := st.List()
	if err != nil {
		return nil, err
	}
	counts, totalRuns, execRuns, err := idx.ScriptRunCounts()
	if err != nil {
		return nil, err
	}
	toolTokens, _ := MeasureToolDefTokens()

	sum := &Summary{
		TotalScripts:  len(scripts),
		TotalRuns:     totalRuns,
		ExecRuns:      execRuns,
		HookBlocked:   idx.GetMetric("hook_blocked"),
		ToolDefTokens: toolTokens,
	}

	const avgCallOverhead = 60 // search + run call overhead estimate
	var stats []ScriptStat
	for _, sc := range scripts {
		runs := counts[sc.Name]
		toks := CountTokens(sc.Code)
		saved := 0
		if runs > 0 {
			net := (toks - avgCallOverhead) * runs
			if net > 0 {
				saved = net
			}
		} else {
			sum.UnusedScripts = append(sum.UnusedScripts, sc.Name)
		}
		sum.EstTokensSaved += saved
		stats = append(stats, ScriptStat{
			Name:        sc.Name,
			Runs:        runs,
			CodeTokens:  toks,
			TokensSaved: saved,
		})
	}
	sort.Slice(stats, func(i, j int) bool {
		if stats[i].Runs != stats[j].Runs {
			return stats[i].Runs > stats[j].Runs
		}
		return stats[i].Name < stats[j].Name
	})
	if len(stats) > 10 {
		stats = stats[:10]
	}
	sum.TopScripts = stats
	return sum, nil
}
