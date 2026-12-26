// Package configfile reads local CLI data without relaxing model or RPC JSON.
package configfile

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"runtime"
	"syscall"
	"time"
)

// Retry transient Windows sharing and lock violations, never missing files.
func Read(path string) ([]byte, error) {
	for i := 0; ; i++ {
		b, err := os.ReadFile(path)
		if runtime.GOOS != "windows" || i == 4 || !(errors.Is(err, syscall.Errno(32)) || errors.Is(err, syscall.Errno(33))) {
			return b, err
		}
		time.Sleep((10 * time.Millisecond) << i)
	}
}

// Decode tolerates a UTF-8 BOM, comments and trailing commas. Keep token
// boundaries intact and leave quoted URLs, escaped quotes and regexes alone.
func Decode(data []byte, dst any) error {
	b := bytes.Clone(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")))
	prev := -1
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case ' ', '\t', '\r', '\n':
			continue
		case '"':
			for i++; i < len(b) && b[i] != '"'; i++ {
				if b[i] == '\\' {
					i++
				}
			}
		case '/':
			if i+1 >= len(b) {
				break
			}
			start := i
			switch b[i+1] {
			case '/':
				for i += 2; i < len(b) && b[i] != '\n' && b[i] != '\r'; i++ {
				}
				i--
			case '*':
				end := bytes.Index(b[i+2:], []byte("*/"))
				if end < 0 {
					return errors.New("unterminated JSON comment")
				}
				i += end + 3
			default:
				return errors.New("invalid JSON comment")
			}
			for j := start; j <= i; j++ {
				b[j] = ' '
			}
			continue
		case '}', ']':
			if prev >= 0 && b[prev] == ',' {
				b[prev] = ' '
			}
		}
		prev = i
	}
	return json.Unmarshal(b, dst)
}
