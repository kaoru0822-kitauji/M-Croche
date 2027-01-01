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

	"github.com/Mila/M-Croche/internal/store"
)

const AnchorCount = 8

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
	if err := v.CheckSlots(); err != nil {
		return v, err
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
	if err := v.CheckSlots(); err != nil {
		return err
	}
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
func (v Version) Instructions(input Input, role ...string) string {
	prompt, _ := v.Route(input, role...)
	return prompt
}

// Route returns the exact check IDs delivered with the role instructions.
func (v Version) Route(input Input, role ...string) (string, []string) {
	var ids []string
	prompt := v.Prompts["reviewer"]
	whole := len(role) > 0 && (role[0] == "lead" || role[0] == "l3")
	if whole {
		prompt = ""
	}
	for _, c := range v.Checks {
		routed := c.Kind == "review_principle" && (len(role) == 0 || slices.Contains(c.TargetRoles, role[0]))
		if c.Status != "active" || !(routed || !whole && c.Kind == "llm_rule") {
			continue
		}
		// The Lead is still identifying the claim types. Present the scope conditionally.
		if whole && role[0] == "lead" {
			input.ClaimTypes = c.Trigger.ClaimTypes
		}
		if !c.Trigger.Matches(input) {
			continue
		}
		ids = append(ids, c.ID)
		prompt += "\n"
		if c.Applies != "" {
			prompt += fmt.Sprintf("For %s when %s. Exception: %s. Withhold judgment when %s. ", strings.Join(c.Trigger.ClaimTypes, ", "), c.Applies, c.Exception, c.Withhold)
		}
		prompt += c.Instruction
	}
	return prompt, ids
}

const SlotCapacity = 3

// Consolidations free capacity by retiring their predecessors.
func (v Version) CheckSlots() error {
	occupied := map[string]int{}
	for _, c := range v.Checks {
		if c.Status != "active" || c.Slot == "" {
			continue
		}
		occupied[c.Slot]++
		if occupied[c.Slot] > SlotCapacity {
			return fmt.Errorf("slot %s exceeds %d active contracts; consolidate before adoption", c.Slot, SlotCapacity)
		}
	}
	return nil
}

func Export(dir, out string, ids []string) error {
	v, err := LoadDir(dir)
	if err != nil {
		return err
	}
	var ledger map[string]Stats
	if err := store.Read(filepath.Join(dir, "check_ledger.json"), &ledger); err != nil {
		return err
	}
	selected := map[string]Stats{}
	v.Checks = slices.DeleteFunc(v.Checks, func(c Check) bool {
		if c.Status != "active" || len(ids) > 0 && !slices.Contains(ids, c.ID) {
			return true
		}
		selected[c.ID] = ledger[c.ID]
		return false
	})
	for _, id := range ids {
		if _, ok := selected[id]; !ok {
			return fmt.Errorf("unknown or inactive check %s", id)
		}
	}
	if len(v.Checks) == 0 {
		return errors.New("no active checks selected")
	}
	v.Name, v.Parent = "v0", ""
	return v.Publish(out, selected)
}
