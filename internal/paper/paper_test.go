package paper

import (
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPaperBoundaries(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "code"), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("paper.json", `{"id":"abc","submission_date":"2025-01-01"}`)
	write("manuscript.md", "Summary")
	write("code/labels.py", "")
	write("code/private.csv", "")
	if err := os.Symlink("../manuscript.md", filepath.Join(root, "code/link")); err != nil {
		t.Fatal(err)
	}
	write("class_labels.csv", "class\na")
	p, err := Load(root)
	if err != nil || p.CodeDir == "" || len(p.Attachments) != 1 || p.Attachments[0].Name != "class_labels.csv" {
		t.Fatalf("%+v %v", p, err)
	}
	for _, name := range []string{"labels.json", "ground_truth.json"} {
		write(name, "{}")
		if _, err := Load(root); err == nil {
			t.Fatalf("accepted %s", name)
		}
		if err := os.Remove(filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStructuredSources(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	root := t.TempDir()
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("paper.json", `{"id":"abc","submission_date":"2024-04-02"}`)
	write("manuscript.pdf", "not a pdf")
	write("chart.png", "placeholder")
	write("manuscript.html", `<h2>Results</h2><p>A &amp; B</p><figure><img src="chart.png"><figcaption>Figure 1. Plot.</figcaption></figure><h2>References</h2><p>[1] Smith, J. Example of a test. Journal, 2020. arXiv:2001.01234</p><h2>Appendix</h2><p>More</p>`)
	p, err := Load(root)
	if err != nil || p.Parser != "html" || len(p.Sections) != 3 || p.Sections[0].End != p.Sections[1].Start-1 || len(p.Figures) != 1 || p.Figures[0].Path != filepath.Join(root, "chart.png") || len(p.References) != 1 || p.References[0].Title != "Example of a test" || p.References[0].Arxiv != "2001.01234" {
		t.Fatal(p, err)
	}
	write("manuscript.tex", `\section{Methods}
$k=1$
\includegraphics{chart}
\caption{Results}`)
	write("refs.bib", `@article{key,
 author={Foo and Bar}, title="Test case", year=2023, doi={10.4321/x}}`)
	p, err = Load(root)
	if err != nil || p.Parser != "tex" || len(p.Figures) != 1 || p.Figures[0].Line != 4 || len(p.References) != 1 || p.References[0].DOI != "10.4321/x" || p.References[0].Year != "2023" || p.References[0].Title != "Test case" {
		t.Fatal(p, err)
	}
	write("refs.bbl", `\begin{thebibliography}{9}
\bibitem{key} Foo, A.
\newblock A sample study.
\newblock Journal, 2022.
\end{thebibliography}`)
	p, err = Load(root)
	if err != nil || len(p.References) != 2 || p.References[0].Title != "A sample study" || p.References[0].Year != "2022" {
		t.Fatal(p.References, err)
	}
}

func TestFullPDF(t *testing.T) {
	for _, cmd := range []string{"pdftotext", "pdftoppm"} {
		if _, err := exec.LookPath(cmd); err != nil {
			t.Skip("requires Poppler")
		}
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("MCROCHE_PDF_PARSER", "pdftotext")
	p, err := Load("../../testdata/real_smoke/c")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Lines) < 500 || len(p.Sections) < 5 || len(p.Tables) < 2 || len(p.Figures) < 4 || len(p.References) < 10 || p.Sections[len(p.Sections)-1].End != len(p.Lines) {
		t.Fatal("incomplete extraction")
	}
	f := p.Figures[0]
	if f.Path != "" || f.Page < 1 {
		t.Fatal(f)
	}
	if _, err := os.Stat(f.PNGPath(p.PDFDir)); !os.IsNotExist(err) {
		t.Fatal("page rendered at load", err)
	}
	path, err := PagePNG(p.PDFDir, f.Page)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if cfg, err := png.DecodeConfig(file); err != nil || max(cfg.Width, cfg.Height) != 1600 {
		t.Fatal(cfg, err)
	}
}

func TestNestedConverterImages(t *testing.T) {
	unchanged := `[paper](https://example.org/full) [next](section.md)
![a](http://example.org/x.png) ![b](https://example.org/y.jpg)
![c](data:image/png;base64,xyz) ![d](/absolute.png) ![e](//host/img)
![f](#figure) ![g](HTTPS://example.org/plot.png)`
	in := `![plot](figures/plot.png "title") ![alt](<images/a b.png>)` + unchanged
	want := `![plot](out/auto/figures/plot.png "title") ![alt](<out/auto/images/a b.png>)` + unchanged
	if got := rebaseImages(in, "out/auto"); got != want {
		t.Fatalf("got %q", got)
	}
}

func TestEmbeddedFormFeedNotPageBreak(t *testing.T) {
	dir := t.TempDir()
	// Pre-populate cached page-2 PNG so index() must resolve the caption to page 2, not page 4.
	figDir := filepath.Join(dir, "figures")
	if err := os.MkdirAll(figDir, 0700); err != nil {
		t.Fatal(err)
	}
	want := pagePath(dir, 2)
	if err := os.WriteFile(want, []byte("png"), 0600); err != nil {
		t.Fatal(err)
	}
	text := "Page 1 text\n\x00a\x00\f\x00b\n\x00c\x00\f\n\fPage 2 header\nFigure 1: Embedded glyph test.\n"
	p := Bundle{Parser: "pdftotext"}
	if err := p.index(text, dir); err != nil {
		t.Fatal(err)
	}
	if len(p.Figures) != 1 || p.Figures[0].Page != 2 || p.Figures[0].PNGPath(dir) != want {
		t.Fatalf("expected page 2, got %+v", p.Figures)
	}
}

func TestBlindPreservesAnchors(t *testing.T) {
	p := Bundle{Authors: []string{"Name Here"}, Institutions: []string{"Lab One"}, Lines: []string{"unknown byline", "Abstract", "Study from Lab One by Name Here"}, Sections: []Section{{Title: "Byline", Start: 1}, {Title: "Abstract", Start: 2, End: 3}}, Tables: []Figure{{Caption: "Name Here"}}}
	b, redact := p.Blind()
	if b.Lines[0] != "" || b.Lines[2] != "Study from [redacted] by [redacted]" || b.Sections[0].Start != 2 || b.Tables[0].Caption != "[redacted]" || redact("LAB ONE") != "[redacted]" || len(b.Authors)+len(b.Institutions) > 0 {
		t.Fatal(b)
	}
	if p.Lines[0] != "unknown byline" || p.Tables[0].Caption != "Name Here" {
		t.Fatal("original mutated")
	}
}

func TestUppercaseTableRows(t *testing.T) {
	p := Bundle{Parser: "pdftotext"}
	if err := p.index("RESULTS\nWe measured throughput.\nA BCD XYZ\nABCD XY\n\n0.42\nQRS-TEST\nBase\n# Samples\nLee,\nJ. Title of work\n\nERROR ANALYSIS\nThe variance is large.", ""); err != nil {
		t.Fatal(err)
	}
	if len(p.Sections) != 2 || p.Sections[0].End != 12 || p.Sections[1].Title != "ERROR ANALYSIS" {
		t.Fatal(p.Sections)
	}
}

func TestMultiFileTeXWithPDF(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "tex", "parts"), 0700); err != nil {
		t.Fatal(err)
	}
	pdf := buildSyntheticPDF([]string{`BT /F1 10 Tf (Ordinary visible text in the companion document for this example.) Tj ET
BT 3 Tr (This is an invisible passage in the companion document.) Tj ET`}, nil)
	for name, text := range map[string]string{
		"paper.json":     `{"id":"paper","submission_date":"2024-04-02"}`,
		"manuscript.pdf": string(pdf),
		"manuscript.md":  "Lower priority",
		"fragment.tex":   `% \documentclass{article}`,
		"tex/main.tex": `\documentclass{article}
\begin{document}
\begin{abstract}A result at 95\% confidence.\end{abstract}
\maketitle
\input{parts/first} % \input{missing}
\end{document}`,
		"tex/parts/first.tex": `\section*{Methods}\label{sec:methods}
\include{details.tex}
\input{parts/more}`,
		"tex/parts/more.tex": "More results.",
		"tex/parts/details.tex": `\subsection*{Analysis}
$\sum_{i=1}^n x_i^2$ % discard
row \\% discard`,
		"tex/data.csv":        "private",
		"tex/parts/data.json": "{}",
		"tex/refs.bib":        `@article{study, title={Earlier work}, year={2022}}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if p.Parser != "tex" || len(p.Attachments) != 0 || len(p.References) != 1 || p.References[0].Title != "Earlier work" {
		t.Fatal(p.Parser, p.Attachments, p.References)
	}
	for i, want := range []string{"Abstract", "Methods", "Analysis"} {
		if len(p.Sections) <= i || p.Sections[i].Title != want {
			t.Fatal(p.Sections)
		}
	}
	if p.Sections[0].End != 3 || p.Lines[2] != `\begin{abstract}A result at 95\% confidence.\end{abstract}` || p.Lines[6] != `$\sum_{i=1}^n x_i^2$ % discard` || p.Lines[7] != `row \\% discard` || p.Lines[8] != `More results. % \input{missing}` {
		t.Fatal(p.Lines)
	}
	if p.PDFDir == "" || p.PageCount != 1 || len(p.HiddenText) != 1 || p.HiddenText[0].Reason != "invisible_render_mode" {
		t.Fatal(p.PDFDir, p.PageCount, p.HiddenText)
	}
	if staged, err := os.ReadFile(filepath.Join(p.PDFDir, "input.pdf")); err != nil || string(staged) != string(pdf) {
		t.Fatal("companion PDF not staged", err)
	}
}

func TestTeXSelectionAndBoundaries(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "paper")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("paper.json", `{"id":"paper","submission_date":"2024-04-02"}`)
	write("appendix.tex", "Appendix only.")
	write("z_main.tex", `\documentclass{article}
\begin{document}
\input{part}
\input{part}
\input{appendix}
\end{document}`)
	write("part.tex", "Reusable.")
	p, err := Load(dir)
	if err != nil || len(p.Lines) != 6 || p.Lines[2] != "Reusable." || p.Lines[3] != "Reusable." || p.Lines[4] != "Appendix only." {
		t.Fatal(p.Lines, err)
	}
	write("../outside.tex", "Outside.")
	write("part.tex", `\input{manuscript.tex}`)
	write("manuscript.tex", `\input{part}`)
	if _, err := Load(dir); err == nil {
		t.Error("accepted cyclic input")
	}
	raw := `\input{../outside}
\input{glyphtounicode}
\IfFileExists{local.tex}{\input{local.tex}}{}
  \url{a%20b} % raw`
	write("manuscript.tex", raw)
	p, err = Load(dir)
	if err != nil || strings.Join(p.Lines, "\n") != raw {
		t.Fatal(p.Lines, err)
	}
}

func TestNestedBibTeX(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"paper.json": `{"id":"paper","submission_date":"2024-04-02"}`,
		"manuscript.tex": `\setlength{\itemsep}{\bibitemsep}
\cite{first,second}`,
		"bibliography.bib": `@article{first,
 title = {{A protected title}},
 author = {{Research Group} and {Another Author}},
 year = {{2023}}}
@book{second, title = {A {Riemannian} metric for {nested {groups}}}, year = 2020}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	r := p.References
	if len(r) != 2 || r[0].Title != "A protected title" || r[0].Authors != "Research Group and Another Author" || r[0].Year != "2023" || r[1].Title != "A Riemannian metric for nested groups" || r[1].Year != "2020" {
		t.Fatal(r)
	}
}

func TestBlindHeaderAndBoundaries(t *testing.T) {
	for _, header := range []string{"**Abstract**", "0. Abstract", "Abstract—Summary", "1. Introduction"} {
		p := Bundle{Institutions: []string{"MIT", "ETH", "MIT Lab"}, Lines: []string{"byline", header, "Limitations of the method at MiT Lab and ETH", "MIT Study"}, Sections: []Section{{Title: header, Start: 2, End: 3}, {Title: "MIT Study", Start: 4, End: 4}}}
		b, _ := p.Blind()
		if b.Lines[0] != "" || b.Lines[2] != "Limitations of the method at [redacted] and [redacted]" || b.Sections[1].Title != "[redacted] Study" {
			t.Fatal(b)
		}
	}
}

func TestFailedTeXUsesCompanionPDF(t *testing.T) {
	if _, err := exec.LookPath("pdftotext"); err != nil {
		t.Skip("requires Poppler")
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CACHE_HOME", dir)
	t.Setenv("MCROCHE_PDF_PARSER", "pdftotext")
	data, err := os.ReadFile("../../testdata/real_smoke/c/manuscript.pdf")
	if err != nil {
		t.Fatal(err)
	}
	for file, b := range map[string][]byte{"manuscript.pdf": data, "manuscript.md": []byte("lower priority"), "paper.json": []byte(`{"id":"test","submission_date":"2024-01-01"}`), "main.tex": []byte(`\input{main}`)} {
		if err := os.WriteFile(filepath.Join(dir, file), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := Load(dir)
	if err != nil || p.Parser != "pdftotext" || p.PageCount == 0 {
		t.Fatal(p.Parser, err)
	}
}

func TestWrappedBibliography(t *testing.T) {
	var p Bundle
	if err := p.index("**Abstract**\nA study.\n__References__\nA. Vaswani.\nA Unified Method for WMT 2014. Conference, 2017. doi:10.1234/item\")]\nJane Doe. Another Study. Journal, 2018.", ""); err != nil {
		t.Fatal(err)
	}
	if len(p.Sections) != 2 || p.Sections[0].Title != "Abstract" || len(p.References) != 2 {
		t.Fatal(p.Sections, p.References)
	}
	r := p.References[0]
	if r.Title != "A Unified Method for WMT 2014" || r.Year != "2017" || r.DOI != "10.1234/item" || r.Authors != "A. Vaswani" {
		t.Fatal(r)
	}
}

func TestConclusionBoundary(t *testing.T) {
	for _, end := range []string{"Acknowledgments", "Acknowledgements", "Impact Statement"} {
		p := Bundle{Parser: "pdftotext"}
		if err := p.index("6. Conclusion\nOur result.\n"+end+"\nFunding.", t.TempDir()); err != nil {
			t.Fatal(err)
		}
		if len(p.Sections) != 2 || p.Sections[0].End != 2 {
			t.Fatal(p.Sections)
		}
	}
}
