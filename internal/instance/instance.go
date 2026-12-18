// Package instance keeps the registry of running kandor instances and the
// socket protocol used to attach to them.
package instance

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Info is one running instance, as written to the registry.
type Info struct {
	ID      string    `json:"id"`
	PID     int       `json:"pid"`
	Socket  string    `json:"socket"`
	Project string    `json:"project"`
	Agent   string    `json:"agent"`
	Started time.Time `json:"started"`
	// DetachKey is the prefix string resolved when the instance started, so
	// a later attach uses the same key the start used.
	DetachKey string `json:"detach_key,omitempty"`
}

// Frame types on an attached socket. The first line is JSON control
// (attach or kill); after a successful attach the stream is length-prefixed
// frames: one type byte, a 4-byte big-endian length, then the payload.
const (
	FrameOutput = 'o' // instance -> client: terminal output
	FrameInput  = 'i' // client -> instance: terminal input
	FrameEOF    = 'e' // client -> instance: stdin hit EOF, deliver it to the child
	FrameResize = 'r' // client -> instance: 2x uint16 rows, cols
	FrameExit   = 'x' // instance -> client: JSON Exit
)

// MaxFrame caps a single frame from the socket.
const MaxFrame = 1 << 20

// Control is the first JSON line a client sends after connecting.
type Control struct {
	Cmd  string `json:"cmd"` // "attach" or "kill"
	Rows uint16 `json:"rows,omitempty"`
	Cols uint16 `json:"cols,omitempty"`
}

// Reply is the server's answer to a Control line.
type Reply struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// Exit is the payload of a FrameExit.
type Exit struct {
	Code     int      `json:"code"`
	Warnings []string `json:"warnings,omitempty"`
}

// Dir returns the directory that holds instance registries and sockets.
// Unix socket paths are limited to about 100 bytes, so a long runtime
// directory falls back to a short per-user directory under /tmp.
func Dir(runtimeDir string, uid int) string {
	base := runtimeDir
	if base == "" || base == "/tmp/kandor-runtime" {
		base = filepath.Join(os.TempDir(), fmt.Sprintf("kandor-%d", uid))
	}
	dir := filepath.Join(base, "kandor")
	if len(dir)+len("/123456.sock") > 100 {
		dir = filepath.Join(os.TempDir(), fmt.Sprintf("kandor-%d", uid))
	}
	return dir
}

// EnsureDir creates the registry directory with private permissions and
// refuses symlinks, wrong owners, or an unsafe parent. It checks the parent
// too, because the /tmp fallback path is predictable.
func EnsureDir(dir string, uid int) error {
	parent := filepath.Dir(dir)
	pst, err := os.Lstat(parent)
	createdParent := false
	if errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(parent, 0o700); err != nil {
			return err
		}
		createdParent = true
		pst, err = os.Lstat(parent)
	}
	if err != nil {
		return err
	}
	if pst.Mode()&os.ModeSymlink != 0 || !pst.IsDir() {
		return fmt.Errorf("%s is not a directory", parent)
	}
	if psys, ok := pst.Sys().(*syscall.Stat_t); ok {
		switch {
		case int(psys.Uid) == uid:
			// Only tighten a parent this call created; leave an existing
			// directory's permissions alone, but refuse one other users can
			// write to without the sticky bit.
			if createdParent {
				if err := os.Chmod(parent, 0o700); err != nil {
					return err
				}
			} else if pst.Mode().Perm()&0o022 != 0 && pst.Mode()&os.ModeSticky == 0 {
				return fmt.Errorf("%s is writable by other users", parent)
			}
		case psys.Uid == 0:
			// A root-owned parent such as /tmp is fine only when its sticky
			// bit keeps another user from replacing the registry directory.
			if pst.Mode().Perm()&0o002 == 0 || pst.Mode()&os.ModeSticky == 0 {
				return fmt.Errorf("%s is not a sticky world-writable directory", parent)
			}
		default:
			return fmt.Errorf("%s is owned by another user", parent)
		}
	}
	st, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return err
		}
		st, err = os.Lstat(dir)
	}
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok && int(sys.Uid) != uid {
		return fmt.Errorf("%s is owned by another user", dir)
	}
	if st.Mode().Perm() != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return err
		}
	}
	return nil
}

