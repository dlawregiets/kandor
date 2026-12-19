// Package serve starts detached kandor instances and runs the supervisor
// side that owns an instance's terminal and socket.
package serve

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/dlawregiets/kandor/internal/sandbox"
)

// Arg is the hidden command-line marker for the detached supervisor.
const Arg = "__serve"

// Request is everything the supervisor needs to start and serve one
// instance. The command line and sandbox environment are built by the
// foreground process so planning happens once.
type Request struct {
	Argv        []string         `json:"argv"`
	Env         []string         `json:"env"`
	Project     string           `json:"project"`
	Dir         string           `json:"dir,omitempty"`
	Agent       string           `json:"agent"`
	DetachKey   string           `json:"detach_key,omitempty"`
	InstanceDir string           `json:"instance_dir"`
	Cleanup     []string         `json:"cleanup,omitempty"`
	Git         sandbox.GitState `json:"git"`
	Rows        uint16           `json:"rows,omitempty"`
	Cols        uint16           `json:"cols,omitempty"`
	Tty         bool             `json:"tty"`
	SharedPID   string           `json:"shared_pid,omitempty"`
	LogPath     string           `json:"log_path,omitempty"`
}

// Response is the supervisor's startup answer.
type Response struct {
	OK     bool   `json:"ok"`
	ID     string `json:"id,omitempty"`
	Socket string `json:"socket,omitempty"`
	Error  string `json:"error,omitempty"`
}

// openSupervisorLog returns the file that receives the detached supervisor's
// stderr, or /dev/null when no log path is configured.  Start falls back to
// /dev/null when the path cannot be opened.
func openSupervisorLog(path string) (*os.File, error) {
	if path == "" {
		return os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("cannot create the supervisor log directory: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("cannot open the supervisor log: %w", err)
	}
	return f, nil
}

func withoutTitle(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if !strings.HasPrefix(kv, "KANDOR_TITLE_SET=") {
			out = append(out, kv)
		}
	}
	return out
}

// Start spawns a detached supervisor for req and waits until it is ready.
func Start(req Request) (Response, error) {
	exe, err := os.Executable()
	if err != nil {
		return Response{}, err
	}
	reqR, reqW, err := os.Pipe()
	if err != nil {
		return Response{}, err
	}
	respR, respW, err := os.Pipe()
	if err != nil {
		_ = reqR.Close()
		_ = reqW.Close()
		return Response{}, err
	}
	logf, err := openSupervisorLog(req.LogPath)
	if err != nil {
		// The log is diagnostic: an unwritable state directory must not stop
		// every instance from starting.
		logf, _ = os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	}
	cmd := exec.Command(exe, Arg)
	// The process title makes detached supervisors identifiable with ps and
	// tmux, the same way the foreground wrapper names itself.
	cmd.Args[0] = "kandor:" + filepath.Base(req.Project)
	cmd.Stdin = reqR
	cmd.Stdout = respW
	// A nil logf leaves cmd.Stderr unset, which os/exec treats as /dev/null;
	// a typed nil *os.File would not be nil as an interface.
	if logf != nil {
		cmd.Stderr = logf
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Env = withoutTitle(os.Environ())

	err = cmd.Start()
	_ = reqR.Close()
	_ = respW.Close()
	if logf != nil {
		_ = logf.Close()
	}
	if err != nil {
		_ = reqW.Close()
		_ = respR.Close()
		return Response{}, err
	}

	writeErr := json.NewEncoder(reqW).Encode(req)
	_ = reqW.Close()
	if writeErr != nil {
		_ = respR.Close()
		go func() { _ = cmd.Wait() }()
		return Response{}, errors.New("cannot send the start request to the instance supervisor")
	}
	line, readErr := bufio.NewReader(respR).ReadBytes('\n')
	_ = respR.Close()
	go func() { _ = cmd.Wait() }()
	if readErr != nil {
		return Response{}, errors.New("the instance supervisor failed to start")
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return Response{}, errors.New("invalid reply from the instance supervisor")
	}
	if !resp.OK {
		msg := resp.Error
		if msg == "" {
			msg = "instance failed to start"
		}
		return resp, errors.New(msg)
	}
	return resp, nil
}
