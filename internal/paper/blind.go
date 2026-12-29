package paper

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	abstractHeading = regexp.MustCompile(`(?i)^[#*_\s]*(?:\d+\.?\s+)?(?:abstract\b|\\begin\{abstract\})`)
	introHeading    = regexp.MustCompile(`(?i)^(?:(?:\d+(?:\.\d+)*|[IVXLCDM]+)\.?\s+)?(?:introduction|background|overview|preliminaries|motivation)\b`)
	bodyHeading     = regexp.MustCompile(`(?i)^\d+(?:\.\d+)*\.?\s+\pL`)
)

// AbstractRange returns the 1-based opening passage used for blinding and review.
func (p Bundle) AbstractRange() (start, end int) {
	var intro, numbered int
	for _, sec := range p.Sections {
		if abstractHeading.MatchString(sec.Title) {
			return sec.Start, sec.End
		}
		if intro == 0 && introHeading.MatchString(HeadingText(sec.Title)) {
			intro = sec.Start
		}
		if numbered == 0 && bodyHeading.MatchString(sec.Title) {
			numbered = sec.Start
		}
	}
	body := intro
	if body == 0 {
		body = numbered
	}
	if body == 0 {
		return 0, 0
	}
	// The longest opening paragraph separates prose from short metadata
	// blocks. A lone word is a label, not a paragraph. Numbered affiliations
	// can also appear in the section index.
	first, words, best := 1, 0, 1
	for i, line := range p.Lines[:body-1] {
		if line == "" || strings.EqualFold(line, p.Title) || strings.HasPrefix(line, "[redacted]") {
			first, words = i+2, 0
			continue
		}
		words += len(strings.Fields(line))
		if words > best {
			start, end, best = first, i+1, words
		}
	}
	return start, end
}

// Blind keeps line coordinates stable for later evidence and rebuttal checks.
func (p Bundle) Blind() (Bundle, func(string) string) {
	var names []string
	for _, identity := range slices.Concat(p.Authors, p.Institutions) {
		if name := strings.TrimSpace(identity); name != "" {
			names = append(names, regexp.QuoteMeta(name))
		}
	}
	slices.SortFunc(names, func(a, b string) int { return len(b) - len(a) })
	redact := func(s string) string { return s }
	if len(names) > 0 {
		pattern := regexp.MustCompile("(?i)" + strings.Join(names, "|"))
		redact = func(s string) string {
			var b strings.Builder
			pos := 0
			for _, m := range pattern.FindAllStringIndex(s, -1) {
				before, _ := utf8.DecodeLastRuneInString(s[:m[0]])
				after, _ := utf8.DecodeRuneInString(s[m[1]:])
				if unicode.IsLetter(before) || unicode.IsNumber(before) || unicode.IsLetter(after) || unicode.IsNumber(after) {
					continue
				}
				b.WriteString(s[pos:m[0]])
				b.WriteString("[redacted]")
				pos = m[1]
			}
			if pos == 0 {
				return s
			}
			b.WriteString(s[pos:])
			return b.String()
		}
	}
	p.Authors, p.Institutions = nil, nil
	p.Title = redact(p.Title)
	p.Lines = slices.Clone(p.Lines)
	for i, line := range p.Lines {
		p.Lines[i] = redact(line)
	}
	p.Sections = slices.Clone(p.Sections)
	for i, sec := range p.Sections {
		p.Sections[i].Title = redact(sec.Title)
	}
	start, _ := p.AbstractRange()
	if start == 0 {
		start = 1
		if len(p.Sections) > 0 {
			start = p.Sections[0].Start
		}
		for i, line := range p.Lines {
			if abstractHeading.MatchString(line) {
				start = i + 1
				break
			}
		}
	}
	clear(p.Lines[:start-1])
	for len(p.Sections) > 0 && p.Sections[0].Start < start {
		p.Sections = p.Sections[1:]
	}
	scrub := func(items []Figure) []Figure {
		out := slices.Clone(items)
		for i, f := range out {
			out[i].Caption = redact(f.Caption)
		}
		return out
	}
	p.Figures, p.Tables = scrub(p.Figures), scrub(p.Tables)
	p.Rules = slices.Clone(p.Rules)
	for i, v := range p.Rules {
		p.Rules[i] = redact(v)
	}
	p.Attachments = slices.Clone(p.Attachments)
	for i, a := range p.Attachments {
		p.Attachments[i].Text = redact(a.Text)
		p.Attachments[i].Name = redact(a.Name)
	}
	p.References = slices.Clone(p.References)
	for i, r := range p.References {
		r.Text = redact(r.Text)
		r.Title = redact(r.Title)
		r.Authors = redact(r.Authors)
		p.References[i] = r
	}
	p.HiddenText = slices.Clone(p.HiddenText)
	for i, h := range p.HiddenText {
		h.Text = redact(h.Text)
		p.HiddenText[i] = h
	}
	return p, redact
}
