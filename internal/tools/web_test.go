package tools

import (
	"agy/internal/security"
	"context"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestReadURLPublicOnly(t *testing.T) {
	r := new(Runtime)
	for _, u := range []string{"file:///etc/hosts", "ftp://example.com", "http://account@example.com", "http://localhost", "http://127.0.0.1", "http://10.0.0.1", "http://172.16.0.1", "https://192.168.0.1", "http://169.254.169.254", "http://[::1]", "http://[fc00::1]", "http://[fe80::1]", "http://[::ffff:127.0.0.1]", "http://[64:ff9b::a00:1]", "http://100.64.0.2", "http://0.0.0.0"} {
		if _, err := r.readURL(t.Context(), u); err == nil {
			t.Errorf("accepted %s", u)
		}
	}
	for _, bad := range []string{"10.0.0.2", "::ffff:192.168.1.1", "fe80::2", "fd00::2", "169.254.169.254", "127.0.0.1", "198.18.1.1"} {
		_, err := resolvePublic(t.Context(), "example.org", func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr(bad)}, nil
		})
		if err == nil {
			t.Error("accepted mixed DNS", bad)
		}
	}
	if !publicIP(netip.MustParseAddr("2606:4700:4700::1111")) || !publicIP(netip.MustParseAddr("8.8.8.8")) {
		t.Fatal("public blocked")
	}
	r.Proxy = &security.Proxy{}
	if _, err := r.readURL(t.Context(), "https://example.org"); err == nil || !strings.Contains(err.Error(), "http_default_deny") {
		t.Fatal(err)
	}
}
func TestPageText(t *testing.T) {
	s, err := pageText(strings.NewReader("<html><style>private</style><h1>Hello &amp; world</h1><!-- note --><SCRIPT src='a'>\nalert(1)</SCRIPT><p>page</p></html>"), "text/html;charset=UTF-8")
	if err != nil || s.Text != "Hello & world page" {
		t.Fatal(s, err)
	}
	v, err := pageText(strings.NewReader(strings.Repeat("例", ReadLimit)), "text/plain")
	if err != nil || !utf8.ValidString(v.Text) || len(v.Text) > ReadLimit || !strings.HasSuffix(v.Text, "[truncated]") {
		t.Fatal(len(v.Text), err)
	}
}

type pageTransport func(*http.Request) (*http.Response, error)

func (t pageTransport) RoundTrip(req *http.Request) (*http.Response, error) { return t(req) }
func TestWebRedirects(t *testing.T) {
	for _, url := range []string{"http://169.254.169.254/metadata", "https://example.org/no", "https://example.org/ok"} {
		req, err := http.NewRequestWithContext(t.Context(), "GET", "https://example.org/page", nil)
		if err != nil {
			t.Fatal(err)
		}
		calls, checks := 0, 0
		r := &Runtime{Authorize: func(name string, a Args) error {
			checks++
			if name != "read_url" || a.URL != url {
				t.Error("wrong redirect target", name, a.URL)
			}
			if strings.HasSuffix(a.URL, "/no") {
				return errors.New("denied")
			}
			return nil
		}}
		result, err := r.fetchPage(req, pageTransport(func(q *http.Request) (*http.Response, error) {
			calls++
			resp := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("<p>public</p>")), Request: q}
			if calls == 1 {
				resp.StatusCode = 302
				resp.Header.Set("Location", url)
			} else if q.Referer() != "" {
				t.Error("forwarded referrer")
			}
			resp.Header.Set("Content-Type", "text/html")
			return resp, nil
		}))
		if strings.HasSuffix(url, "/ok") {
			if err != nil || calls != 2 || checks != 1 || result.Text != "public" {
				t.Fatal(result, calls, checks, err)
			}
		} else if err == nil || calls != 1 || strings.HasSuffix(url, "/no") && checks != 1 {
			t.Fatal("redirect escaped policy", url, calls, checks, err)
		}
	}
}
