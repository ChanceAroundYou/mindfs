package proxy

import (
	"bytes"
	"math"
	"os"
	"strings"
	"testing"
)

// Fixture rows emulate the production wire format. These are synthetic data,
// never an observation of performance or a tuning recommendation.
func TestLiveCompactMetadataOfflineMatrixAndSessionHoldout(t *testing.T) {
	raw, err := os.ReadFile("testdata/live_compact_metadata_matrix.json")
	if err != nil {
		t.Fatal(err)
	}
	grid, err := SimulateMetadataMatrix(bytes.NewReader(raw))
	if err != nil || len(grid) != 630 {
		t.Fatalf("grid=%d err=%v", len(grid), err)
	}
	for _, cell := range grid {
		if cell.Evidence != "simulated" {
			t.Fatal(cell)
		}
		net, rebuild, limit := 10000, 6000, 75000
		if cell.Holdout {
			if cell.Requests != 1 || cell.Unknown != 0 {
				t.Fatal(cell)
			}
			net, rebuild, limit = 12000, 2000, 110000
		} else if cell.Requests != 2 || cell.Unknown != 1 {
			t.Fatal(cell)
		}
		if cell.Rail > limit || (!cell.Holdout && cell.Lambda == 2) {
			if cell.Eligible != 0 || cell.NetTokens != 0 || cell.RebuildCost != 0 {
				t.Fatal(cell)
			}
			continue
		}
		if cell.Eligible != 1 || int(cell.NetTokens) != net ||
			math.Abs(cell.RebuildCost-float64(rebuild)*(cell.RebuildRatio-cell.ReadRatio)) > 1e-6 ||
			cell.SavingPerReuse != float64(net)*cell.ReadRatio {
			t.Fatal(cell)
		}
	}
	if _, err := SimulateMetadataMatrix(strings.NewReader(`{"evidence":"simulated"}`)); err == nil {
		t.Fatal("accepted synthetic summary as input")
	}
}
