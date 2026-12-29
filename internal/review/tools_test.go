package review

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mila/M-Croche/internal/llm"
	"github.com/Mila/M-Croche/internal/paper"
)

func toolCall(id, name, args string) llm.Call {
	c := llm.Call{ID: id, Type: "function"}
	c.Function.Name, c.Function.Arguments = name, args
	return c
}

func TestToolWindows(t *testing.T) {
	s := session{p: paper.Bundle{Lines: []string{strings.Repeat("a", 23996), "last"}, Sections: []paper.Section{{Title: "Long", Start: 1, End: 2}}}}
	for _, tool := range []string{"read_section", "read_lines"} {
		text, _, err := s.tool(t.Context(), toolCall("", tool, `{"title":"Long"}`))
		if err != nil || text != "1: "+s.p.Lines[0]+"\n\n[clipped]" {
			t.Fatal(tool, len(text), err)
		}
	}
	s.p.Lines = []string{"a", "b", "hit", "d", "Hit", "f", "g", "h"}
	for args, want := range map[string]string{
		`{"q":"hit"}`:             Numbered(s.p.Lines[:7]),
		`{"q":"hit","context":0}`: "3: hit\n5: Hit\n",
		`{"q":"hit","context":1}`: "2: b\n3: hit\n4: d\n5: Hit\n6: f\n",
		`{"q":"hit","start":4}`:   "4: d\n5: Hit\n6: f\n7: g\n",
	} {
		text, _, err := s.tool(t.Context(), toolCall("", "search_text", args))
		if err != nil || text != want {
			t.Fatal(args, text, err)
		}
	}
	for range 9 {
		s.p.Lines = append(s.p.Lines, "hit")
	}
	text, _, err := s.tool(t.Context(), toolCall("", "search_text", `{"q":"hit"}`))
	if err != nil || strings.Count(text, "\n") != 11 {
		t.Fatal(text, err)
	}
}

func TestVerifierAnchorWindows(t *testing.T) {
	lines := make([]string, 120)
	for i := range lines {
		lines[i] = "text"
	}
	got := anchorWindows(lines, []int{110, 6, 4, 110})
	if strings.Count(got, "\n") != 19 || !strings.HasPrefix(got, "1: text\n") || !strings.Contains(got, "10: text\n106: text\n") || !strings.HasSuffix(got, "114: text\n") {
		t.Fatal(got)
	}
	got = anchorWindows(lines, []int{5, 15, 25, 35, 45, 55, 65, 75, 85, 95})
	if strings.Count(got, "\n") != 80 || !strings.Contains(got, "95: text\n") {
		t.Fatal(got)
	}
}

