package eval

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Mila/M-Croche/internal/loop"
	"github.com/Mila/M-Croche/internal/review"
	"github.com/Mila/M-Croche/internal/store"
)

// VenueInvariance compares each labelled factual finding on the same manuscript,
// so gains elsewhere cannot compensate for a lost fact.
func VenueInvariance(w io.Writer, roots []string, labels string) error {
	if len(roots) != 2 || labels == "" {
		return errors.New("venue comparison requires two runs and --labels")
	}
	var truth map[string][]label
	if err := store.Read(labels, &truth); err != nil {
		return err
	}
	var states [2]loop.State
	for k, root := range roots {
		if err := store.Read(filepath.Join(root, "state.json"), &states[k]); err != nil {
			return err
		}
	}
	if !slices.Equal(states[0].Completed, states[1].Completed) {
		return errors.New("different review cohorts")
	}
	var hits [2]int
	facts := 0
	for i, id := range states[0].Completed {
		var docs [2]review.Artifact
		for k, root := range roots {
			path := loop.ReviewPath(root, i, id)
			if err := store.Read(path, &docs[k]); err != nil {
				return err
			}
			if err := venueRouting(path, docs[k]); err != nil {
				return err
			}
		}
		a, b := docs[0], docs[1]
		if a.ID != id || b.ID != id || a.ManuscriptHash == "" || a.ManuscriptHash != b.ManuscriptHash || a.HarnessHash == "" || a.HarnessHash != b.HarnessHash {
			return errors.New("incomparable manuscript or harness")
		}
		if a.Venue == b.Venue && slices.Equal(a.VenueRules, b.VenueRules) {
			return errors.New("unchanged venue criteria")
		}
		expected, ok := truth[id]
		if !ok {
			return errors.New("missing paper labels")
		}
		for _, l := range expected {
			if !slices.Contains([]string{"math", "numeric", "citation", "data_split", "code_align"}, l.Category) {
				continue
			}
			facts++
			var found [2]bool
			for k, d := range docs {
				for _, f := range d.Findings {
					if f.Track == review.L1 && f.Status == "verified" && f.Category == l.Category && l.matches(f.Lines) {
						found[k] = true
						hits[k]++
						break
					}
				}
			}
			if found[0] && !found[1] {
				return fmt.Errorf("lost L1 %s on %s line %d", l.Category, id, l.Line)
			}
		}
	}
	if facts == 0 || hits[0] == 0 {
		return errors.New("no recovered factual labels to compare")
	}
	_, err := fmt.Fprintf(w, "Venue routing passed. L1 recall %d/%d -> %d/%d.\n", hits[0], facts, hits[1], facts)
	return err
}

func venueRouting(path string, a review.Artifact) error {
	f, err := os.Open(filepath.Join(filepath.Dir(path), "trace.jsonl"))
	if err != nil {
		return err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	method := false
	for {
		var t review.Trace
		if err := dec.Decode(&t); err == io.EOF {
			break
		} else if err != nil {
			return err
		}
		if len(t.Messages) == 0 {
			return errors.New("empty review trace")
		}
		auditor := t.Specialist == "Methodology" || strings.HasPrefix(t.Specialist, "Methodology (Claim ")
		method = method || auditor
		use := auditor || t.Specialist == "Anti-Nitpick Critic"
		system := t.Messages[0].Content
		if use != strings.Contains(system, review.VenueCriteria(a.Venue, a.VenueRules)) {
			return errors.New("missing or misrouted venue criteria")
		}
	}
	if !method {
		return errors.New("missing methodology trace")
	}
	return nil
}
