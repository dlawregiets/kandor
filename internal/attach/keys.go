package attach

import (
	"strconv"
	"strings"
)

// keyEvent is one decoded input token. Extended key sequences that represent
// a Ctrl-letter or a plain ASCII letter are decoded so the attach client can
// recognise the detach prefix and Ctrl-z even when an outer terminal encodes
// them (for example CSI u or xterm modifyOtherKeys under tmux). Other input
// stays as raw bytes.
type keyEvent struct {
	raw     []byte
	ctrl    byte
	letter  byte
	release bool
}

// keyDecoder incrementally extracts key events from terminal input. A CSI
// sequence split across reads is carried over to the next feed.
type keyDecoder struct {
	carry []byte
}

func (d *keyDecoder) feed(in []byte) []keyEvent {
	data := in
	if len(d.carry) > 0 {
		data = make([]byte, 0, len(d.carry)+len(in))
		data = append(data, d.carry...)
		data = append(data, in...)
		d.carry = nil
	}
	var out []keyEvent
	for i := 0; i < len(data); {
		if data[i] == 0x1b && i+1 < len(data) && data[i+1] == '[' {
			j := csiParamsEnd(data, i)
			if j >= len(data) {
				if len(data)-i > 64 {
					out = append(out, keyEvent{raw: append([]byte(nil), data[i:]...)})
					return out
				}
				d.carry = append([]byte(nil), data[i:]...)
				return out
			}
			if data[j] >= 0x40 && data[j] <= 0x7e {
				seq := data[i : j+1]
				ev := decodeKeySeq(seq)
				if ev.ctrl != 0 || ev.letter != 0 {
					ev.raw = append([]byte(nil), seq...)
					out = append(out, ev)
				} else {
					out = append(out, keyEvent{raw: append([]byte(nil), seq...)})
				}
				i = j + 1
				continue
			}
		}
		// A lone ESC is forwarded immediately so the Escape key has no delay.
		// shortcut: a CSI sequence split right after ESC is not reassembled;
		// upgrade with a key-sequence timeout if a terminal writes sequences
		// byte by byte.
		j := i + 1
		for j < len(data) && data[j] != 0x1b {
			j++
		}
		out = append(out, keyEvent{raw: data[i:j]})
		i = j
	}
	return out
}

// csiParamsEnd returns the index of the first byte after a CSI sequence's
// parameter and intermediate bytes, which begins at i ("ESC [").
func csiParamsEnd(data []byte, i int) int {
	j := i + 2
	for j < len(data) && data[j] >= 0x20 && data[j] <= 0x3f {
		j++
	}
	return j
}

func fieldPrefix(s string) string {
	before, _, _ := strings.Cut(s, ":")
	return before
}

func parseModEvent(field string) (mods, event int, ok bool) {
	parts := strings.Split(field, ":")
	mods, err := strconv.Atoi(parts[0])
	if err != nil || mods <= 0 {
		return 0, 0, false
	}
	if len(parts) > 1 {
		if ev, err := strconv.Atoi(parts[1]); err == nil {
			event = ev
		}
	}
	return mods, event, true
}

// decodeKeySeq maps a CSI u or xterm modifyOtherKeys sequence for a
// Ctrl-letter or plain ASCII letter to a keyEvent.
func decodeKeySeq(seq []byte) keyEvent {
	body := string(seq[2 : len(seq)-1])
	var cp, mods, event int
	switch seq[len(seq)-1] {
	case 'u':
		fields := strings.Split(body, ";")
		if len(fields) == 0 {
			return keyEvent{}
		}
		v, err := strconv.Atoi(fieldPrefix(fields[0]))
		if err != nil {
			return keyEvent{}
		}
		cp = v
		mods = 1
		if len(fields) > 1 && fields[1] != "" {
			m, ev, ok := parseModEvent(fields[1])
			if !ok {
				return keyEvent{}
			}
			mods, event = m, ev
		}
	case '~':
		fields := strings.Split(body, ";")
		if len(fields) < 3 || fields[0] != "27" {
			return keyEvent{}
		}
		m, ev, ok := parseModEvent(fields[1])
		if !ok {
			return keyEvent{}
		}
		v, err := strconv.Atoi(fields[2])
		if err != nil {
			return keyEvent{}
		}
		cp, mods, event = v, m, ev
	default:
		return keyEvent{}
	}
	out := keyEvent{release: event == 3}
	if ctrl, ok := ctrlLetter(cp, mods); ok {
		out.ctrl = ctrl
	} else if letter, ok := plainLetter(cp, mods); ok {
		out.letter = letter
	}
	return out
}

func ctrlLetter(cp, mods int) (byte, bool) {
	if mods <= 0 {
		return 0, false
	}
	bits := mods - 1
	if bits&4 == 0 || bits&^(1|4|64|128) != 0 {
		return 0, false
	}
	if cp >= 'A' && cp <= 'Z' {
		cp += 'a' - 'A'
	}
	if cp < 'a' || cp > 'z' {
		return 0, false
	}
	return byte(cp - 'a' + 1), true
}

func plainLetter(cp, mods int) (byte, bool) {
	if mods <= 0 {
		return 0, false
	}
	bits := mods - 1
	if bits&^(1|64|128) != 0 {
		return 0, false
	}
	if (cp >= 'a' && cp <= 'z') || (cp >= 'A' && cp <= 'Z') {
		return byte(cp), true
	}
	return 0, false
}
