package review

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Mila/Holmes/internal/graph"
	"github.com/Mila/Holmes/internal/harness"
	"github.com/Mila/Holmes/internal/llm"
	"github.com/Mila/Holmes/internal/paper"
	"github.com/Mila/Holmes/internal/sandbox"
)

type session struct {
	redact                                 func(string) string
	priors                                 map[string][]string
	p                                      paper.Bundle
	graph                                  *graph.Graph
	results                                map[string]harness.Output
	files                                  map[string]string
	python, vision, verifier, leanVerified bool
}

func (s session) allowed(name string) bool {
	switch name {
	case "run_lean":
		_, err := exec.LookPath("lean")
		return s.python && s.verifier && err == nil
	case "run_python":
		return s.python
	case "inspect_figure":
		return s.vision && len(s.p.Figures)+len(s.p.Tables) > 0
	case "read_section", "read_lines", "search_text":
		return true
	case "fetch_prior_work":
		return len(s.priors) > 0
	case "query_graph", "run_check":
		return !s.verifier
	}
	return false
}

func (s session) tools() json.RawMessage {
	var tools []any
	add := func(name, desc, fields string, required ...string) {
		if !s.allowed(name) {
			return
		}
		props := map[string]any{}
		for _, f := range strings.Fields(fields) {
			kind := "string"
			if f == "start" || f == "end" || f == "timeout_sec" {
				kind = "integer"
			}
			props[f] = map[string]string{"type": kind}
		}
		args := map[string]any{"type": "object", "properties": props}
		if len(required) > 0 {
			args["required"] = required
		}
		tools = append(tools, map[string]any{"type": "function", "function": map[string]any{"name": name, "description": desc, "parameters": args}})
	}
	add("read_section", "Read a section by outline title. Continue with read_lines if clipped.", "title", "title")
	add("read_lines", "Read numbered lines inclusive. Omit file for manuscript or use inventory path.", "file start end")
	add("search_text", "Find literal text. Omit file for manuscript. Optional start line.", "q file start", "q")
	add("inspect_figure", "Inspect the PNG for a figure or table by inventory ID.", "id", "id")
	add("run_lean", "Check Lean source in isolation. Compare the statement and assumptions with the original in claim_fidelity.", "code", "code")
	add("run_python", "Python 3 stdlib and host SymPy when installed, read-only files as listed, no network. Print reproducible checks. Timeout 1-10 seconds.", "code timeout_sec", "code")
	add("query_graph", "Search available prior work.", "q", "q")
	add("fetch_prior_work", "Read prior text by dossier source id. Optional start, end and literal q.", "id start end q", "id")
	add("run_check", "Read the result of a listed automated check.", "id", "id")
	b, _ := json.Marshal(tools)
	return b
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "\n[clipped]"
}

func (s session) lines(file, q string, start, end int) (string, error) {
	lines := s.p.Lines
	if file != "" && file != "manuscript" {
		text, ok := s.files[file]
		if !ok || !utf8.ValidString(text) {
			return "", errors.New("unknown or binary file")
		}
		lines = strings.Split(text, "\n")
	}
	var b strings.Builder
	for n := max(1, start); n <= len(lines) && (end <= 0 || n <= end); n++ {
		if q == "" || strings.Contains(strings.ToLower(lines[n-1]), strings.ToLower(q)) {
			fmt.Fprintf(&b, "%d: %s\n", n, lines[n-1])
			if b.Len() > 8000 {
				break
			}
		}
	}
	return clip(b.String(), 8000), nil
}

