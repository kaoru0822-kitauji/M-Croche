package paper

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Mila/Holmes/internal/store"
)

type Attachment struct {
	Name string `json:"name"`
	Text string `json:"text,omitempty"`
}
type Bundle struct {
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
}

var validID = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

func Load(dir string) (Bundle, error) {
	var p Bundle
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
			}
			return nil
		}
		if strings.HasPrefix(filepath.ToSlash(name), "code/") {
			return nil
		}
		switch strings.ToLower(filepath.Ext(name)) {
		case ".csv", ".xlsx":
			a := Attachment{Name: name}
			if strings.HasSuffix(strings.ToLower(name), ".csv") {
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				a.Text = string(data)
			}
			p.Attachments = append(p.Attachments, a)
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
	for _, ext := range []string{".tex", ".md", ".txt", ".pdf"} {
		path := filepath.Join(dir, "manuscript"+ext)
		b, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return p, err
		}
		if ext == ".pdf" {
			b, err = pdfText(path, b)
			if err != nil {
				return p, err
			}
		}
		if len(b) == 0 {
			return p, errors.New("empty manuscript")
		}
		p.Lines = strings.Split(strings.TrimSuffix(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n"), "\n")
		return p, nil
	}
	return p, fmt.Errorf("missing manuscript in %s", dir)
}

func pdfText(path string, data []byte) ([]byte, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	file := filepath.Join(cache, "holmes", fmt.Sprintf("%x.txt", sha256.Sum256(data)))
	b, err := os.ReadFile(file)
	if !errors.Is(err, fs.ErrNotExist) {
		return b, err
	}
	b, err = exec.Command("pdftotext", "-layout", path, "-").Output()
	if err != nil {
		return nil, err
	}
	return b, store.Write(file, b)
}
