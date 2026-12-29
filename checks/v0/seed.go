package v0

import (
	"embed"

	"github.com/Mila/M-Croche/internal/harness"
)

//go:embed invalid-probability refchecker paperconan rngdetect
var files embed.FS

func Checks() ([]harness.Check, error) {
	entries, err := files.ReadDir(".")
	if err != nil {
		return nil, err
	}
	var checks []harness.Check
	for _, entry := range entries {
		c, err := harness.ReadCheck(files, entry.Name())
		if err != nil {
			return nil, err
		}
		checks = append(checks, c)
	}
	return checks, nil
}
