package tools

import (
	"agy/internal/security"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"time"
)

// Also reject transition, carrier-grade NAT, benchmarking, documentation,
// and platform service addresses which IsGlobalUnicast alone accepts.
var reserved = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("168.63.129.16/32"),
	netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("3fff::/20"),
}
var globalV6 = netip.MustParsePrefix("2000::/3")

func publicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" || ip.Is6() && !globalV6.Contains(ip) {
		return false
	}
	for _, prefix := range reserved {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

type lookupIP func(context.Context, string, string) ([]netip.Addr, error)

func resolvePublic(ctx context.Context, host string, lookup lookupIP) ([]netip.Addr, error) {
	ips, err := lookup(ctx, "ip", host)
	if err != nil || len(ips) == 0 {
		return nil, errors.New("read_url: host lookup failed")
	}
	for _, ip := range ips {
		if !publicIP(ip) {
			return nil, errors.New("read_url: non-public address denied")
		}
	}
	return ips, nil
}

// No environment proxy, no second DNS lookup between validation and connect.
// The transport retains the original hostname for TLS and the Host header.
func dialPublic(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := resolvePublic(ctx, host, net.DefaultResolver.LookupNetIP)
	if err != nil {
		return nil, err
	}
	d := net.Dialer{Timeout: 5 * time.Second}
	for _, ip := range ips {
		conn, e := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if e == nil {
			return conn, nil
		}
		err = e
	}
	return nil, err
}
func (r *Runtime) checkPage(req *http.Request) error {
	u := req.URL
	if u.Scheme != "http" && u.Scheme != "https" || u.User != nil || u.Hostname() == "" || strings.Contains(u.Hostname(), "%") || security.InternalURL(u.String()) {
		return errors.New("read_url requires a public HTTP(S) URL without credentials")
	}
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !publicIP(ip) {
		return errors.New("read_url: non-public address denied")
	}
	if r.Proxy != nil {
		if ok, why := r.Proxy.Evaluate(req); !ok {
			return errors.New(why)
		}
	}
	return nil
}
func (r *Runtime) readURL(ctx context.Context, url string) (Result, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return Result{}, errors.New("invalid web URL")
	}
	if err = r.checkPage(req); err != nil {
		return Result{}, err
	}
	tr := &http.Transport{DialContext: dialPublic, DisableKeepAlives: true, MaxResponseHeaderBytes: 65536}
	defer tr.CloseIdleConnections()
	return r.fetchPage(req, tr)
}
func (r *Runtime) fetchPage(req *http.Request, tr http.RoundTripper) (Result, error) {
	client := http.Client{Transport: tr, Timeout: 20 * time.Second, CheckRedirect: func(next *http.Request, via []*http.Request) error {
		if len(via) > 5 {
			return errors.New("too many redirects")
		}
		next.Header.Del("Referer")
		if err := r.checkPage(next); err != nil {
			return err
		}
		if r.Authorize != nil {
			return r.Authorize("read_url", Args{URL: next.URL.String()})
		}
		return nil
	}}
	resp, err := client.Do(req)
	if err != nil {
		return Result{}, fmt.Errorf("read_url: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return Result{}, fmt.Errorf("read_url HTTP %d", resp.StatusCode)
	}
	r.Gate.ObserveExternal()
	return pageText(resp.Body, resp.Header.Get("Content-Type"))
}

var hiddenHTML = regexp.MustCompile(`(?is)<!--.*?(?:-->|$)|<script\b[^>]*>.*?(?:</script\s*>|$)|<style\b[^>]*>.*?(?:</style\s*>|$)`)
var htmlTags = regexp.MustCompile(`(?s)</?[a-zA-Z!][^>]*>`)

func pageText(body io.Reader, mime string) (Result, error) {
	const maxPage = 2 << 20
	b, err := io.ReadAll(io.LimitReader(body, maxPage+1))
	if err != nil {
		return Result{}, err
	}
	if mime == "" {
		mime = http.DetectContentType(b)
	}
	mime, _, _ = strings.Cut(strings.ToLower(mime), ";")
	s := strings.ToValidUTF8(string(b), " ")
	switch strings.TrimSpace(mime) {
	case "text/html", "application/xhtml+xml":
		s = hiddenHTML.ReplaceAllString(s, " ")
		s = html.UnescapeString(htmlTags.ReplaceAllString(s, " "))
		s = strings.Join(strings.Fields(s), " ")
	case "text/plain", "text/markdown", "application/json", "application/xml", "text/xml":
	default:
		return Result{}, errors.New("read_url expected text or HTML")
	}
	s = security.Redact(s)
	if len(s) > ReadLimit || len(b) > maxPage {
		const suffix = "\n[truncated]"
		s = s[:boundary(s, min(len(s), ReadLimit-len(suffix)))] + suffix
	}
	return text(s), nil
}