func (s session) tool(ctx context.Context, c llm.Call) (string, []byte, error) {
	var arg struct {
		ID, Title, File, Q, Code string
		Start, End               int
		Timeout                  int `json:"timeout_sec"`
	}
	name := c.Function.Name
	if !s.allowed(name) {
		return "", nil, errors.New("tool unavailable")
	}
	if err := json.Unmarshal([]byte(c.Function.Arguments), &arg); err != nil {
		return "", nil, err
	}
	var v any
	switch name {
	case "fetch_prior_work":
		lines, ok := s.priors[arg.ID]
		if !ok {
			return "", nil, errors.New("prior outside selected sources")
		}
		s.p.Lines = lines
		text, err := s.lines("", arg.Q, arg.Start, arg.End)
		return text, nil, err
	case "query_graph":
		v = s.graph.Query(s.p.Date, arg.Q)
	case "run_check":
		result, ok := s.results[arg.ID]
		if !ok {
			return "", nil, errors.New("unknown check")
		}
		v = result
	case "read_section":
		for _, sec := range s.p.Sections {
			if strings.EqualFold(sec.Title, arg.Title) {
				text, err := s.lines("", "", sec.Start, sec.End)
				return text, nil, err
			}
		}
		return "", nil, errors.New("use an exact section title")
	case "read_lines", "search_text":
		text, err := s.lines(arg.File, arg.Q, arg.Start, arg.End)
		return text, nil, err
	case "run_lean":
		b, err := sandbox.RunLean(ctx, arg.Code)
		return clip(string(b), 8000), nil, err
	case "run_python":
		b, err := sandbox.RunPython(ctx, s.files, arg.Code, arg.Timeout)
		return clip(string(b), 8000), nil, err
	case "inspect_figure":
		for _, f := range slices.Concat(s.p.Figures, s.p.Tables) {
			if f.ID != arg.ID || f.Path == "" {
				continue
			}
			info, err := os.Stat(f.Path)
			if err != nil || info.Size() > 6<<20 {
				break
			}
			b, err := os.ReadFile(f.Path)
			if err != nil {
				break
			}
			if _, err := png.DecodeConfig(bytes.NewReader(b)); err != nil {
				break
			}
			return f.Caption, b, nil
		}
		return "", nil, errors.New("PNG unavailable")
	}
	b, err := json.Marshal(v)
	return clip(string(b), 8000), nil, err
}

func (s session) brief() string {
	var b strings.Builder
	p := s.p
	fmt.Fprintf(&b, "%s (%s, %s). Rules %v. %d lines, %d references.\n", p.Title, p.Date, p.Venue, p.Rules, len(p.Lines), len(p.References))
	start, end := 1, 12
	for _, sec := range p.Sections {
		if strings.EqualFold(sec.Title, "abstract") {
			start, end = sec.Start, sec.End
			break
		}
	}
	abstract, _ := s.lines("", "", start, end)
	b.WriteString(clip(abstract, 2200))
	b.WriteString("\nSections\n")
	for i, sec := range p.Sections {
		if i == 50 && len(p.Sections) > 60 {
			b.WriteString("...\n")
		}
		if i < 50 || i >= len(p.Sections)-10 {
			fmt.Fprintf(&b, "%d-%d %s\n", sec.Start, sec.End, clip(sec.Title, 100))
		}
	}
	var files strings.Builder
	for _, name := range slices.Sorted(maps.Keys(s.files)) {
		data := s.files[name]
		fmt.Fprintf(&files, "%s (%d bytes, %d lines)\n", name, len(data), len(strings.Split(strings.TrimSuffix(data, "\n"), "\n")))
	}
	fmt.Fprintf(&b, "Files\n%s", clip(files.String(), 3000))
	var figures strings.Builder
	for _, f := range slices.Concat(p.Figures, p.Tables) {
		fmt.Fprintf(&figures, "%s L%d %s\n", f.ID, f.Line, clip(f.Caption, 120))
	}
	fmt.Fprintf(&b, "Figures and tables\n%s", clip(figures.String(), 2500))
	checks, _ := json.Marshal(s.results)
	fmt.Fprintf(&b, "Automated checks %s", clip(string(checks), 3000))
	return clip(b.String(), 20000)
}
