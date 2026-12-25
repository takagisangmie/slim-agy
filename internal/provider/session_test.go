package provider

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestSessionIDFallback(t *testing.T) {
	fallback := sessionHeader("")
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(fallback) {
		t.Fatalf("invalid fallback UUID %q", fallback)
	}
	for _, id := range []string{"!", "team alpha-42_~", strings.Repeat("x", 256)} {
		if got := sessionHeader(" " + id + " "); got != id {
			t.Errorf("got %q, want %q", got, id)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("x-session-id"); got != fallback {
			t.Errorf("unstable fallback %q", got)
		}
		fmt.Fprint(w, `{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`)
	}))
	defer srv.Close()
	for _, id := range []string{"", "    ", " Null ", "UNDEFINED", "a\r\nx-invalid: 1", "a\tb", "a\x00b", "a\x7fb", "a界", strings.Repeat("x", 257)} {
		c := Client{BaseURL: srv.URL}
		if _, err := c.Generate(t.Context(), Request{Model: "test", SessionID: id}, nil); err != nil {
			t.Fatalf("%q: %v", id, err)
		}
	}
}
