// Package httpcheck requests a URL once and reports the status, where the time
// went, whether the response is right, and the TLS certificate's expiry.
package httpcheck

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"
)

const (
	DefaultTimeout = 10 * time.Second
	MaxURLLength   = 2048
	maxRedirects   = 5
	// maxBodyBytes is how much of the body is read before the connection is
	// closed when there are response checks, which see that much.
	maxBodyBytes = 1 << 20
	// plainBodyBytes is how much is read when nothing looks at it.
	plainBodyBytes = 64 << 10
	userAgent      = "Qnetward-Monitor/1.0 (+https://github.com/Quantum-Axis/Qnetward)"
)

type Config struct {
	Timeout time.Duration
	// DialControl, when set, vets each address right before connecting. It is
	// called for redirects too, so a redirect can't reach a blocked address.
	DialControl func(network, address string, c syscall.RawConn) error
	// RootCAs overrides the system roots; tests use it for their own server.
	RootCAs *x509.CertPool
	// ExpectedStatus is the one status that counts as up; nil takes any 2xx
	// or 3xx.
	ExpectedStatus *int
	// Options are the method, headers, body, and response checks; nil is a
	// plain GET.
	Options *Options
}

type Result struct {
	URL          string
	StatusCode   int
	Duration     time.Duration
	TLSExpiresAt *time.Time
	TLSIssuer    string
	Timing       Timing
	// Problem says why the response isn't what it should be; nil means up.
	Problem error
}

// NormalizeURL accepts a URL with or without a scheme and returns it with
// http or https. Credentials in the URL are refused, because monitors are
// stored and shown to the whole workspace.
func NormalizeURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("URL is required")
	}
	if len(raw) > MaxURLLength {
		return "", fmt.Errorf("URL must be %d characters or fewer", MaxURLLength)
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid URL: %w", err)
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", errors.New("URL must start with http:// or https://")
	}
	if u.User != nil {
		return "", errors.New("URL must not contain a username or password")
	}
	if u.Hostname() == "" {
		return "", errors.New("URL must include a host")
	}
	u.Host = strings.ToLower(u.Host)
	u.Fragment = ""
	return u.String(), nil
}

// Run requests rawURL, following up to five redirects. An error means there
// was no response; a response that came but is wrong is Result.Problem.
func Run(ctx context.Context, rawURL string, cfg Config) (Result, error) {
	target, err := NormalizeURL(rawURL)
	if err != nil {
		return Result{}, err
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	opts := Options{}
	if cfg.Options != nil {
		opts = *cfg.Options
	}
	if opts.Method == "" {
		opts.Method = http.MethodGet
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	tr := &tracer{}

	dialer := &net.Dialer{Timeout: timeout, Control: cfg.DialControl}
	transport := &http.Transport{
		// No proxy: the dial check must see the real destination.
		Proxy:                  nil,
		DialContext:            dialer.DialContext,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: cfg.RootCAs},
		TLSHandshakeTimeout:    timeout,
		ResponseHeaderTimeout:  timeout,
		DisableKeepAlives:      true,
		MaxResponseHeaderBytes: 64 << 10,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return fmt.Errorf("stopped after %d redirects", maxRedirects)
			}
			// The headers and body were meant for the first site only.
			if !sameOrigin(req.URL, via[0].URL) {
				for _, h := range opts.Headers {
					req.Header.Del(h.Name)
				}
				if req.Body != nil && req.Body != http.NoBody {
					return fmt.Errorf("redirected to %s, which wasn't sent the request body", req.URL.Host)
				}
			}
			return nil
		},
	}

	var body io.Reader
	if opts.Body != "" {
		body = strings.NewReader(opts.Body)
	}
	req, err := http.NewRequestWithContext(tr.trace(ctx), opts.Method, target, body)
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "*/*")
	if opts.Body != "" && json.Valid([]byte(opts.Body)) {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, h := range opts.Headers {
		req.Header.Set(h.Name, h.Value)
	}

	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		err = tr.explain(cleanError(err), timeout)
		return Result{URL: target, Timing: tr.finish()}, err
	}
	defer resp.Body.Close()
	limit := int64(plainBodyBytes)
	if len(opts.Checks) > 0 {
		limit = maxBodyBytes + 1
	}
	content, readErr := io.ReadAll(io.LimitReader(resp.Body, limit))
	if readErr != nil {
		readErr = tr.explain(readErr, timeout)
	}
	cut := len(content) > maxBodyBytes
	if cut {
		content = content[:maxBodyBytes]
	}

	result := Result{URL: target, StatusCode: resp.StatusCode, Duration: time.Since(start), Timing: tr.finish()}
	switch {
	case cfg.ExpectedStatus != nil && resp.StatusCode != *cfg.ExpectedStatus:
		result.Problem = fmt.Errorf("returned %d, expected %d", resp.StatusCode, *cfg.ExpectedStatus)
	case cfg.ExpectedStatus == nil && (resp.StatusCode < 200 || resp.StatusCode >= 400):
		result.Problem = fmt.Errorf("returned %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	case len(opts.Checks) > 0 && readErr != nil:
		result.Problem = readErr
	default:
		result.Problem = verify(opts.Checks, content, cut)
	}
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		leaf := resp.TLS.PeerCertificates[0]
		expires := leaf.NotAfter.UTC()
		result.TLSExpiresAt = &expires
		result.TLSIssuer = leaf.Issuer.CommonName
	}
	return result, nil
}

// cleanError drops the "Get \"url\":" prefix net/http adds; the URL is
// already shown next to the error.
func cleanError(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err
	}
	return err
}
