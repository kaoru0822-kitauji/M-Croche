package paper

import (
	"fmt"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

type Section struct {
	Title string `json:"title"`
	Start int    `json:"start_line"`
	End   int    `json:"end_line"`
}
type Figure struct {
	ID      string `json:"id"`
	Path    string `json:"path"`
	Caption string `json:"caption"`
	Line    int    `json:"line_ref"`
	Page    int    `json:"page,omitempty"`
}
type Reference struct {
	Line    int    `json:"line_ref"`
	Text    string `json:"text"`
	Title   string `json:"title"`
	Authors string `json:"authors"`
	Year    string `json:"year"`
	DOI     string `json:"doi,omitempty"`
	Arxiv   string `json:"arxiv,omitempty"`
}

func htmlText(s string) string {
	for _, r := range [][2]string{
		{`(?is)<(script|style|head)\b[^>]*>.*?</(script|style|head)>`, ""},
		{`(?i)<h[1-6]\b[^>]*>`, "\n## "},
		{`(?i)<img[^>]*src=["']([^"']+)["'][^>]*>`, "\n![]($1)\n"},
		{`(?i)<math[^>]*alttext="([^"]+)"[^>]*>[\s\S]*?</math>`, " $1 "},
		{`(?i)</(p|h[1-6]|li|tr|figcaption|div)>|<br\s*/?>`, "\n"},
		{`(?i)</t[hd]>`, " | "},
		{`<[^>]*>`, ""},
	} {
		s = regexp.MustCompile(r[0]).ReplaceAllString(s, r[1])
	}
	return strings.TrimSpace(html.UnescapeString(s))
}

var (
	texHead     = regexp.MustCompile(`^\\(?:sub)*section\*?\s*(?:\[[^]]*\])?\s*\{((?:[^{}]|\{[^{}]*\})+)\}`)
	numbered    = regexp.MustCompile(`^(?:\d{1,2}|[IVXLCDM]+|[A-Z])(?:\.\d+)*\.? +[A-Z][^;!?]{2,96}$`)
	headingWord = regexp.MustCompile(`[[:alpha:]]{3}`)
	caps        = regexp.MustCompile(`^[A-Z][ A-Z-]{5,70}$`)
	caption     = regexp.MustCompile(`(?i)^(fig(?:ure)?\.?|table)\s+([A-Z]?\d+)[.:]\s+`)
	imageLink   = regexp.MustCompile(`!\[[^]]*\]\(([^)]+)\)|\\includegraphics(?:\[[^]]*\])?\{([^}]+)\}`)
	texCaption  = regexp.MustCompile(`\\caption\{(.+)\}`)
)

func heading(line string, following []string, pdf bool) string {
	line = strings.Trim(line, "*_ ")
	if !pdf && strings.HasPrefix(line, "#") {
		return strings.Trim(strings.TrimLeft(line, "#"), "*_ ")
	}
	if m := texHead.FindStringSubmatch(line); m != nil {
		return strings.TrimSpace(m[1])
	}
	compact := strings.ToLower(strings.ReplaceAll(line, " ", ""))
	if compact == "abstract" || abstractHeading.MatchString(line) {
		return "Abstract"
	}
	switch compact {
	case "references", "bibliography":
		return "References"
	case "appendix", "\\appendix":
		return "Appendix"
	case "introduction", "conclusion", "conclusions", "limitations", "methods", "results", "discussion", "acknowledgments", "acknowledgements", "impactstatement":
		return line
	}
	if strings.HasPrefix(line, `\begin{thebibliography}`) {
		return "References"
	}
	// A bare uppercase line is also common in tables and figure legends.
	// Require running text beneath it before inferring a section.
	if caps.MatchString(line) {
		for _, raw := range following {
			next := strings.TrimSpace(raw)
			if next == "" {
				continue
			}
			if len(strings.Fields(next)) > 1 && strings.IndexFunc(next, unicode.IsLower) >= 0 && !caption.MatchString(next) {
				return line
			}
			break
		}
		// Spaced small caps can also resemble a lettered appendix.
		return ""
	}
	if headingWord.MatchString(line) && numbered.MatchString(line) && !strings.HasSuffix(line, ".") && !strings.Contains(line, ",") {
		return line
	}
	return ""
}

var smallCaps = regexp.MustCompile(`\b([A-Z]) ([A-Z]{2,})\b`)

// HeadingText joins split small capitals without changing source anchors.
func HeadingText(title string) string {
	if strings.ToUpper(title) == title {
		return smallCaps.ReplaceAllString(title, "$1$2")
	}
	return title
}

func isReferences(title string) bool {
	title = strings.ToLower(title)
	return strings.HasSuffix(title, "references") || strings.HasSuffix(title, "bibliography")
}

func (p *Bundle) index(text, dir string) error {
	var page int
	var img string
	var imgLine int
	table := false
	seen := map[string]bool{}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	for i, raw := range lines {
		// pdftotext emits page breaks at column 0; embedded 0x0c bytes inside
		// PDF figure font streams are glyph codes, not page boundaries.
		page += len(raw) - len(strings.TrimLeft(raw, "\f"))
		line := strings.TrimSpace(raw)
		n := len(p.Lines) + 1
		title := heading(line, lines[i+1:], p.Parser == "pdftotext")
		// An initial after a wrapped list of names continues the same entry.
		if i > 0 && strings.HasSuffix(p.Lines[i-1], ",") && numbered.MatchString(line) {
			title = ""
		}
		// Do not infer headings from numbered entries or wrapped titles in a bibliography.
		if i := len(p.Sections); i > 0 && isReferences(p.Sections[i-1].Title) && !isReferences(title) && !strings.HasPrefix(line, "#") && !texHead.MatchString(line) && !strings.HasPrefix(strings.ToLower(title), "appendix") {
			title = ""
		}
		if title != "" {
			if i := len(p.Sections); i > 0 && p.Sections[i-1].End == 0 {
				p.Sections[i-1].End = n - 1
			}
			p.Sections = append(p.Sections, Section{Title: title, Start: n})
			if p.Parser == "pdftotext" {
				line = "## " + line
			}
		}
		if p.Parser == "tex" && strings.Contains(line, `\end{abstract}`) && len(p.Sections) > 0 {
			p.Sections[len(p.Sections)-1].End = n
		}
		if p.Parser == "tex" {
			p.Lines = append(p.Lines, raw)
		} else {
			p.Lines = append(p.Lines, line)
		}
		if strings.HasPrefix(line, `\begin{table`) {
			table = true
		}
		if strings.HasPrefix(line, `\end{table`) {
			table = false
		}
		if m := imageLink.FindStringSubmatch(line); m != nil {
			img = strings.TrimSpace(m[1] + m[2])
			imgLine = n
			if filepath.Ext(img) == "" {
				img += ".png"
			}
		}
		var id string
		if m := caption.FindStringSubmatch(strings.TrimLeft(line, "* ")); m != nil {
			id = "fig" + m[2]
			if strings.EqualFold(m[1], "table") {
				id = "table" + m[2]
			}
		} else if m := texCaption.FindStringSubmatch(line); m != nil {
			id = fmt.Sprintf("fig%d", len(p.Figures)+1)
			if table {
				id = fmt.Sprintf("table%d", len(p.Tables)+1)
			}
		} else if imgLine == n && strings.HasPrefix(line, "![") && !strings.HasPrefix(line, "![]") {
			id = fmt.Sprintf("fig%d", len(p.Figures)+1)
		} else {
			continue
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		f := Figure{ID: id, Caption: line, Line: n}
		if p.Parser == "pdftotext" {
			f.Page = page + 1
		}
		if n-imgLine <= 5 && filepath.IsLocal(img) {
			path := filepath.Join(dir, img)
			// The code subtree may contain links skipped by paper.Load.
			if !strings.HasPrefix(filepath.Clean(img), "code/") {
				if info, e := os.Lstat(path); e == nil && info.Mode().IsRegular() {
					f.Path = path
				}
			}
		}
		img = ""
		if strings.HasPrefix(id, "table") {
			p.Tables = append(p.Tables, f)
		} else {
			p.Figures = append(p.Figures, f)
		}
	}
	if p.PageCount == 0 && p.Parser == "pdftotext" {
		p.PageCount = page + 1
	}
	if len(p.Sections) == 0 {
		p.Sections = []Section{{Title: "Document", Start: 1}}
	}
	if last := &p.Sections[len(p.Sections)-1]; last.End == 0 {
		last.End = len(p.Lines)
	}
	for _, sec := range p.Sections {
		if isReferences(sec.Title) {
			p.references(sec)
		}
	}
	return nil
}
