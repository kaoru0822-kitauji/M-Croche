package paper

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
)

var texInput = regexp.MustCompile(`\\\\|\\(?:input|include)\s*\{([^{}]+)\}`)

// The active include chain, unlike a visited set, permits repeated inputs.
func expandTeX(files fs.FS, text string, chain []string) (string, error) {
	var out strings.Builder
	pos := 0
	for _, m := range texInput.FindAllStringSubmatchIndex(text, -1) {
		if m[2] < 0 { // escaped backslash
			continue
		}
		name := strings.TrimSpace(text[m[2]:m[3]])
		if path.IsAbs(name) {
			continue
		}
		if path.Ext(name) == "" {
			name += ".tex"
		} else if !strings.EqualFold(path.Ext(name), ".tex") {
			continue
		}
		// Nested sources may use paths relative to their own directory
		// or to the main document's working directory.
		local, main := path.Dir(chain[len(chain)-1]), path.Dir(chain[0])
		file := path.Join(local, name)
		if !fs.ValidPath(file) {
			continue
		}
		src, err := fs.ReadFile(files, file)
		if errors.Is(err, fs.ErrNotExist) && local != main {
			file = path.Join(main, name)
			if !fs.ValidPath(file) {
				continue
			}
			src, err = fs.ReadFile(files, file)
		}
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if len(chain) >= 32 || slices.Contains(chain, file) {
			return "", fmt.Errorf("cyclic or too deeply nested TeX input %q", file)
		}
		expanded, err := expandTeX(files, string(src), append(chain, file))
		if err != nil {
			return "", err
		}
		out.WriteString(text[pos:m[0]])
		out.WriteString(strings.TrimSuffix(expanded, "\n"))
		pos = m[1]
	}
	if pos == 0 {
		return text, nil
	}
	out.WriteString(text[pos:])
	return out.String(), nil
}

func loadTeX(dir string, candidates, bib []string) (string, string, error) {
	if len(candidates) == 0 {
		return "", "", nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", "", err
	}
	defer root.Close()
	name := ""
	for _, entry := range []string{"manuscript.tex", "main.tex", "tex/manuscript.tex", "tex/main.tex"} {
		if slices.Contains(candidates, entry) {
			name = entry
			break
		}
	}
	if name == "" {
		var beginDoc string
		for _, cand := range candidates {
			b, err := fs.ReadFile(root.FS(), cand)
			if err != nil {
				continue
			}
			s := string(b)
			if strings.Contains(s, `\documentclass`) {
				name = cand
				break
			}
			if beginDoc == "" && strings.Contains(s, `\begin{document}`) {
				beginDoc = cand
			}
		}
		if name == "" {
			name = beginDoc
		}
		if name == "" {
			name = candidates[0]
		}
	}
	data, err := fs.ReadFile(root.FS(), name)
	if err != nil {
		return "", "", err
	}
	text, err := expandTeX(root.FS(), string(data), []string{name})
	if err != nil {
		return "", "", err
	}
	if strings.TrimSpace(text) == "" {
		return "", "", errors.New("empty TeX manuscript")
	}
	var out strings.Builder
	out.WriteString(text)
	for _, file := range bib {
		data, err := fs.ReadFile(root.FS(), file)
		if err != nil {
			return "", "", err
		}
		out.WriteString("\n## References\n")
		out.Write(data)
	}
	return name, out.String(), nil
}
