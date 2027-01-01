package app

import (
	"agy/internal/security"
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const pasteStart = "\x1b[200~"
const pasteEnd = "\x1b[201~"

func normalizePaste(s string) string {
	return strings.NewReplacer("\r\n", "\n", "\r", "\n", pasteStart, "", pasteEnd, "").Replace(s)
}

// Normal pipes retain ScanLines behavior. Inside a bracket pair none of
// LF, CR or CRLF ends a turn, even when the markers span input buffers.
func splitInput(data []byte, eof bool) (int, []byte, error) {
	pos := 0
	for {
		k := bytes.Index(data[pos:], []byte(pasteStart))
		line := bytes.IndexByte(data[pos:], '\n')
		if k < 0 || line >= 0 && line < k {
			if pos == 0 {
				return bufio.ScanLines(data, eof)
			}
			if line < 0 && !eof {
				return 0, nil, nil
			}
			end := len(data)
			if line >= 0 {
				end = pos + line + 1
			}
			return end, []byte(normalizePaste(string(bytes.TrimSuffix(bytes.TrimSuffix(data[:end], []byte("\n")), []byte("\r"))))), nil
		}
		pos += k + len(pasteStart)
		end := bytes.Index(data[pos:], []byte(pasteEnd))
		if end < 0 {
			if eof {
				return 0, nil, errors.New("unfinished bracketed paste, no request sent")
			}
			return 0, nil, nil
		}
		pos += end + len(pasteEnd)
	}
}

type editor struct {
	conversations func() []string
	dialog        bool
	pending       func(bool) bool
	reader        *bufio.Reader
	history       []string
	root          string
	roots         []string
	skipLF        bool
}

func (e *editor) remember(s string) {
	if s == "" || strings.HasPrefix(strings.TrimSpace(s), "/login") || strings.Contains(strings.ToLower(s), "--api-key") || security.Redact(s) != s {
		return
	}
	if len(e.history) == 0 || e.history[len(e.history)-1] != s {
		e.history = append(e.history, s)
	}
	if len(e.history) > 100 {
		e.history = e.history[1:]
	}
}
func (e *editor) complete(line string) []string {
	var found []string
	if strings.HasPrefix(line, "/") && !strings.Contains(line, " ") {
		for _, c := range commands {
			if strings.HasPrefix(c, line) {
				found = append(found, c)
			}
		}
		return found
	}
	marker := "@"
	start := strings.LastIndex(line, "@")
	if strings.HasPrefix(line, "/add-dir ") {
		marker = " "
		start = len("/add-dir")
	}
	if start < 0 || marker == "@" && start > 0 && line[start-1] != ' ' {
		return nil
	}
	prefix := strings.TrimPrefix(line[start+1:], "\"")
	if marker == "@" && strings.HasPrefix(prefix, "conversation:") && e.conversations != nil {
		for _, id := range e.conversations() {
			if strings.HasPrefix("conversation:"+id, prefix) {
				found = append(found, line[:start]+"@conversation:"+id)
			}
		}
		return found
	}
	if strings.HasPrefix(prefix, `~\`) {
		prefix = strings.ReplaceAll(prefix, `\`, "/")
	}
	if prefix == "~" {
		prefix = "~/"
	}
	if marker == " " && filepath.IsAbs(security.ExpandHome(prefix)) {
		if st, err := os.Stat(security.ExpandHome(prefix)); err == nil && st.IsDir() {
			found = append(found, line)
			if !strings.HasSuffix(prefix, "/") && !strings.HasSuffix(prefix, `\`) {
				prefix += "/"
			}
		}
	}
	dir, base := filepath.Split(prefix)
	roots := e.roots
	if len(roots) == 0 {
		roots = []string{e.root}
	}
	root, err := security.Resolve(roots, filepath.Clean(security.ExpandHome(dir)), false)
	if err != nil {
		return nil
	}
	entries, _ := os.ReadDir(root)
	for _, item := range entries {
		if marker == " " && !item.IsDir() {
			continue
		}
		if !strings.HasPrefix(strings.ToLower(item.Name()), strings.ToLower(base)) || strings.ContainsAny(item.Name(), "\n\r\x1b\"") {
			continue
		}
		p := filepath.ToSlash(dir + item.Name())
		if _, err := security.Resolve(roots, security.ExpandHome(p), false); err != nil {
			continue
		}
		if item.IsDir() {
			p += "/"
		}
		if strings.Contains(p, " ") {
			p = "\"" + p + "\""
		}
		found = append(found, line[:start]+marker+p)
		if len(found) >= 50 {
			break
		}
	}
	return found
}
func (e *editor) read(out io.Writer, prompt string) (string, error) {
	var buf []rune
	var draft, original string
	var matches []string
	index, selected := len(e.history), 0
	pasted := false
	clearLine := consoleLine(out)
	redraw := func() {
		if clearLine == nil || !clearLine() {
			fmt.Fprint(out, "\r\x1b[2K")
		}
		fmt.Fprint(out, prompt, strings.ReplaceAll(plain(string(buf)), "\n", " ↵ "))
	}
	for {
		ch, _, err := e.reader.ReadRune()
		if err != nil {
			return "", err
		}
		if e.skipLF {
			e.skipLF = false
			if ch == '\n' {
				continue
			}
		}
		if len(buf) > 16<<20 {
			return "", errors.New("input too long")
		}
		switch ch {
		case '\r', '\n':
			e.skipLF = ch == '\r'
			if !pasted && e.pending != nil && len(buf) > 0 && buf[0] != '/' {
				if e.reader.Buffered() > 0 && e.skipLF {
					next, _ := e.reader.Peek(1)
					if next[0] == '\n' {
						e.reader.Discard(1)
						e.skipLF = false
					}
				}
				if e.reader.Buffered() > 0 || e.pending(e.skipLF) {
					buf = append(buf, '\n')
					fmt.Fprintln(out)
					continue
				}
			}
			fmt.Fprintln(out)
			s := string(buf)
			if !pasted && !strings.Contains(s, "\n") {
				s = strings.TrimSpace(s)
			}
			if !e.dialog {
				e.remember(s)
			}
			return s, nil
		case 3:
			fmt.Fprintln(out, "^C")
			if e.dialog {
				return "", context.Canceled
			}
			return "", nil
		case 4, 26:
			if len(buf) == 0 {
				return "", io.EOF
			}
		case 8, 127:
			matches = nil
			if len(buf) > 0 {
				buf = buf[:len(buf)-1]
				redraw()
			}
		case '\t':
			if e.dialog {
				continue
			}
			if len(matches) == 0 {
				original = string(buf)
				matches = e.complete(original)
				selected = 0
				if len(matches) > 1 {
					fmt.Fprintln(out, "\n"+strings.Join(matches[:min(8, len(matches))], "  "))
					clearLine = consoleLine(out)
				}
			} else {
				selected = (selected + 1) % len(matches)
			}
			if len(matches) > 0 {
				buf = []rune(matches[selected])
				redraw()
			}
		case 27:
			if e.reader.Buffered() == 0 || func() bool { b, _ := e.reader.Peek(1); return len(b) == 0 || b[0] != '[' && b[0] != 'O' }() {
				if e.dialog {
					fmt.Fprintln(out)
					return "", context.Canceled
				}
				if len(matches) > 0 {
					buf = []rune(original)
				} else if len(buf) > 0 && buf[0] == '!' {
					buf = nil
				}
				matches = nil
				redraw()
				continue
			}
			c, err := e.reader.ReadByte()
			if err != nil {
				return "", err
			}
			if c != '[' && c != 'O' {
				matches = nil
				continue
			}
			seq := ""
			for len(seq) < 12 {
				c, err = e.reader.ReadByte()
				if err != nil {
					return "", err
				}
				seq += string(c)
				if c >= 0x40 && c <= 0x7e {
					break
				}
			}
			switch seq {
			case "127;2u", "8;2u":
				matches = nil
				if len(buf) > 0 {
					buf = buf[:len(buf)-1]
					redraw()
				}
			case "200~":
				// Treat pasted control sequences as data, never as editor commands.
				var b bytes.Buffer
				for {
					part, err := e.reader.ReadSlice('~')
					b.Write(part)
					if b.Len() > 16<<20 {
						return "", errors.New("paste too long")
					}
					if err == bufio.ErrBufferFull {
						continue
					}
					if err != nil {
						return "", errors.New("unfinished bracketed paste, no request sent")
					}
					if bytes.HasSuffix(b.Bytes(), []byte(pasteEnd)) {
						break
					}
				}
				s := normalizePaste(b.String())
				buf = append(buf, []rune(s)...)
				pasted = true
				index = len(e.history)
				draft = string(buf)
				matches = nil
				fmt.Fprint(out, plain(s))
			case "A", "B":
				direction := 1
				if seq == "A" {
					direction = -1
				}
				if len(matches) > 0 {
					selected = (selected + direction + len(matches)) % len(matches)
					buf = []rune(matches[selected])
				} else {
					if index == len(e.history) {
						draft = string(buf)
					}
					index = max(0, min(len(e.history), index+direction))
					s := draft
					if index < len(e.history) {
						s = e.history[index]
					}
					buf = []rune(s)
				}
				redraw()
			}
		default:
			matches = nil
			if ch >= 32 {
				buf = append(buf, ch)
				fmt.Fprint(out, string(ch))
			}
		}
	}
}
