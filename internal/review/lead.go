package review

import (
	"fmt"
	"slices"
	"strings"
)

type LineRange struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

// Give the Lead Reviewer numbered blinded text. When the whole paper
// exceeds context, share space across sections in manuscript order.
func (s session) leadText(limit int) (string, []LineRange) {
	lines := s.p.Lines
	numbered := make([]string, len(lines))
	size := 0
	for i, line := range lines {
		numbered[i] = fmt.Sprintf("%d: %s\n", i+1, line)
		size += len(numbered[i])
	}
	header := fmt.Sprintf("%s (%s)\n", s.p.Title, s.p.Date)
	limit -= len(header)
	if size <= limit {
		return header + strings.Join(numbered, ""), nil
	}
	starts := []int{0}
	for _, sec := range s.p.Sections {
		if sec.Start-1 > starts[len(starts)-1] {
			starts = append(starts, sec.Start-1)
		}
	}
	starts = append(starts, len(lines))
	var text strings.Builder
	var omitted []LineRange
	for i, start := range starts[:len(starts)-1] {
		end := starts[i+1]
		share := (limit - text.Len()) / (len(starts) - 1 - i)
		for start < end && len(numbered[start]) <= share {
			text.WriteString(numbered[start])
			share -= len(numbered[start])
			start++
		}
		if start < end {
			omitted = append(omitted, LineRange{start + 1, end})
		}
	}
	return header + text.String(), omitted
}

func (claims ClaimMap) dependencies() error {
	state := make([]int, len(claims))
	var path []int
	var visit func(int) error
	visit = func(i int) error {
		if i < 0 || i >= len(claims) {
			return fmt.Errorf("unknown dependency Claim %d", i+1)
		}
		if state[i] == 1 {
			cycle := append(path[slices.Index(path, i+1):], i+1)
			return fmt.Errorf("circular dependency %v (each claim requires the next). Keep necessary premises only. A converse, shared construction or mutual corroboration need not be a dependency", cycle)
		}
		if state[i] == 2 {
			return nil
		}
		state[i] = 1
		path = append(path, i+1)
		for _, id := range claims[i].DependsOn {
			if err := visit(id - 1); err != nil {
				return err
			}
		}
		path = path[:len(path)-1]
		state[i] = 2
		return nil
	}
	for i := range claims {
		if err := visit(i); err != nil {
			return err
		}
	}
	return nil
}

func (a *Artifact) argumentBrief() string {
	var b strings.Builder
	fmt.Fprintf(&b, "\nArgument (provisional): %s\nContributions: %s\n", a.Question, strings.Join(a.Contributions, "; "))
	for i, c := range a.Claims {
		var dependent []int
		for j, other := range a.Claims {
			if slices.Contains(other.DependsOn, i+1) {
				dependent = append(dependent, j+1)
			}
		}
		fmt.Fprintf(&b, "Claim %d: %s; dependent claims %v; independent support: %s\n", i+1, clip(c.Statement, 300), dependent, clip(strings.Join(c.Independent, "; "), 240))
	}
	return b.String()
}
