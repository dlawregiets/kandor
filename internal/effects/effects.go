// Package effects is the seam every host write during run setup goes
// through.  Real performs the write; Plan performs none of them, so a dry
// run plans the same binds and paths while creating, copying and writing
// nothing.  Callers branch on Planning only for user-facing wording and
// planned paths — never to decide a real write: the verbs decide that.
package effects

import (
	"io"
	"os"
	"path/filepath"
)

// Effects is one run's host-write behaviour.
type Effects interface {
	// Planning reports true for a dry run.
	Planning() bool
	MkdirAll(path string, perm os.FileMode) error
	WriteFile(path string, data []byte, perm os.FileMode) error
	// CreateExclusive creates path with data, failing if it exists.
	CreateExclusive(path string, data []byte, perm os.FileMode) error
	// CopyTree copies like "cp -aL" (symlinks followed, modes and times
	// kept), omitting the absolute source paths in skip below the root.
	CopyTree(src, dst string, skip map[string]bool) error
	Rename(oldpath, newpath string) error
	RemoveAll(path string) error
}

// Real performs every write on the host.
type Real struct{}

var _ Effects = Real{}

func (Real) Planning() bool { return false }

func (Real) MkdirAll(path string, perm os.FileMode) error { return os.MkdirAll(path, perm) }

func (Real) WriteFile(path string, data []byte, perm os.FileMode) error {
	return os.WriteFile(path, data, perm)
}

func (Real) CreateExclusive(path string, data []byte, perm os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func (Real) CopyTree(src, dst string, skip map[string]bool) error {
	return copyTreeSkip(src, dst, skip)
}

func (Real) Rename(oldpath, newpath string) error { return os.Rename(oldpath, newpath) }

func (Real) RemoveAll(path string) error { return os.RemoveAll(path) }

// Plan performs no writes: each verb succeeds without touching the host.
type Plan struct{}

var _ Effects = Plan{}

func (Plan) Planning() bool { return true }

func (Plan) MkdirAll(string, os.FileMode) error                { return nil }
func (Plan) WriteFile(string, []byte, os.FileMode) error       { return nil }
func (Plan) CreateExclusive(string, []byte, os.FileMode) error { return nil }
func (Plan) CopyTree(string, string, map[string]bool) error    { return nil }
func (Plan) Rename(string, string) error                       { return nil }
func (Plan) RemoveAll(string) error                            { return nil }

// copyTreeSkip is copyTree but omits paths in skip (absolute source paths,
// which are mounted separately and would otherwise be copied and discarded).
// The root itself is always copied; skip applies below it.
func copyTreeSkip(src, dst string, skip map[string]bool) error {
	st, err := os.Stat(src)
	if err != nil {
		return err
	}
	switch {
	case st.IsDir():
		if err := os.MkdirAll(dst, st.Mode().Perm()|0o700); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		var firstErr error
		for _, e := range entries {
			child := filepath.Join(src, e.Name())
			if skip[child] {
				continue
			}
			if err := copyTreeSkip(child, filepath.Join(dst, e.Name()), skip); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		_ = os.Chmod(dst, st.Mode().Perm())
		_ = os.Chtimes(dst, st.ModTime(), st.ModTime())
		return firstErr
	case st.Mode().IsRegular():
		in, err := os.Open(src)
		if err != nil {
			return err
		}
		defer func() { _ = in.Close() }()
		_ = os.Remove(dst)
		out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, st.Mode().Perm())
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			_ = out.Close()
			return err
		}
		if err := out.Close(); err != nil {
			return err
		}
		return os.Chtimes(dst, st.ModTime(), st.ModTime())
	}
	return nil // sockets, devices and pipes are skipped
}
