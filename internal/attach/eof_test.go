package attach

import (
	"net"
	"strings"
	"testing"

	"github.com/dlawregiets/kandor/internal/instance"
)

// A piped stdin ends before the instance does; the client must tell the
// instance, so a command reading stdin (cat) sees EOF instead of hanging.
func TestAttachSendsEOFForPipedInput(t *testing.T) {
	frames := make(chan byte, 8)
	sock, done := startFake(t, func(conn net.Conn, ctl instance.Control) {
		_, _ = conn.Write([]byte("{\"ok\":true}\n"))
		for {
			typ, _, err := instance.ReadFrame(conn)
			if err != nil {
				return
			}
			frames <- typ
			if typ == instance.FrameEOF {
				_ = instance.WriteFrame(conn, instance.FrameOutput, []byte("done"))
				_ = instance.WriteFrame(conn, instance.FrameExit, []byte(`{"code":0}`))
				return
			}
		}
	})
	var out, errs strings.Builder
	code, err := Run(sock, DefaultPrefix, strings.NewReader("piped input"), &out, &errs)
	<-done
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if code != 0 {
		t.Errorf("code = %d", code)
	}
	var got []byte
	for len(frames) > 0 {
		got = append(got, <-frames)
	}
	if !strings.Contains(string(got), string(rune(instance.FrameInput))) {
		t.Errorf("input frame missing from %q", got)
	}
	if !strings.Contains(string(got), string(rune(instance.FrameEOF))) {
		t.Errorf("EOF frame missing from %q", got)
	}
	if !strings.Contains(out.String(), "done") {
		t.Errorf("output = %q", out.String())
	}
}
