package v0

import (
	"embed"

	"github.com/Mila/Holmes/internal/harness"
)

//go:embed invalid-probability
var files embed.FS

func Seed() (harness.Check, error) {
	return harness.ReadCheck(files, "invalid-probability")
}
