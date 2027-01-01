package eval

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Mila/M-Croche/internal/gate"
	"github.com/Mila/M-Croche/internal/llm"
	"github.com/Mila/M-Croche/internal/loop"
	"github.com/Mila/M-Croche/internal/review"
	"github.com/Mila/M-Croche/internal/store"
)

// Report frozen judgments and the evidence for adopting or withholding
// changes. These are observations, not estimates of expert agreement.
type streamReport struct {
	Reviews                  []paperReview
	Updates                  []gate.Result
	MemoryEntries, BankCases int
	Online, Offline          llm.Usage
	OnlineWall, OfflineWall  float64
}
type paperReview struct {
	Paper, Version, Basis string
	Verdict               *review.Synthesis
	Priors                []string
	Comparisons           []review.Comparison
	Relations             []review.DatedRelation
	Support               []review.Support
	Online                llm.Usage
	Wall                  float64
}

func StreamReport(root string) error {
	var s loop.State
	if err := store.Read(filepath.Join(root, "state.json"), &s); err != nil {
		return err
	}
	r := streamReport{Online: s.Online, Offline: s.Offline, OfflineWall: s.OfflineWall, MemoryEntries: len(s.Memory), BankCases: len(s.Bank)}
	r.Offline.Add(s.AuditCost)
	for i, id := range s.Completed {
		var a review.Artifact
		if err := store.Read(loop.ReviewPath(root, i, id), &a); err != nil {
			return err
		}
		r.OnlineWall += a.Elapsed
		r.Reviews = append(r.Reviews, paperReview{id, a.Version, a.Basis, a.Synthesis, a.PriorIDs, a.Comparisons, a.Relations, a.Support, a.Online, a.Elapsed})
	}
	for i := 1; i <= s.Round; i++ {
		dir := filepath.Join(root, "evolve", fmt.Sprintf("round-%d", i))
		for _, path := range []string{dir, filepath.Join(dir, "repair")} {
			var p struct {
				NoOp bool `json:"no_op"`
			}
			err := store.Read(filepath.Join(path, "proposal.json"), &p)
			if path != dir && errors.Is(err, os.ErrNotExist) {
				break
			}
			if err != nil {
				return err
			}
			if p.NoOp {
				break
			}
			var result gate.Result
			if err := store.Read(filepath.Join(path, "gate.json"), &result); err != nil {
				return err
			}
			r.Updates = append(r.Updates, result)
		}
	}
	return store.JSON(filepath.Join(root, "eval", "stream.json"), r)
}
