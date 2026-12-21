package harness

import (
	"agy/internal/provider"

	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

func clipMiddle(s string, n int) string {
	const marker = "\n[... shortened ...]\n"
	if len(s) <= n {
		return s
	}
	if n <= len(marker) {
		return ""
	}
	left := (n - len(marker)) / 2
	right := len(s) - left
	for left > 0 && !utf8.RuneStart(s[left]) {
		left--
	}
	for right < len(s) && !utf8.RuneStart(s[right]) {
		right++
	}
	return s[:left] + marker + s[right:]
}

const DefaultContextWindow = 500000

func userTurn(m provider.Message) bool {
	return m.Role == "user" && len(m.Content) > 0 && m.Content[0].Type != "tool_result"
}

func stripImageData(messages []provider.Message) ([]provider.Message, int) {
	view := messages
	extra := 0
	for i, m := range messages {
		copied := false
		for k, b := range m.Content {
			if b.Source == nil && b.Image == nil {
				continue
			}
			if extra == 0 {
				view = slices.Clone(messages)
			}
			if !copied {
				copied = true
				view[i].Content = slices.Clone(m.Content)
			}
			short := func(s *provider.ImageSource) *provider.ImageSource {
				if s == nil {
					return nil
				}
				extra += 4096
				src := *s
				src.Data = ""
				return &src
			}
			b.Image = short(b.Image)
			b.Source = short(b.Source)
			view[i].Content[k] = b
		}
	}
	return view, extra
}

// EstimateTokens estimates context tokens as ceil(json_bytes/4) plus 4096 tokens per image.
func EstimateTokens(messages []provider.Message) int {
	if len(messages) == 0 {
		return 0
	}
	view, extra := stripImageData(messages)
	raw, _ := json.Marshal(view)
	return (len(raw)+3)/4 + extra
}

// Keep ordinary conversations byte-stable until estimated token pressure warrants folding.
func CompactUnderPressure(history []provider.Message, window int) []provider.Message {
	if window <= 0 {
		window = DefaultContextWindow
	}
	if EstimateTokens(history) <= window*65/100 {
		return history
	}
	return MicroCompact(history, 6)
}

// MicroCompact is a per-request view. Keep tool IDs, errors and all decisions.
// Persisted tool output and the caller's message slices are never mutated.
func MicroCompact(history []provider.Message, recent int) []provider.Message {
	out := slices.Clone(history)
	turns := 0
	for i := len(out) - 1; i >= 0; i-- {
		if userTurn(out[i]) {
			turns++
			continue
		}
		if turns < recent || out[i].Role != "user" {
			continue
		}
		for k, b := range out[i].Content {
			if b.Type != "tool_result" || b.IsError || len(b.Content) <= 2048 {
				continue
			}
			out[i].Content = slices.Clone(out[i].Content)
			out[i].Content[k].Content = fmt.Sprintf("[earlier tool output, %d bytes]\n%s", len(b.Content), clipMiddle(b.Content, 320))
		}
	}
	return out
}

// HardFit bounds the estimated input tokens (ceil(bytes/4) plus fixed image
// overhead). Drop whole turns first, then whole call/result pairs, never one side.
func HardFit(req provider.Request, window int, format string) (provider.Request, error) {
	if window <= 0 {
		window = DefaultContextWindow
	}
	reserve := req.MaxTokens
	if reserve <= 0 {
		reserve = DefaultReserve
	}
	budget := window - reserve
	if budget <= 0 {
		return req, errors.New("context window leaves no input budget. Reduce --max-tokens")
	}
	// Images consume vision tokens, not one token per base64 byte. Reserve
	// 4096 tokens per image and retain the exact byte budget for all text.
	size := func() (int, error) {
		view := req
		var extra int
		view.Messages, extra = stripImageData(req.Messages)
		b, err := view.Payload(format)
		return (len(b)+3)/4 + extra, err
	}
	n, err := size()
	if err != nil || n <= budget {
		return req, err
	}
	m := req.Messages
	last := -1
	for i := len(m) - 1; i >= 0; i-- {
		if userTurn(m[i]) {
			last = i
			break
		}
	}
	if last < 0 {
		return req, errors.New("cannot fit context without splitting a tool exchange")
	}
	// Find the longest suffix of complete turns that fits.
	starts := []int{}
	for i := 0; i <= last; i++ {
		if userTurn(m[i]) {
			starts = append(starts, i)
		}
	}
	lo, hi := 0, len(starts)
	for lo < hi {
		mid := (lo + hi) / 2
		req.Messages = m[starts[mid]:]
		n, err = size()
		if err != nil {
			return req, err
		}
		if n <= budget {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	if lo < len(starts) {
		req.Messages = m[starts[lo]:]
		return req, nil
	}
	req.Messages = slices.Clone(m[last:])
	for i, msg := range req.Messages {
		if msg.Role != "user" || i == 0 {
			continue
		}
		req.Messages[i].Content = slices.Clone(msg.Content)
		for j, b := range msg.Content {
			if b.Type == "tool_result" {
				req.Messages[i].Content[j].Content = clipMiddle(b.Content, 512)
			}
		}
	}
	for {
		n, err = size()
		if err != nil || n <= budget {
			return req, err
		}
		if len(req.Messages) < 3 {
			break
		}
		req.Messages = append(req.Messages[:1], req.Messages[3:]...)
	}
	// Preserve the latest user instruction at both ends when it alone is too long.
	if len(req.Messages) == 1 && len(req.Messages[0].Content) == 1 && req.Messages[0].Content[0].Type == "text" {
		s := req.Messages[0].Content[0].Text
		for limit := min(len(s), budget*4); limit > 64; limit /= 2 {
			short := clipMiddle(s, limit)
			if strings.TrimSpace(short) == "" {
				break
			}
			req.Messages[0] = provider.User(short)
			n, err = size()
			if err != nil || n <= budget {
				return req, err
			}
		}
	}
	return req, errors.New("context window too small for system prompt, tools and latest instruction. Reduce --max-tokens")
}
