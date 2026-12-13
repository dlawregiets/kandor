package effects

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPlanWritesNothing(t *testing.T) {
	root := t.TempDir()
	p := Plan{}
	if !p.Planning() {
		t.Error("Plan is not planning")
	}
	dir := filepath.Join(root, "dir")
	file := filepath.Join(dir, "f")
	if err := p.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := p.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := p.CreateExclusive(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := p.CopyTree(root, filepath.Join(root, "copy"), nil); err != nil {
		t.Fatal(err)
	}
	if err := p.Rename(file, filepath.Join(root, "g")); err != nil {
		t.Fatal(err)
	}
	if err := p.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Errorf("Plan changed the host: entries=%v err=%v", entries, err)
	}
}

func TestRealWrites(t *testing.T) {
	root := t.TempDir()
	r := Real{}
	if r.Planning() {
		t.Error("Real is planning")
	}
	dir := filepath.Join(root, "dir")
	if err := r.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "f")
	if err := r.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(root, "g")
	if err := r.CreateExclusive(other, []byte("y"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.CreateExclusive(other, []byte("y"), 0o644); err == nil {
		t.Error("CreateExclusive overwrote an existing file")
	}
	copyDir := filepath.Join(root, "copy")
	if err := r.CopyTree(dir, copyDir, nil); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(copyDir, "f")); err != nil || string(data) != "x" {
		t.Errorf("CopyTree = %q, %v", data, err)
	}
	moved := filepath.Join(root, "moved")
	if err := r.Rename(other, moved); err != nil {
		t.Fatal(err)
	}
	if err := r.RemoveAll(moved); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(moved); err == nil {
		t.Error("RemoveAll kept the file")
	}
}
