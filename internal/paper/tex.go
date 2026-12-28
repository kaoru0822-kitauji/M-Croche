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

var (
	texDocument = regexp.MustCompile(`\\documentclass\b|\\begin\s*\{document\}`)
	texInput    = regexp.MustCompile(`\\\\|\\(?:input|include)\s*\{([^{}]+)\}`)
)

func texSource(files fs.FS, name string) (string, error) {
	data, err := fs.ReadFile(files, name)
	if err != nil {
		return "", err
	}
	return stripTeXComments(string(data)), nil
}

func stripTeXComments(text string) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for n, line := range lines {
		for i := 0; i < len(line); i++ {
			if line[i] == '\\' {
				i++
			} else if line[i] == '%' {
				lines[n] = line[:i]
				break
			}
		}
	}
	return strings.Join(lines, "\n")
}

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
			return "", fmt.Errorf("absolute TeX input %q", name)
		}
		if path.Ext(name) == "" {
			name += ".tex"
		}
		// Nested sources may use paths relative to their own directory
		// or to the main document's working directory.
		local, main := path.Dir(chain[len(chain)-1]), path.Dir(chain[0])
		file := path.Join(local, name)
		src, err := texSource(files, file)
		if errors.Is(err, fs.ErrNotExist) && local != main {
			file = path.Join(main, name)
			src, err = texSource(files, file)
		}
		if err != nil {
			return "", err
		}
		if len(chain) >= 32 || slices.Contains(chain, file) {
			return "", fmt.Errorf("cyclic or too deeply nested TeX input %q", file)
		}
		expanded, err := expandTeX(files, src, append(chain, file))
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

func loadTeX(dir string, candidates []string) (string, string, error) {
	if len(candidates) == 0 {
		return "", "", nil
	}
	// WalkDir supplies lexical order. The canonical filename takes priority.
	if slices.Contains(candidates, "manuscript.tex") {
		candidates = []string{"manuscript.tex"}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", "", err
	}
	defer root.Close()
	files := root.FS()
	for _, name := range candidates {
		text, err := texSource(files, name)
		if err != nil {
			return "", "", err
		}
		if name == "manuscript.tex" || texDocument.MatchString(text) {
			text, err = expandTeX(files, text, []string{name})
			return name, text, err
		}
	}
	return "", "", nil
}
