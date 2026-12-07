package doctor

import (
	"encoding/json"
	"fmt"
	"io"
)

var labels = map[Status]string{OK: "OK  ", Warn: "WARN", Fail: "FAIL", Skip: "SKIP"}

// WriteText prints one line per check, the fix hint under it, and a summary.
func WriteText(w io.Writer, rs []Result) {
	counts := map[Status]int{}
	for _, r := range rs {
		counts[r.Status]++
		fmt.Fprintf(w, "[%s] %-20s %s\n", labels[r.Status], r.Check, r.Message)
		if r.Hint != "" && r.Status != OK {
			fmt.Fprintf(w, "       %-20s fix: %s\n", "", r.Hint)
		}
	}
	fmt.Fprintf(w, "\n%d ok, %d warnings, %d failures, %d skipped\n", counts[OK], counts[Warn], counts[Fail], counts[Skip])
}

// WriteJSON prints {"ok": bool, "checks": [...]}.
func WriteJSON(w io.Writer, rs []Result) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(struct {
		OK     bool     `json:"ok"`
		Checks []Result `json:"checks"`
	}{!HasFail(rs), rs})
}
