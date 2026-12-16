package attach

import (
	"testing"
)

func TestKeyDecoder(t *testing.T) {
	cases := []struct {
		name        string
		in          string
		ctrl        byte
		letter      byte
		release     bool
		rawContains string
	}{
		{"plain", "abc", 0, 0, false, "abc"},
		{"literal ctrl-z", "\x1a", 0, 0, false, "\x1a"},
		{"csi ctrl-z", "\x1b[122;5u", 0x1a, 0, false, "\x1b[122;5u"},
		{"csi custom prefix", "\x1b[107;5u", 0x0b, 0, false, "\x1b[107;5u"},
		{"csi other ctrl", "\x1b[98;5u", 0x02, 0, false, "\x1b[98;5u"},
		{"xterm ctrl-z", "\x1b[27;5;122~", 0x1a, 0, false, "\x1b[27;5;122~"},
		{"xterm custom prefix", "\x1b[27;5;107~", 0x0b, 0, false, "\x1b[27;5;107~"},
		{"csi event press", "\x1b[122;5:1u", 0x1a, 0, false, "\x1b[122;5:1u"},
		{"csi event release", "\x1b[122;5:3u", 0x1a, 0, true, "\x1b[122;5:3u"},
		{"csi plain d", "\x1b[100;1u", 0, 'd', false, "\x1b[100;1u"},
		{"csi shifted D", "\x1b[68;2u", 0, 'D', false, "\x1b[68;2u"},
		{"csi ctrl caps lock", "\x1b[122;69u", 0x1a, 0, false, "\x1b[122;69u"},
		{"csi ctrl alt ignored", "\x1b[122;7u", 0, 0, false, "\x1b[122;7u"},
		{"xterm release", "\x1b[27;5:3;122~", 0x1a, 0, true, "\x1b[27;5:3;122~"},
		{"csi shifted letter", "\x1b[90;6u", 0x1a, 0, false, "\x1b[90;6u"},
		{"arrow", "\x1b[A", 0, 0, false, "\x1b[A"},
		{"plain escape", "\x1b", 0, 0, false, "\x1b"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var dec keyDecoder
			evs := dec.feed([]byte(c.in))
			if len(evs) == 0 {
				t.Fatalf("feed(%q) returned no events", c.in)
			}
			var got keyEvent
			var raw []byte
			for _, ev := range evs {
				if ev.ctrl != 0 || ev.letter != 0 {
					got = ev
				}
				raw = append(raw, ev.raw...)
			}
			if got.ctrl != c.ctrl || got.letter != c.letter || got.release != c.release {
				t.Errorf("decoded = {ctrl:%#x letter:%q release:%v}, want {ctrl:%#x letter:%q release:%v}",
					got.ctrl, got.letter, got.release, c.ctrl, c.letter, c.release)
			}
			if string(raw) != c.rawContains {
				t.Errorf("raw = %q, want %q", raw, c.rawContains)
			}
			if dec.carry != nil {
				t.Errorf("carry = %q", dec.carry)
			}
		})
	}
}

func TestKeyDecoderSplit(t *testing.T) {
	var dec keyDecoder
	evs := dec.feed([]byte("\x1b[107;5"))
	if len(evs) != 0 || string(dec.carry) != "\x1b[107;5" {
		// Split test for a CSI sequence across two feeds.
		t.Fatalf("first half: evs %v carry %q", evs, dec.carry)
	}
	evs = dec.feed([]byte(":1uX"))
	if len(evs) != 2 || evs[0].ctrl != 0x0b || evs[0].release || string(evs[1].raw) != "X" {
		t.Errorf("second half: events = %+v", evs)
	}
	if dec.carry != nil {
		t.Errorf("carry = %q", dec.carry)
	}
}
