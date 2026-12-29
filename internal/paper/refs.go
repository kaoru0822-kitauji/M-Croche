package paper

import (
	"regexp"
	"strings"
)

var (
	entry    = regexp.MustCompile(`^(?:\[\w+\]|\d+\.\s|\\bibitem|@\w+\{)`)
	surname  = regexp.MustCompile(`^\p{Lu}(?:[\pL'’\-]+,\s+\p{Lu}|(?:\.|[\pL'’\-]+)\s+\p{Lu}[\pL'’\-]+[.,])`)
	year     = regexp.MustCompile(`\b(?:19|20)\d\d[a-z]?\b`)
	doi      = regexp.MustCompile(`(?i)10\.\d{4,9}/[^\s}]+`)
	arxiv    = regexp.MustCompile(`(?i)arxiv[:/]\s*(\d{4}\.\d{4,5})`)
	bibField = regexp.MustCompile(`(?i)\b(title|year|author)\s*=\s*(\{|"|\d+)`)
	bibStart = regexp.MustCompile(`^(?:\[\w+\]|\d+\.|\\bibitem(?:\[[^]]*\])?\{[^}]+\})\s*`)
	initial  = regexp.MustCompile(`(?:^|\band |\b\p{Lu}\. )\p{Lu}$`)
	sentence = regexp.MustCompile(`\.\s+(\p{Lu}[\pL\d\-]*[\s,:]|[“"])`)
)

// BibTeX braces group values and protect capitalization. Only the outer
// delimiter ends the field, even when a title contains nested groups.
func bibValue(text string) string {
	var value strings.Builder
	depth := 0
	for i := 1; i < len(text); i++ {
		switch text[i] {
		case '\\':
			if i+1 < len(text) {
				value.WriteString(text[i : i+2])
				i++
				continue
			}
		case '{':
			depth++
			continue
		case '}':
			if depth == 0 {
				return strings.TrimSpace(value.String())
			}
			depth--
			continue
		case '"':
			if text[0] == '"' && depth == 0 {
				return strings.TrimSpace(value.String())
			}
		}
		value.WriteByte(text[i])
	}
	return ""
}

func parseRef(line int, text string) Reference {
	r := Reference{Line: line, Text: text, DOI: strings.TrimRight(doi.FindString(text), ".,;\"'()[]")}
	for _, y := range year.FindAllString(doi.ReplaceAllString(arxiv.ReplaceAllString(text, ""), ""), -1) {
		r.Year = y[:4]
	}
	if m := arxiv.FindStringSubmatch(text); m != nil {
		r.Arxiv = m[1]
	}
	if strings.HasPrefix(text, "@") {
		for _, m := range bibField.FindAllStringSubmatchIndex(text, -1) {
			value := text[m[4]:m[5]]
			if value == "{" || value == `"` {
				value = bibValue(text[m[4]:])
			}
			switch strings.ToLower(text[m[2]:m[3]]) {
			case "title":
				r.Title = value
			case "author":
				r.Authors = value
			case "year":
				r.Year = value
			}
		}
		return r
	}
	body := bibStart.ReplaceAllString(text, "")
	if blocks := strings.Split(body, `\newblock`); len(blocks) > 1 {
		r.Authors = strings.TrimSpace(blocks[0])
		r.Title = strings.TrimSuffix(strings.TrimSpace(blocks[1]), ".")
		return r
	}
	for _, i := range sentence.FindAllStringIndex(body, -1) {
		// A leading given-name initial or an initial after a conjunction belongs to the author list.
		if initial.MatchString(body[:i[0]]) {
			continue
		}
		r.Authors = strings.TrimSpace(body[:i[0]])
		rest := strings.TrimSpace(body[i[0]+1:])
		r.Title, _, _ = strings.Cut(rest, ". ")
		if i := strings.LastIndex(r.Title, ", "); i >= 0 && year.MatchString(r.Title[i+2:]) {
			r.Title = r.Title[:i]
		}
		r.Title = strings.Trim(r.Title, " “”.\"")
		return r
	}
	r.Title = body
	return r
}

func (p *Bundle) references(sec Section) {
	var start int
	var text string
	flush := func() {
		if text != "" {
			p.References = append(p.References, parseRef(start, text))
			text = ""
		}
	}
	for i := sec.Start; i < sec.End; i++ {
		l := strings.TrimSpace(p.Lines[i])
		if l == "" || strings.HasPrefix(l, `\end{thebibliography}`) {
			flush()
			continue
		}
		if entry.MatchString(l) || surname.MatchString(l) && year.MatchString(text) {
			flush()
		}
		if text == "" {
			start = i + 1
		} else {
			text += " "
		}
		text += l
	}
	flush()
}
