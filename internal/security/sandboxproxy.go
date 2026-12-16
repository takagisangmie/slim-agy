package security

import (
	"io"
	"net/http"
	"path"
	"strings"
)

type Rule struct {
	Domain, Path, Method string
	Deny                 bool
}
type Proxy struct {
	Rules     []Rule
	Transport http.RoundTripper
}

func (p Proxy) Evaluate(req *http.Request) (bool, string) {
	allowed := false
	for _, r := range p.Rules {
		domain, e := path.Match(strings.ToLower(r.Domain), strings.ToLower(req.URL.Hostname()))
		target, pe := path.Match(r.Path, path.Clean("/"+req.URL.Path))
		if e != nil || pe != nil {
			if r.Deny {
				return false, "http_deny_error"
			}
			continue
		}
		if domain && (r.Path == "" || target) && (r.Method == "" || strings.EqualFold(r.Method, req.Method)) {
			if r.Deny {
				return false, "http_explicit_deny"
			}
			allowed = true
		}
	}
	if !allowed {
		return false, "http_default_deny"
	}
	return true, "allowed"
}
func (p Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if ok, why := p.Evaluate(r); !ok {
		http.Error(w, why, 403)
		return
	}
	if r.Method == "CONNECT" || r.URL.Scheme != "http" && r.URL.Scheme != "https" {
		http.Error(w, "unsupported transport", 403)
		return
	}
	q := r.Clone(r.Context())
	q.RequestURI = ""
	q.Host = q.URL.Host
	q.Header.Del("Proxy-Authorization")
	q.Header.Del("Proxy-Connection")
	tr := p.Transport
	if tr == nil {
		tr = http.DefaultTransport
	}
	resp, e := tr.RoundTrip(q)
	if e != nil {
		http.Error(w, "upstream failure", 502)
		return
	}
	defer resp.Body.Close()
	for k, v := range resp.Header {
		w.Header()[k] = v
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}
