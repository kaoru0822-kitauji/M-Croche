package review

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Mila/M-Croche/internal/graph"
	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/llm"
	"github.com/Mila/M-Croche/internal/paper"
	"github.com/Mila/M-Croche/internal/sandbox"
)

type session struct {
	l3Rules                                string
	fieldGraph                             bool
	synthesis                              bool
	executions                             map[string]execution
	budget                                 *Budget
	redact                                 func(string) string
	priors                                 map[string][]string
	p                                      paper.Bundle
	graph                                  *graph.Graph
	results                                map[string]harness.Output
	files                                  map[string]string
	python, vision, verifier, leanVerified bool
	rounds                                 int
}

func (s session) allowed(name string) bool {
	if s.synthesis {
		return name == "read_section" || name == "read_lines" || name == "search_text"
	}
	switch name {
	case "run_lean":
		_, err := exec.LookPath("lean")
		return s.python && s.verifier && err == nil
	case "run_python":
		return s.python
	case "inspect_figure":
		return s.vision && len(s.p.Figures)+len(s.p.Tables) > 0
	case "inspect_page":
		return s.vision && s.p.PDFDir != "" && s.p.PageCount > 0
	case "inspect_pdf_vectors":
		return s.p.PDFDir != "" && s.p.PageCount > 0 && (s.python || s.verifier)
	case "inspect_git_history":
		return sandbox.HasGit(s.p.CodeDir) && (s.python || s.verifier)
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
		if s.synthesis && name != "read_section" {
			fields = strings.ReplaceAll(fields, "file ", "")
			desc, _, _ = strings.Cut(desc, ". Omit file")
			desc += " in the numbered manuscript."
		}
		props := map[string]any{}
		for _, f := range strings.Fields(fields) {
			kind := "string"
			if f == "start" || f == "end" || f == "timeout_sec" || f == "page" || f == "context" {
				kind = "integer"
			}
			prop := map[string]any{"type": kind}
			if name == "fetch_prior_work" && f == "id" {
				prop["enum"] = slices.Sorted(maps.Keys(s.priors))
			}
			props[f] = prop
		}
		args := map[string]any{"type": "object", "properties": props}
		if len(required) > 0 {
			args["required"] = required
		}
		tools = append(tools, map[string]any{"type": "function", "function": map[string]any{"name": name, "description": desc, "parameters": args}})
	}
	add("read_section", "Read a section by outline title. Continue with read_lines if clipped.", "title", "title")
	add("read_lines", "Read numbered lines inclusive. Omit file for manuscript or use inventory path.", "file start end")
	add("search_text", "Find literal text. Omit file for the manuscript, or set file to an inventory file or directory path to search its text files recursively. Optional start line and context lines before/after each hit (default 2 for up to 10 hits, otherwise 0).", "q file start context", "q")
	add("inspect_figure", "Inspect the PNG for a figure or table by inventory ID.", "id", "id")
	add("inspect_page", "Render and inspect a 1-based PDF page as PNG for garbled formulas, proofs, or uncaptioned figures/tables.", "page", "page")
	add("inspect_pdf_vectors", "Extract vector plot curves, RGB colors, and axis gridlines from a 1-based PDF page. Stages full coordinates at pdf/page_<N>_vectors.json for run_python and returns a compact summary.", "page", "page")
	add("inspect_git_history", "Inspect read-only git history of the attached code repository. action: log, deleted, or show (with commit and optional path).", "action commit path", "action")
	add("run_lean", "Check Lean source in isolation. Compare the statement and assumptions with the original in claim_fidelity.", "code", "code")
	add("run_python", "Python 3 stdlib and host packages (e.g., SymPy/NumPy) when installed, read-only staged files (attachments, figures/*.png, code/*, and any pdf/page_*_vectors.json from inspect_pdf_vectors), no network. Print reproducible checks. Timeout 1-10 seconds.", "code timeout_sec", "code")
	add("query_graph", "Search the local graph. External abstracts are available via fetch_prior_work.", "q", "q")
	add("fetch_prior_work", "Read mounted prior text using an exact source ID including any version suffix. External sources contain title and abstract only. Optional start, end and literal q.", "id start end q", "id")
	add("run_check", "Read the result of a listed automated check.", "id", "id")
	b, _ := json.Marshal(tools)
	return b
}

