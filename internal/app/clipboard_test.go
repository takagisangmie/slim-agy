package app

import (
	"bytes"
	"encoding/binary"
	"testing"
	"unicode/utf16"
)

func TestWindowsClipboardInput(t *testing.T) {
	const sample = "我查看了 runs/ 下的 207 份 report.json → 1,792 去重"
	for _, text := range []string{"", "ASCII", sample, sample + "，完成！\r\n「下一行」🚀"} {
		raw := windowsClipboardInput(text)
		if len(raw)%2 != 0 || !bytes.HasPrefix(raw, []byte{0xff, 0xfe}) {
			t.Fatalf("invalid UTF-16LE framing for %q", text)
		}
		units := make([]uint16, len(raw)/2-1)
		if err := binary.Read(bytes.NewReader(raw[2:]), binary.LittleEndian, units); err != nil {
			t.Fatal(err)
		}
		if got := string(utf16.Decode(units)); got != text {
			t.Fatalf("clipboard round trip: got %q, want %q", got, text)
		}
	}
}
