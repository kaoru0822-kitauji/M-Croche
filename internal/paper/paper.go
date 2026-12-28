package paper

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Mila/Holmes/internal/store"
)

type Attachment struct {
	Data []byte `json:"-"`
	Name string `json:"name"`
	Text string `json:"text,omitempty"`
}
type Bundle struct {
	Sections   []Section   `json:"sections"`
	Figures    []Figure    `json:"figures"`
	Tables     []Figure    `json:"tables"`
	References []Reference `json:"references"`
	Parser     string      `json:"parser"`

	Authors      []string     `json:"authors,omitempty"`
	Institutions []string     `json:"institutions,omitempty"`
	ID           string       `json:"id"`
	Title        string       `json:"title"`
	Date         string       `json:"submission_date"`
	Venue        string       `json:"venue"`
	Rules        []string     `json:"venue_rules,omitempty"`
	Lines        []string     `json:"paper_lines"`
	Attachments  []Attachment `json:"attachments"`
	CodeDir      string       `json:"code_dir,omitempty"`
	PDFDir       string       `json:"-"`
	PageCount    int          `json:"page_count,omitempty"`
	HiddenText   []HiddenSpan `json:"hidden_text,omitempty"`
}

var validID = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

func Load(dir string) (Bundle, error) {
	var p Bundle
	var bib []string
	jsonBytes := 0
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 || strings.EqualFold(name, "labels.json") || strings.EqualFold(name, "ground_truth.json") {
			return errors.New("links and labels forbidden in paper input")
		}
		if d.IsDir() {
			if path == filepath.Join(dir, "code") {
				p.CodeDir = path
				return filepath.SkipDir
			}
			return nil
		}
		switch strings.ToLower(filepath.Ext(name)) {
		case ".bib", ".bbl":
			bib = append(bib, path)
		case ".csv", ".tsv", ".xlsx":
			a := Attachment{Name: name}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if strings.EqualFold(filepath.Ext(name), ".xlsx") {
				a.Data = data
			} else {
				a.Text = string(data)
			}
			p.Attachments = append(p.Attachments, a)
		case ".json", ".jsonl":
			if strings.EqualFold(name, "paper.json") {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if info.Size() > 4<<20 || jsonBytes+int(info.Size()) > 8<<20 {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			jsonBytes += len(data)
			p.Attachments = append(p.Attachments, Attachment{Name: name, Text: string(data)})
		}
		return nil
	})
	if err != nil {
		return p, err
	}
	// Only metadata may come from paper.json, never file references.
	var meta struct {
		Authors, Institutions []string
		ID, Title, Venue      string
		Date                  string   `json:"submission_date"`
		Rules                 []string `json:"venue_rules"`
	}
	if err := store.Read(filepath.Join(dir, "paper.json"), &meta); err != nil {
		return p, err
	}
	p.Authors, p.Institutions = meta.Authors, meta.Institutions
	p.ID, p.Title, p.Venue, p.Date, p.Rules = meta.ID, meta.Title, meta.Venue, meta.Date, meta.Rules
	if _, err := time.Parse(time.DateOnly, p.Date); err != nil || !validID.MatchString(p.ID) {
		return p, errors.New("invalid paper id or submission date")
	}
	for _, ext := range []string{".tex", ".html", ".md", ".txt", ".pdf"} {
		path := filepath.Join(dir, "manuscript"+ext)
		b, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return p, err
		}
		p.Parser = ext[1:]
		text := strings.ReplaceAll(string(b), "\r\n", "\n")
		images := dir
		if ext == ".pdf" {
			text, images, p.Parser, err = parsePDF(path, b)
			if err != nil {
				return p, err
			}
			p.PDFDir = images
			p.PageCount = pdfPageCount(b)
			p.HiddenText = ScanHiddenText(b)
		}
		if ext == ".html" {
			text = htmlText(text)
		}
		if strings.TrimSpace(text) == "" {
			return p, errors.New("empty manuscript")
		}
		if ext == ".tex" && !strings.Contains(text, "\\bibitem") {
			for _, file := range bib {
				if filepath.Ext(file) == ".bbl" {
					bib = []string{file}
					break
				}
			}
			for _, file := range bib {
				data, err := os.ReadFile(file)
				if err != nil {
					return p, err
				}
				text += "\n## References\n" + string(data)
			}
		}
		if err := p.index(text, images); err != nil {
			return p, err
		}
		if ext == ".pdf" {
			if len(p.HiddenText) > 0 {
				p.stripHiddenText()
			}
			// Publish the normalized document separately from the immutable converter output.
			if err := store.Write(filepath.Join(images, "manuscript.md"), []byte(strings.Join(p.Lines, "\n")+"\n")); err != nil {
				return p, err
			}
		}
		return p, nil
	}
	return p, fmt.Errorf("missing manuscript in %s", dir)
}