func clip(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "\n[clipped]"
}

const readLimit = 24000
const maxToolCalls = 8

// Append inclusive ranges in manuscript order, merging overlapping windows.
func numberedWindows(lines []string, hits []int, radius, start, end, limit int) string {
	var b strings.Builder
	for _, hit := range hits {
		for n := max(start, hit-radius); n <= min(end, hit+radius); n++ {
			fmt.Fprintf(&b, "%d: %s\n", n, lines[n-1])
			if b.Len() > limit {
				return clip(b.String(), limit)
			}
		}
		start = hit + radius + 1
	}
	return b.String()
}

func (s session) lines(file, q string, start, end int, radius *int, limit int) (string, error) {
	lines := s.p.Lines
	if file != "" && file != "manuscript" {
		text, ok := s.files[file]
		if !ok && q != "" {
			return s.searchDirectory(file, q, start, end, radius, limit)
		}
		if !ok || !utf8.ValidString(text) {
			return "", fmt.Errorf("unknown or binary file %q; use an exact inventory path or omit file for the manuscript", file)
		}
		lines = strings.Split(text, "\n")
	}
	return lineWindow(lines, q, start, end, radius, limit)
}

// Directory searches stay within the staged inventory and share one output budget.
func (s session) searchDirectory(dir, q string, start, end int, radius *int, limit int) (string, error) {
	prefix := strings.TrimSuffix(dir, "/") + "/"
	var b strings.Builder
	found := false
	for _, name := range slices.Sorted(maps.Keys(s.files)) {
		if !strings.HasPrefix(name, prefix) || !utf8.ValidString(s.files[name]) {
			continue
		}
		found = true
		text, err := lineWindow(strings.Split(s.files[name], "\n"), q, start, end, radius, limit-b.Len())
		if err != nil {
			return "", err
		}
		if text != "" {
			fmt.Fprintf(&b, "%s\n%s", name, text)
			if b.Len() >= limit {
				break
			}
		}
	}
	if !found {
		return "", fmt.Errorf("no text file or directory %q in inventory; omit file for the manuscript", dir)
	}
	return clip(b.String(), limit), nil
}

func lineWindow(lines []string, q string, start, end int, radius *int, limit int) (string, error) {
	start = max(1, start)
	if end <= 0 || end > len(lines) {
		end = len(lines)
	}
	if start > end {
		return "", nil
	}
	if q == "" {
		return numberedWindows(lines, []int{start}, end-start, start, end, limit), nil
	}
	q = strings.ToLower(q)
	var hits []int
	for n := start; n <= end; n++ {
		if strings.Contains(strings.ToLower(lines[n-1]), q) {
			hits = append(hits, n)
		}
	}
	contextLines := 0
	if radius != nil {
		if *radius < 0 {
			return "", errors.New("context must be nonnegative")
		}
		contextLines = min(*radius, len(lines))
	} else if len(hits) <= 10 {
		contextLines = 2
	}
	return numberedWindows(lines, hits, contextLines, start, end, limit), nil
}

