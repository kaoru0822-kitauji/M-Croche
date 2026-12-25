package harness

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/Mila/Holmes/internal/store"
)

type Stats struct {
	Triggers    int     `json:"triggers"`
	Hits        int     `json:"hits"`
	Errors      int     `json:"errors"`
	FalseAlarms int     `json:"false_alarms"`
	Seconds     float64 `json:"total_seconds"`
}

type Version struct {
	Name   string  `json:"version"`
	Parent string  `json:"parent"`
	Checks []Check `json:"checks"`
}

func Digest(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func (v Version) Next(c Check) Version {
	checks := slices.Clone(v.Checks)
	i := slices.IndexFunc(checks, func(old Check) bool { return old.ID == c.ID })
	if i < 0 {
		checks = append(checks, c)
	} else {
		checks[i] = c
	}
	var n int
	fmt.Sscanf(v.Name, "v%d", &n)
	return Version{fmt.Sprintf("v%d", n+1), v.Name, checks}
}

func Load(root, name string) (Version, error) {
	dir := filepath.Join(root, "versions", name)
	var v Version
	if err := store.Read(filepath.Join(dir, "manifest.json"), &v); err != nil {
		return v, err
	}
	hash, err := os.ReadFile(filepath.Join(dir, "digest.sha256"))
	if err != nil {
		return v, err
	}
	if v.Name != name || Digest(v.Checks)+"\n" != string(hash) {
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
		if Digest(old) != Digest(v) {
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
	if err := store.JSON(filepath.Join(tmp, "manifest.json"), v); err != nil {
		return err
	}
	if err := store.Write(filepath.Join(tmp, "digest.sha256"), []byte(Digest(v.Checks)+"\n")); err != nil {
		return err
	}
	if err := store.JSON(filepath.Join(tmp, "check_ledger.json"), ledger); err != nil {
		return err
	}
	return os.Rename(tmp, dir)
}
