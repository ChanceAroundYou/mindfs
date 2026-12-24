package proxy

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"mindfs/server/internal/agent/fold"
)

// MetadataScenario is a sensitivity calculation for an individual batch, not
// an engine replay. It cannot predict the next candidates after a rewrite.
// Totals are in uncached input-token equivalents. There is no pricing logic
// in the request path.
type MetadataScenario struct {
	Evidence                        string
	Rail                            int
	Lambda, ReadRatio, RebuildRatio float64
	Holdout                         bool
	Requests, Unknown, Eligible     int
	NetTokens                       int64
	RebuildCost, SavingPerReuse     float64
}

func metadataHoldout(session string) bool {
	// Only the stable session bucket participates, never its context epoch.
	return sha256.Sum256([]byte(session))[0] < 51
}

// SimulateMetadataMatrix streams a single cohort (node, harness, workload) of
// observed records. Only measured hot-cache batches with a known rebuild
// estimate are comparable. Missing estimates are counted, never zero-filled.
func SimulateMetadataMatrix(r io.Reader) ([]MetadataScenario, error) {
	var out []MetadataScenario
	for _, holdout := range []bool{false, true} {
		for _, rail := range []int{50000, 60000, 70000, 80000, 90000, 100000, 120000} {
			for _, lambda := range []float64{0.25, 0.5, 1, 1.5, 2} {
				for _, read := range []float64{0.02, 0.05, 0.1} {
					for _, write := range []float64{1, 1.25, 2.5} {
						out = append(out, MetadataScenario{Evidence: liveCompactEvidenceSimulated, Rail: rail, Lambda: lambda, ReadRatio: read, RebuildRatio: write, Holdout: holdout})
					}
				}
			}
		}
	}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(nil, 1<<20)
	for scanner.Scan() {
		var row liveCompactMetadataRecord
		if err := json.Unmarshal(scanner.Bytes(), &row); err != nil {
			return nil, err
		}
		if row.Evidence != liveCompactEvidenceObserved || row.SchemaVersion != 1 || row.SessionBucket == "" || !row.MainRequest {
			return nil, errors.New("expected observed main-request metadata")
		}
		test := metadataHoldout(row.SessionBucket)
		net, rebuild := row.Cost.NewNetTokens, row.Cost.EstimatedRebuildTokens
		for i := range out {
			cell := &out[i]
			if cell.Holdout != test {
				continue
			}
			cell.Requests++
			if row.CacheStateBefore != fold.CacheHot || row.ProjectedTokens <= 0 || net <= 0 || rebuild < 0 || row.Cost.EstimatedRebuildSource == "" {
				cell.Unknown++
				continue
			}
			if row.ProjectedTokens < cell.Rail || net < 8192 || float64(net) <= cell.Lambda*float64(rebuild) {
				continue
			}
			cell.Eligible++
			cell.NetTokens += int64(net)
			cell.RebuildCost += float64(rebuild) * (cell.RebuildRatio - cell.ReadRatio)
			cell.SavingPerReuse += float64(net) * cell.ReadRatio
		}
	}
	return out, scanner.Err()
}