func (s session) tool(ctx context.Context, c llm.Call) (string, []byte, error) {
	var arg struct {
		ID, Title, File, Q, Code string
		Action, Commit, Path     string
		Start, End, Page         int
		Context                  *int
		Timeout                  int `json:"timeout_sec"`
	}
	name := c.Function.Name
	if !s.allowed(name) {
		return "", nil, errors.New("tool unavailable")
	}
	if err := json.Unmarshal([]byte(c.Function.Arguments), &arg); err != nil {
		return "", nil, err
	}
	if s.synthesis && arg.File != "" {
		return "", nil, errors.New("manuscript only")
	}
	var v any
	switch name {
	case "fetch_prior_work":
		lines, ok := s.priors[arg.ID]
		if !ok {
			return "", nil, fmt.Errorf("prior %q outside selected sources, use one of %q", arg.ID, slices.Sorted(maps.Keys(s.priors)))
		}
		s.p.Lines = lines
		text, err := s.lines("", arg.Q, arg.Start, arg.End, new(int), 8000)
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
				text, err := s.lines("", "", sec.Start, sec.End, nil, readLimit)
				return text, nil, err
			}
		}
		return "", nil, errors.New("use an exact section title")
	case "read_lines":
		text, err := s.lines(arg.File, "", arg.Start, arg.End, nil, readLimit)
		return text, nil, err
	case "search_text":
		if arg.Q == "" {
			return "", nil, errors.New("search text required")
		}
		text, err := s.lines(arg.File, arg.Q, arg.Start, arg.End, arg.Context, 8000)
		return text, nil, err
	case "run_lean":
		b, err := sandbox.RunLean(ctx, arg.Code)
		return clip(string(b), 8000), nil, err
	case "run_python":
		b, err := sandbox.RunPython(ctx, s.files, arg.Code, arg.Timeout)
		return clip(string(b), 8000), nil, err
	case "inspect_git_history":
		out, err := sandbox.GitHistory(ctx, s.p.CodeDir, arg.Action, arg.Commit, arg.Path)
		return clip(out, 8000), nil, err
	case "inspect_pdf_vectors":
		if arg.Page < 1 || arg.Page > s.p.PageCount {
			return "", nil, fmt.Errorf("page must be between 1 and %d", s.p.PageCount)
		}
		pv, err := paper.ExtractPageVectors(filepath.Join(s.p.PDFDir, "input.pdf"), arg.Page)
		if err != nil {
			return "", nil, err
		}
		stageName := fmt.Sprintf("pdf/page_%d_vectors.json", arg.Page)
		full, err := json.Marshal(pv)
		if err != nil {
			return "", nil, err
		}
		if len(full) <= 8<<20 {
			s.files[stageName] = string(full)
			pv.File = stageName
		}
		v = pv.Summary()
	case "inspect_page":
		if arg.Page < 1 || arg.Page > s.p.PageCount {
			return "", nil, fmt.Errorf("page must be between 1 and %d", s.p.PageCount)
		}
		path, err := paper.PagePNG(s.p.PDFDir, arg.Page)
		if err != nil {
			return "", nil, err
		}
		return inspectPNG(path, fmt.Sprintf("Page %d of %d", arg.Page, s.p.PageCount))
	case "inspect_figure":
		for _, f := range slices.Concat(s.p.Figures, s.p.Tables) {
			if f.ID != arg.ID {
				continue
			}
			path := f.Path
			if path == "" && f.Page > 0 {
				var err error
				path, err = paper.PagePNG(s.p.PDFDir, f.Page)
				if err != nil {
					return "", nil, err
				}
			}
			return inspectPNG(path, f.Caption)
		}
		return "", nil, errors.New("PNG unavailable")
	}
	b, err := json.Marshal(v)
	return clip(string(b), 8000), nil, err
}

const (
	maxImageFileBytes    = 16 << 20
	maxImagePayloadBytes = 1 << 20
	maxSessionImageBytes = 3 << 20
)

func shrinkHalf(src image.Image) *image.NRGBA {
	b := src.Bounds()
	w, h := max(1, b.Dx()/2), max(1, b.Dy()/2)
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		sy := b.Min.Y + y*2
		sy1 := min(sy+1, b.Max.Y-1)
		for x := range w {
			sx := b.Min.X + x*2
			sx1 := min(sx+1, b.Max.X-1)
			var r, g, bl, a uint32
			for _, p := range [4][2]int{{sx, sy}, {sx1, sy}, {sx, sy1}, {sx1, sy1}} {
				c := color.NRGBAModel.Convert(src.At(p[0], p[1])).(color.NRGBA)
				r += uint32(c.R)
				g += uint32(c.G)
				bl += uint32(c.B)
				a += uint32(c.A)
			}
			dst.SetNRGBA(x, y, color.NRGBA{R: uint8(r / 4), G: uint8(g / 4), B: uint8(bl / 4), A: uint8(a / 4)})
		}
	}
	return dst
}

