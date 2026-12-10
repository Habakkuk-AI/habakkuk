package cases

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/habakkuk-ai/habakkuk/internal/llm/budget"
)

// Failed counts the results that did not pass.
func Failed(results []*Result) int {
	n := 0
	for _, r := range results {
		if !r.Pass {
			n++
		}
	}
	return n
}

// TotalCost adds up the cost of results; priced is false when any one's
// cost is unknown.
func TotalCost(results []*Result) (cost float64, priced bool) {
	priced = true
	for _, r := range results {
		cost += r.Cost
		priced = priced && r.Priced
	}
	return cost, priced
}

// WriteTable prints one row per case: pass or fail, tool calls, cost and
// the reasons, then the deviations and a total line.
func WriteTable(w io.Writer, results []*Result) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "CASE\tRESULT\tTOOL CALLS\tCOST\tREASONS")
	for _, r := range results {
		status := "pass"
		if !r.Pass {
			status = "FAIL"
		}
		calls := fmt.Sprint(len(r.Calls))
		if d := r.Deviations(); d > 0 {
			calls += fmt.Sprintf(" (%d not recorded)", d)
		}
		reasons := "-"
		if len(r.Reasons) > 0 {
			reasons = strings.Join(r.Reasons, "; ")
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.Case, status, calls, cost(r.Cost, r.Priced), oneLine(reasons))
	}
	_ = tw.Flush()
	for _, r := range results {
		if len(r.Notes) == 0 {
			continue
		}
		fmt.Fprintf(w, "\n%s:\n", r.Case)
		for _, n := range r.Notes {
			fmt.Fprintf(w, "  - %s\n", n)
		}
	}
	total, priced := TotalCost(results)
	fmt.Fprintf(w, "\n%d passed, %d failed. Cost of this run: %s\n", len(results)-Failed(results), Failed(results), cost(total, priced))
}

// WriteJSON prints the results as one JSON object.
func WriteJSON(w io.Writer, results []*Result) error {
	total, priced := TotalCost(results)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(map[string]any{
		"passed": len(results) - Failed(results), "failed": Failed(results),
		"cost": total, "priced": priced, "results": results,
	})
}

func cost(v float64, priced bool) string {
	s := budget.Dollars(v)
	if !priced {
		s += " (some calls unpriced)"
	}
	return s
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
