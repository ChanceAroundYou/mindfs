// Command live-compact-report reads one node's metadata JSONL from stdin.
// No server, credentials, session content or production configuration required.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"os"

	"mindfs/server/internal/agent/proxy"
)

var readRatio = flag.Float64("read-ratio", -1, "optional cache-read price / input price, between 0 and 1")
var writeRatio = flag.Float64("write-ratio", -1, "cache-creation price / input price, at least 1, required with read-ratio")

func report(r io.Reader, w io.Writer) error {
	simulate := *readRatio != -1 || *writeRatio != -1
	if simulate && !(*readRatio >= 0 && *readRatio <= 1 && *writeRatio >= 1 && !math.IsInf(*writeRatio, 1)) {
		return fmt.Errorf("supply both -read-ratio (0..1) and -write-ratio (>=1)")
	}
	summary, err := proxy.ReplayMetadataFile(r)
	if err != nil {
		return err
	}
	out := struct {
		proxy.MetadataReplaySummary
		Scenario *priceScenario `json:"simulated_price_sensitivity,omitempty"`
	}{MetadataReplaySummary: summary}
	if simulate {
		s := &priceScenario{Read: *readRatio, Write: *writeRatio, Net: make(map[string]float64), Batches: make(map[string]int)}
		s.Assumption = "One node. Input equivalents only, no output or read-back surcharge. Ranges follow accounting order, include complete inputs only and bound missing writes from zero to the entire miss. Net uses adjacent historical-fold batches as a sensitivity scenario, not task-level savings."
		for i := range summary.Accounting {
			a := &summary.Accounting[i]
			if a.Complete == 0 {
				s.Input = append(s.Input, nil)
				continue
			}
			price := a.Price(*readRatio, *writeRatio)
			s.Input = append(s.Input, &price)
		}
		for harness, f := range summary.Followups {
			net, batches := f.PriceScenario(*readRatio, *writeRatio)
			s.Batches[harness] = batches
			if batches > 0 {
				s.Net[harness] = net
			}
		}
		out.Scenario = s
	}
	return json.NewEncoder(w).Encode(out)
}

type priceScenario struct {
	Assumption string                   `json:"assumption"`
	Input      []*proxy.InputPriceRange `json:"input_equivalents_by_account"`
	Batches    map[string]int           `json:"comparable_batches"`
	Read       float64                  `json:"read_ratio"`
	Write      float64                  `json:"write_ratio"`
	Net        map[string]float64       `json:"estimated_net_input_equivalents"`
}

func main() {
	flag.Parse()
	if err := report(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