func fitPNG(b []byte, limit int) ([]byte, error) {
	if _, err := png.DecodeConfig(bytes.NewReader(b)); err != nil {
		return nil, err
	}
	if len(b) <= limit {
		return b, nil
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	for range 4 {
		img = shrinkHalf(img)
		var buf bytes.Buffer
		if err := enc.Encode(&buf, img); err != nil {
			return nil, err
		}
		if buf.Len() <= limit {
			return buf.Bytes(), nil
		}
		b := img.Bounds()
		if b.Dx() <= 256 || b.Dy() <= 256 {
			break
		}
	}
	return nil, errors.New("PNG exceeds payload limit")
}

func inspectPNG(path, caption string) (string, []byte, error) {
	info, err := os.Stat(path)
	if err != nil || info.Size() > maxImageFileBytes {
		return "", nil, errors.New("PNG unavailable")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", nil, err
	}
	b, err = fitPNG(b, maxImagePayloadBytes)
	if err != nil {
		return "", nil, errors.New("PNG unavailable")
	}
	return caption, b, nil
}

func (s session) brief() string {
	var b strings.Builder
	p := s.p
	if p.PageCount > 0 {
		fmt.Fprintf(&b, "%s (%s). %d pages, %d lines, %d references.\n", p.Title, p.Date, p.PageCount, len(p.Lines), len(p.References))
	} else {
		fmt.Fprintf(&b, "%s (%s). %d lines, %d references.\n", p.Title, p.Date, len(p.Lines), len(p.References))
	}
	start, end := s.p.AbstractRange()
	if start == 0 {
		start, end = 1, 12
	}
	abstract, _ := s.lines("", "", start, end, nil, 2200)
	b.WriteString(abstract)
	b.WriteString("\nSections\n")
	for i, sec := range p.Sections {
		if i == 50 && len(p.Sections) > 60 {
			b.WriteString("...\n")
		}
		if i < 50 || i >= len(p.Sections)-10 {
			fmt.Fprintf(&b, "%d-%d %s\n", sec.Start, sec.End, sec.Title)
		}
	}
	var files strings.Builder
	for _, name := range slices.Sorted(maps.Keys(s.files)) {
		data := s.files[name]
		if !utf8.ValidString(data) {
			fmt.Fprintf(&files, "%s (%d bytes, binary; readable in run_python)\n", name, len(data))
		} else {
			fmt.Fprintf(&files, "%s (%d bytes, %d lines)\n", name, len(data), len(strings.Split(strings.TrimSuffix(data, "\n"), "\n")))
		}
	}
	fmt.Fprintf(&b, "Files\n%s", clip(files.String(), 3000))
	var figures strings.Builder
	for _, f := range slices.Concat(p.Figures, p.Tables) {
		if f.Page > 0 {
			fmt.Fprintf(&figures, "%s L%d p.%d %s\n", f.ID, f.Line, f.Page, clip(f.Caption, 120))
		} else {
			fmt.Fprintf(&figures, "%s L%d %s\n", f.ID, f.Line, clip(f.Caption, 120))
		}
	}
	fmt.Fprintf(&b, "Figures and tables\n%s", clip(figures.String(), 2500))
	checks, _ := json.Marshal(s.results)
	fmt.Fprintf(&b, "Automated checks %s", clip(string(checks), 3000))
	return clip(b.String(), 20000)
}

type toolResult struct {
	content string
	image   []byte
	err     error
	skipped bool
}

// Stage vectors before concurrent readers of the session's file map. The
// caller folds all results and conversation state in the original call order.
func (s session) runTools(ctx context.Context, calls []llm.Call, budget int) []toolResult {
	results := make([]toolResult, len(calls))
	run := func(i int) {
		r := &results[i]
		r.content, r.image, r.err = s.tool(ctx, calls[i])
	}
	for i, c := range calls {
		if i >= maxToolCalls || budget < 0 {
			results[i].skipped = true
		} else if c.Function.Name == "inspect_pdf_vectors" {
			run(i)
		}
	}
	var wg sync.WaitGroup
	for i, c := range calls {
		if results[i].skipped || c.Function.Name == "inspect_pdf_vectors" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			run(i)
		}()
	}
	wg.Wait()
	return results
}