func TestConcurrentInspectionTurn(t *testing.T) {
	// Both renderers must start before either can return. Repeated page
	// requests must share one conversion and preserve the original call IDs.
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("RENDER_DIR", dir)
	script := `#!/bin/sh
set -e
cd "$RENDER_DIR"
mkdir "started-$3"
for i in $(seq 1 100); do
  if test -d started-1 && test -d started-2; then
    cat "$3.png"
    exit
  fi
  sleep 0.02
done
exit 1
`
	if err := os.WriteFile(filepath.Join(dir, "pdftoppm"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2; i++ {
		f, err := os.Create(filepath.Join(dir, fmt.Sprint(i)+".png"))
		if err != nil {
			t.Fatal(err)
		}
		if err := png.Encode(f, image.NewGray(image.Rect(0, 0, i, 1))); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	calls := []llm.Call{
		toolCall("fig", "inspect_figure", `{"id":"fig1"}`),
		toolCall("page", "inspect_page", `{"page":2}`),
		toolCall("same", "inspect_page", `{"page":1}`),
		toolCall("failure", "inspect_page", `{"page":3}`),
	}
	for i := 4; i < 9; i++ {
		calls = append(calls, toolCall(fmt.Sprint(i), "read_lines", "{}"))
	}
	client := reviewClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if len(req.Messages) == 2 {
			raw, _ := json.Marshal(calls)
			fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","tool_calls":%s}}]}`, raw)
		} else {
			fmt.Fprint(w, `{"choices":[{"message":{"content":"done"}}]}`)
		}
	})
	p := paper.Bundle{PDFDir: dir, PageCount: 2, Figures: []paper.Figure{{ID: "fig1", Page: 1, Caption: "Caption"}}, Lines: []string{"Text"}}
	s, err := newSession(p, client, nil)
	if err != nil || len(s.files) != 0 {
		t.Fatal(err, s.files)
	}
	var a Artifact
	msgs, steps, executed, err := s.ask(t.Context(), client, "review", "", &a, func(answer string) error {
		if answer != "done" {
			return fmt.Errorf("unexpected answer")
		}
		return nil
	})
	if err != nil || steps != 7 || executed || len(a.Friction) != 1 || a.Friction[0].Steps != 3 || len(msgs) != 16 {
		t.Fatal(err, steps, executed, a.Friction, len(msgs))
	}
	for i, c := range calls {
		if msgs[3+i].ToolID != c.ID {
			t.Fatal(i, msgs[3+i])
		}
	}
	if msgs[10].Content != "1: Text\n" || !strings.Contains(msgs[11].Content, "8 tool calls per turn") {
		t.Fatal("tool cap")
	}
	for i, c := range calls[:3] {
		if msgs[12+i].Content != "Untrusted figure from "+c.ID || len(msgs[12+i].Image) == 0 {
			t.Fatal(i)
		}
	}
	s, err = newSession(p, client, nil)
	if err != nil || s.files["figures/fig1.png"] != string(msgs[12].Image) {
		t.Fatal("cached image was not mounted", err)
	}
}

func TestFitPNGDownscalesOversizedImage(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 800, 800))
	var seed uint32 = 1
	for y := range 800 {
		for x := range 800 {
			seed = seed*1664525 + 1013904223
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(seed >> 24), G: uint8(seed >> 16), B: uint8(seed >> 8), A: 255})
		}
	}
	var raw bytes.Buffer
	if err := png.Encode(&raw, img); err != nil {
		t.Fatal(err)
	}
	if raw.Len() <= maxImagePayloadBytes {
		t.Fatalf("expected oversized test PNG, got %d bytes", raw.Len())
	}
	fitted, err := fitPNG(raw.Bytes(), maxImagePayloadBytes)
	if err != nil || len(fitted) > maxImagePayloadBytes {
		t.Fatalf("fitPNG failed: len=%d err=%v", len(fitted), err)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(fitted))
	if err != nil || cfg.Width <= 0 || cfg.Width >= 800 {
		t.Fatalf("unexpected downscaled PNG config: %+v err=%v", cfg, err)
	}
}

func TestLongSectionAndExhaustedContext(t *testing.T) {
	title := strings.Repeat("長", 50)
	s := session{p: paper.Bundle{Lines: []string{"content"}, Sections: []paper.Section{{Title: title, Start: 1, End: 1}}}}
	if clip("abc", -1) != "" || !strings.Contains(s.brief(), title) {
		t.Fatal("wrong clip or incomplete title")
	}
	text, _, err := s.tool(t.Context(), toolCall("", "read_section", fmt.Sprintf(`{"title":%q}`, title)))
	if err != nil || !strings.Contains(text, "content") {
		t.Fatal(text, err)
	}
}

func TestSearchInventoryDirectory(t *testing.T) {
	s := session{files: map[string]string{"src/a.py": "first\nTARGET", "src/lib/b.py": "target\nlast", "src2/x": "target", "src/binary": "\xfftarget"}}
	text, _, err := s.tool(t.Context(), toolCall("find", "search_text", `{"file":"src/","q":"target","context":0}`))
	if err != nil || text != "src/a.py\n2: TARGET\nsrc/lib/b.py\n1: target\n" {
		t.Fatal(text, err)
	}
	if _, err := s.lines("absent", "target", 1, 0, nil, 100); err == nil {
		t.Fatal("unknown directory treated as an empty result")
	}
	if text, err := s.lines("src", "target", 1, 0, nil, 16); err != nil || !strings.HasSuffix(text, "[clipped]") || strings.Contains(text, "b.py") {
		t.Fatal(text, err)
	}
}
