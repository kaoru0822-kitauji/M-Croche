package graph

import (
	"crypto/sha256"
	"encoding/xml"
	"fmt"
	"html"
	"regexp"
	"slices"
	"strings"
)

var tags = regexp.MustCompile(`</?[a-zA-Z][^>]*>`)
var sentence = regexp.MustCompile(`([.!?]) ([[:upper:]])`)

func plain(s string) string {
	return html.UnescapeString(tags.ReplaceAllString(s, " "))
}

func abstract(index map[string][]int) (string, error) {
	type token struct {
		pos  int
		word string
	}
	var tokens []token
	for word, positions := range index {
		for _, p := range positions {
			tokens = append(tokens, token{p, word})
		}
	}
	slices.SortFunc(tokens, func(a, b token) int { return a.pos - b.pos })
	words := make([]string, len(tokens))
	for i, t := range tokens {
		if t.pos < 0 || i > 0 && tokens[i-1].pos == t.pos {
			return "", fmt.Errorf("invalid OpenAlex abstract position %d", t.pos)
		}
		words[i] = t.word
	}
	return strings.Join(words, " "), nil
}

func arxivWorks(raw []byte, asOf string, add func(Node, string)) error {
	var feed struct {
		XMLName xml.Name `xml:"feed"`
		Entries []struct {
			ID        string   `xml:"id"`
			Title     string   `xml:"title"`
			Published string   `xml:"published"`
			Updated   string   `xml:"updated"`
			Summary   string   `xml:"summary"`
			Authors   []string `xml:"author>name"`
			DOI       string   `xml:"doi"`
		} `xml:"entry"`
	}
	if err := xml.Unmarshal(raw, &feed); err != nil {
		return err
	}
	for _, e := range feed.Entries {
		if e.Title == "Error" {
			return fmt.Errorf("arXiv query: %s", e.Summary)
		}
		// Atom supplies the latest revision's abstract, even for an older submission.
		updated, _, _ := strings.Cut(e.Updated, "T")
		if e.Updated != "" && (!valid(updated) || updated >= asOf) {
			continue
		}
		id, ok := strings.CutPrefix(e.ID, "http://arxiv.org/abs/")
		if !ok {
			id, ok = strings.CutPrefix(e.ID, "https://arxiv.org/abs/")
		}
		if !ok {
			return fmt.Errorf("invalid arXiv entry id %q", e.ID)
		}
		published, _, _ := strings.Cut(e.Published, "T")
		add(Node{ID: "arXiv:" + id, DOI: e.DOI, SourceURL: e.ID, Title: e.Title, PubDate: published, Authors: e.Authors}, e.Summary)
	}
	return nil
}

func workText(n *Node, summary string) {
	n.Title = strings.Join(strings.Fields(n.Title), " ")
	n.Text = n.Title
	if summary = strings.Join(strings.Fields(summary), " "); summary != "" {
		n.Text += "\n" + sentence.ReplaceAllString(summary, "$1\n$2")
	}
	n.Hash = fmt.Sprintf("%x", sha256.Sum256([]byte(n.Text)))
}
