package harness

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Mila/Holmes/internal/store"
)

type Stats struct {
	Skipped     int     `json:"skipped"`
	Triggers    int     `json:"triggers"`
	Hits        int     `json:"hits"`
	Errors      int     `json:"errors"`
	FalseAlarms int     `json:"false_alarms"`
	Seconds     float64 `json:"total_seconds"`
}

type Version struct {
	Name    string            `json:"version"`
	Parent  string            `json:"parent"`
	Prompts map[string]string `json:"prompts"`
	Checks  []Check           `json:"-"`
}

// Exclude lineage from identity, include every prompt, manifest and script.
func (v Version) Digest() string {
	b, err := json.Marshal(struct {
		Prompts map[string]string
		Checks  []Check
	}{v.Prompts, v.Checks})
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func (v Version) Next(c Check) Version {
	checks := slices.Clone(v.Checks)
	for i := range checks {
		if slices.Contains(c.Replaces, checks[i].ID) {
			checks[i].Status = "retired"
		}
	}
	i := slices.IndexFunc(checks, func(old Check) bool { return old.ID == c.ID })
	if i < 0 {
		checks = append(checks, c)
	} else {
		checks[i] = c
	}
	slices.SortFunc(checks, func(a, b Check) int { return strings.Compare(a.ID, b.ID) })
	v = v.Advance()
	v.Checks = checks
	return v
}

func (v Version) Advance() Version {
	var n int
	fmt.Sscanf(v.Name, "v%d", &n)
	v.Parent, v.Name = v.Name, fmt.Sprintf("v%d", n+1)
	return v
}

func Load(root, name string) (Version, error) {
	v, err := LoadDir(filepath.Join(root, "versions", name))
	if err == nil && v.Name != name {
		return Version{}, errors.New("version name mismatch")
	}
	return v, err
}

// LoadDir verifies a published harness independently of its source run.
func LoadDir(dir string) (Version, error) {
	var v Version
	if err := store.Read(filepath.Join(dir, "manifest.json"), &v); err != nil {
		return v, err
	}
	plugins := os.DirFS(filepath.Join(dir, "checks"))
	entries, err := fs.ReadDir(plugins, ".")
	if err != nil {
		return v, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			return v, errors.New("invalid plugin directory")
		}
		c, err := ReadCheck(plugins, e.Name())
		if err != nil {
			return v, err
		}
		v.Checks = append(v.Checks, c)
	}
	hash, err := os.ReadFile(filepath.Join(dir, "digest.sha256"))
	if err != nil {
		return v, err
	}
	if v.Digest()+"\n" != string(hash) {
		return v, errors.New("version digest mismatch")
	}
	return v, nil
}

// A crash after publication but before checkpointing can replay the same version.
func (v Version) Publish(root string, ledger map[string]Stats) error {
	parent := filepath.Join(root, "versions")
	dir := filepath.Join(parent, v.Name)
	if _, err := os.Stat(dir); err == nil {
		old, err := Load(root, v.Name)
		if err != nil {
			return err
		}
		if old.Digest() != v.Digest() || old.Parent != v.Parent {
			return errors.New("conflicting immutable version")
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(parent, 0700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(parent, ".version-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for _, c := range v.Checks {
		if err := c.publish(filepath.Join(tmp, "checks")); err != nil {
			return err
		}
	}
	if err := store.JSON(filepath.Join(tmp, "manifest.json"), v); err != nil {
		return err
	}
	if err := store.Write(filepath.Join(tmp, "digest.sha256"), []byte(v.Digest()+"\n")); err != nil {
		return err
	}
	if err := store.JSON(filepath.Join(tmp, "check_ledger.json"), ledger); err != nil {
		return err
	}
	return os.Rename(tmp, dir)
}

// Instructions is shared by online specialists and the paired gate.
func (v Version) Instructions(input Input) string {
	prompt := v.Prompts["reviewer"]
	for _, c := range v.Checks {
		if c.Status == "active" && c.Kind == "llm_rule" && c.Trigger.Matches(input) {
			prompt += "\n" + c.Instruction
		}
	}
	return prompt
}
