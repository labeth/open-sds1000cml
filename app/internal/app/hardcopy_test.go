package app

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// PRINT numbers its screenshots and never overwrites one.
// TRLC-LINKS: REQ-SDS-136
func TestSaveHardcopyNumbers(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "SDS0001.png"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	name, err := saveHardcopy(dir, []byte("png"))
	if err != nil || name != "SDS0002.png" {
		t.Fatalf("got %q, %v; want SDS0002.png", name, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "SDS0001.png")); string(b) != "old" {
		t.Fatal("overwrote an existing screenshot")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, name)); string(b) != "png" {
		t.Fatalf("content %q", b)
	}
}

// cutFile is a stick's file: full, or pulled before the picture is on it.
type cutFile struct {
	full, pulled bool
	synced       bool
	closed       int
}

func (f *cutFile) Write(b []byte) (int, error) {
	if f.full {
		return len(b) / 2, errors.New("no space left on device")
	}
	return len(b), nil
}

func (f *cutFile) Sync() error {
	if f.synced = true; f.pulled {
		return errors.New("input/output error")
	}
	return nil
}

func (f *cutFile) Close() error { f.closed++; return nil }

// PRINT reports a picture saved when it is on the stick, not before.
// TRLC-LINKS: REQ-SDS-136
func TestAPictureIsSavedWhenItIsOnTheStick(t *testing.T) {
	for _, f := range []*cutFile{{}, {full: true}, {pulled: true}} {
		err := writeWhole(f, []byte("png"))
		if (err != nil) != (f.full || f.pulled) || f.closed != 1 || !f.full && !f.synced {
			t.Errorf("%+v: %v", *f, err)
		}
	}
}

// A saved picture is on the stick with its name: the directory is written out too.
// TRLC-LINKS: REQ-SDS-136
func TestAPicturesNameIsOnTheStick(t *testing.T) {
	keep := syncDir
	defer func() { syncDir = keep }()
	dir, synced, fail := t.TempDir(), "", error(nil)
	syncDir = func(d string) error { synced = d; return fail }
	if name, err := saveHardcopy(dir, []byte("png")); err != nil || name == "" || synced != dir {
		t.Errorf("%q, %v, the directory written out: %q", name, err, synced)
	}
	fail = errors.New("input/output error")
	if name, err := saveHardcopy(dir, []byte("png")); err == nil {
		t.Errorf("a stick pulled before the name was on it: %q saved", name)
	}
}
