package delegate

import (
	"bytes"
	"io"
	"regexp"
	"strings"
)

// ansiStripper removes ANSI escape sequences (CSI "ESC [ ... final" and OSC
// "ESC ] ... BEL|ESC \") from a byte stream. It keeps its state between
// writes, so a sequence split across two reads of a pipe is still removed.
type ansiStripper struct {
	w     io.Writer
	state int // 0 text, 1 after ESC, 2 in CSI, 3 in OSC, 4 ESC inside OSC
}

func (a *ansiStripper) Write(p []byte) (int, error) {
	out := make([]byte, 0, len(p))
	for _, c := range p {
		switch a.state {
		case 0:
			if c == 0x1b {
				a.state = 1
			} else {
				out = append(out, c)
			}
		case 1:
			switch c {
			case '[':
				a.state = 2
			case ']':
				a.state = 3
			default:
				a.state = 0 // two-byte sequence such as ESC 7; drop both bytes
			}
		case 2:
			if c >= 0x40 && c <= 0x7e {
				a.state = 0
			}
		case 3:
			if c == 0x07 {
				a.state = 0
			} else if c == 0x1b {
				a.state = 4
			}
		case 4:
			a.state = 0 // ESC \ ends an OSC; anything else ends it too
		}
	}
	if len(out) > 0 {
		if _, err := a.w.Write(out); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// Freehand ends a headless run with a status line such as
//
//	qwen4 · high · context 207.4K · session in 17.8M (99% cached) out 100.7K · done · session /home/...
var freehandTokens = regexp.MustCompile(`session in ([0-9.]+[KMGT]?) \(([0-9]+)% cached\) out ([0-9.]+[KMGT]?)`)

// ParseTokens pulls the token totals a harness prints at the end of a run.
// It returns "" when the output has none it recognises.
func ParseTokens(harness string, output []byte) string {
	if m := freehandTokens.FindAllSubmatch(output, -1); len(m) > 0 {
		last := m[len(m)-1]
		return "in " + string(last[1]) + " (" + string(last[2]) + "% cached) out " + string(last[3])
	}
	return ""
}

// TailLines returns the last n lines of the file at path (n <= 0: none),
// reading at most maxBytes from its end.
func TailLines(path string, n int, maxBytes int64) (string, error) {
	if n <= 0 {
		return "", nil
	}
	buf, cut, err := readTailCut(path, maxBytes)
	if err != nil {
		return "", err
	}
	buf = bytes.TrimRight(buf, "\r\n")
	lines := strings.Split(strings.ReplaceAll(string(buf), "\r\n", "\n"), "\n")
	if cut && len(lines) > 1 {
		lines = lines[1:] // first line is probably cut in the middle
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n"), nil
}
