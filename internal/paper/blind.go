package paper

import (
	"slices"
	"strings"
)

// Blind keeps line coordinates stable for later evidence and rebuttal checks.
func (p Bundle) Blind() (Bundle, func(string) string) {
	var pairs []string
	for _, identity := range slices.Concat(p.Authors, p.Institutions) {
		if identity = strings.TrimSpace(identity); identity != "" {
			for _, name := range []string{identity, strings.ToUpper(identity), strings.ToLower(identity)} {
				pairs = append(pairs, name, "[redacted]")
			}
		}
	}
	redact := strings.NewReplacer(pairs...).Replace
	p.Authors, p.Institutions = nil, nil
	p.Title = redact(p.Title)
	p.Lines = slices.Clone(p.Lines)
	for i, line := range p.Lines {
		p.Lines[i] = redact(line)
	}
	p.Sections = slices.Clone(p.Sections)
	for i, sec := range p.Sections {
		p.Sections[i].Title = redact(sec.Title)
		if strings.EqualFold(sec.Title, "abstract") {
			clear(p.Lines[:sec.Start-1])
			p.Sections = p.Sections[i:]
			break
		}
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
