package paper

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Mila/M-Croche/internal/store"
)

func (p *Bundle) loadPDF(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	base := filepath.Join(cache, "m-croche", "papers", fmt.Sprintf("%x", sha256.Sum256(data)))
	p.PageCount = pdfPageCount(data)
	p.HiddenText = ScanHiddenText(data)
	if p.Parser == "tex" {
		p.PDFDir = base
		return "", store.Write(filepath.Join(base, "input.pdf"), data)
	}
	text, dir, parser, err := parsePDF(path, base, data)
	p.PDFDir, p.Parser = dir, parser
	return text, err
}

// Converters see a private copy. Never let a converter create sidecars in a submission.
func parsePDF(path, base string, data []byte) (string, string, string, error) {
	var err error
	names := []string{"pymupdf4llm", "marker", "mineru", "pdftotext"}
	if name := os.Getenv("MCROCHE_PDF_PARSER"); name != "" {
		switch name {
		case "marker", "mineru", "pymupdf4llm", "pdftotext":
			names = []string{name, "pdftotext"}
		default:
			return "", "", "", errors.New("unknown MCROCHE_PDF_PARSER")
		}
	}
	for _, name := range names {
		dir := filepath.Join(base, name)
		file := filepath.Join(dir, "document.md")
		if raw, e := os.ReadFile(file); e == nil {
			return string(raw), dir, name, nil
		} else if !errors.Is(e, fs.ErrNotExist) {
			return "", "", "", e
		}
		if err = os.MkdirAll(base, 0700); err != nil {
			return "", "", "", err
		}
		tmp, e := os.MkdirTemp(base, "parse-")
		if e != nil {
			return "", "", "", e
		}
		defer os.RemoveAll(tmp)
		if e = store.Write(filepath.Join(tmp, "input.pdf"), data); e != nil {
			return "", "", "", e
		}
		var raw []byte
		raw, err = convert(tmp, name)
		if err != nil {
			continue
		}
		if strings.TrimSpace(string(raw)) == "" {
			err = errors.New("empty PDF conversion")
			continue
		}
		if err = store.Write(filepath.Join(tmp, "document.md"), raw); err != nil {
			return "", "", "", err
		}
		if err = os.Rename(tmp, dir); err != nil {
			if b, e := os.ReadFile(file); e == nil {
				return string(b), dir, name, nil
			}
			return "", "", "", err
		}
		return string(raw), dir, name, nil
	}
	return "", "", "", fmt.Errorf("parse %s: %w", path, err)
}

func convert(dir, name string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	var cmd *exec.Cmd
	switch name {
	case "pymupdf4llm":
		cmd = exec.CommandContext(ctx, "python3", "-I", "-c", `import pathlib,pymupdf4llm
pathlib.Path("out.md").write_text(pymupdf4llm.to_markdown("input.pdf",write_images=True,image_path="figures",image_format="png"),encoding="utf8")`)
	case "marker":
		cmd = exec.CommandContext(ctx, "marker_single", "input.pdf", "--output_dir", ".", "--output_format", "markdown")
	case "mineru":
		cmd = exec.CommandContext(ctx, "mineru", "-p", "input.pdf", "-o", ".")
	default:
		cmd = exec.CommandContext(ctx, "pdftotext", "-enc", "UTF-8", "input.pdf", "-")
	}
	cmd.Dir = dir
	if name == "pdftotext" {
		return cmd.Output()
	}
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	var md string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() && filepath.Ext(path) == ".md" {
			md = path
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if md == "" {
		return nil, errors.New("converter produced no markdown")
	}
	data, err := os.ReadFile(md)
	prefix, _ := filepath.Rel(dir, filepath.Dir(md))
	if prefix != "." {
		data = []byte(rebaseImages(string(data), filepath.ToSlash(prefix)))
	}
	return data, err
}

var imageTarget = regexp.MustCompile(`!\[[^\]\n]*\]\([ \t]*<?[^\s)>]+`)
var absoluteTarget = regexp.MustCompile(`^(?:[a-zA-Z][a-zA-Z0-9+.\-]*:|/|#|\?)`)

// Converter paths are relative to the nested Markdown file, not the cache root.
func rebaseImages(markdown, prefix string) string {
	return imageTarget.ReplaceAllStringFunc(markdown, func(match string) string {
		i := strings.Index(match, "](") + 2
		target := strings.TrimLeft(match[i:], " \t<")
		if absoluteTarget.MatchString(target) {
			return match
		}
		return match[:len(match)-len(target)] + prefix + "/" + target
	})
}

// PNGPath locates an extracted image or the page cache without rendering.
func (f Figure) PNGPath(dir string) string {
	if f.Path != "" || dir == "" || f.Page < 1 {
		return f.Path
	}
	return pagePath(dir, f.Page)
}

const pageScale = "1600"

func pagePath(dir string, page int) string {
	return filepath.Join(dir, "figures", fmt.Sprintf("page-%d-%s.png", page, pageScale))
}

var rendering sync.Map

// PagePNG renders a 1-based PDF page once, even for concurrent inspections.
func PagePNG(dir string, page int) (string, error) {
	if dir == "" || page < 1 {
		return "", errors.New("invalid page or PDF cache directory")
	}
	path := pagePath(dir, page)
	render := sync.OnceValues(func() (string, error) {
		return renderPage(dir, page, path)
	})
	current, loaded := rendering.LoadOrStore(path, render)
	if !loaded {
		defer rendering.Delete(path)
	}
	return current.(func() (string, error))()
}

func renderPage(dir string, page int, path string) (string, error) {
	if _, err := os.Stat(path); err == nil {
		return path, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	n := fmt.Sprint(page)
	cmd := exec.CommandContext(ctx, "pdftoppm", "-png", "-f", n, "-l", n, "-singlefile", "-scale-to", pageScale, filepath.Join(dir, "input.pdf"))
	b, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return path, store.Write(path, b)
}