func jsonPath(dir, id string) string { return filepath.Join(dir, id+".json") }

// SocketPath is the socket path for an instance id in dir.
func SocketPath(dir, id string) string { return filepath.Join(dir, id+".sock") }

// Save writes an instance entry atomically.
func Save(dir string, in Info) error {
	data, err := json.Marshal(in)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	f, err := os.CreateTemp(dir, ".instance-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, jsonPath(dir, in.ID)); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// Remove deletes an instance entry.
func Remove(dir, id string) error {
	if err := os.Remove(jsonPath(dir, id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Alive reports whether pid exists (it need not be our child).
func Alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func readAll(dir string) ([]Info, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Info
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var in Info
		if json.Unmarshal(data, &in) != nil || in.ID == "" || in.PID <= 0 {
			continue
		}
		if e.Name() != in.ID+".json" {
			continue
		}
		// The socket path is derived from the directory and id, never trusted
		// from the file, so an entry cannot redirect reads or cleanup.
		in.Socket = SocketPath(dir, in.ID)
		if !Alive(in.PID) {
			// Stale entry: the supervisor is gone. Clean up its leftover
			// socket too if it crashed before removing it.
			os.Remove(filepath.Join(dir, e.Name()))
			os.Remove(in.Socket)
			continue
		}
		out = append(out, in)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Started.Equal(out[j].Started) {
			return out[i].Started.After(out[j].Started)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// List returns the live instances, newest first.
func List(dir string) ([]Info, error) { return readAll(dir) }

// Load finds one live instance by exact id or unique id prefix.
func Load(dir, query string) (Info, error) {
	infos, err := readAll(dir)
	if err != nil {
		return Info{}, err
	}
	var matches []Info
	for _, in := range infos {
		if in.ID == query {
			return in, nil
		}
		if strings.HasPrefix(in.ID, query) {
			matches = append(matches, in)
		}
	}
	switch len(matches) {
	case 0:
		return Info{}, fmt.Errorf("no instance %q (try 'kandor list')", query)
	case 1:
		return matches[0], nil
	default:
		var ids []string
		for _, m := range matches {
			ids = append(ids, m.ID)
		}
		return Info{}, fmt.Errorf("ambiguous instance %q: %s", query, strings.Join(ids, ", "))
	}
}

// NewID returns a fresh instance id not already used in dir.
func NewID(dir string) (string, error) {
	f, err := os.Open("/dev/urandom")
	if err != nil {
		return "", err
	}
	defer f.Close()
	var buf [3]byte
	for range 100 {
		if _, err := io.ReadFull(f, buf[:]); err != nil {
			return "", err
		}
		id := fmt.Sprintf("%x", buf[:])
		if _, err := os.Lstat(jsonPath(dir, id)); errors.Is(err, os.ErrNotExist) {
			if _, err := os.Lstat(SocketPath(dir, id)); errors.Is(err, os.ErrNotExist) {
				return id, nil
			}
		}
	}
	return "", errors.New("cannot allocate an instance id")
}

// WriteFrame writes one typed frame.
func WriteFrame(w io.Writer, typ byte, payload []byte) error {
	if len(payload) > MaxFrame {
		return fmt.Errorf("frame too large: %d bytes", len(payload))
	}
	var hdr [5]byte
	hdr[0] = typ
	binary.BigEndian.PutUint32(hdr[1:], uint32(len(payload)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(payload) > 0 {
		_, err := w.Write(payload)
		return err
	}
	return nil
}

// ReadFrame reads one typed frame.
func ReadFrame(r io.Reader) (byte, []byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(hdr[1:])
	if n > MaxFrame {
		return 0, nil, fmt.Errorf("frame too large: %d bytes", n)
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, err
	}
	return hdr[0], payload, nil
}

// EncodeResize packs a terminal size for FrameResize.
func EncodeResize(rows, cols uint16) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint16(b[0:], rows)
	binary.BigEndian.PutUint16(b[2:], cols)
	return b
}

// DecodeResize unpacks a FrameResize payload.
func DecodeResize(payload []byte) (rows, cols uint16, ok bool) {
	if len(payload) != 4 {
		return 0, 0, false
	}
	return binary.BigEndian.Uint16(payload[0:]), binary.BigEndian.Uint16(payload[2:]), true
}
