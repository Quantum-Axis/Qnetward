package httpcheck

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/textproto"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/net/http/httpguts"
)

const (
	MaxHeaders     = 20
	maxHeaderValue = 4096
	MaxRequestBody = 16 << 10
	MaxChecks      = 10
	maxCheckText   = 500
)

// Methods are the request methods a check can use.
var Methods = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"}

// Header is one request header. Value is left out when it is shown to people,
// because headers are where tokens go.
type Header struct {
	Name  string `json:"name"`
	Value string `json:"value,omitempty"`
}

// Check is something the response has to satisfy besides its status.
type Check struct {
	// Kind is contains, not_contains, or json.
	Kind string `json:"kind"`
	// Path points into a JSON response, like data.items[0].status.
	Path string `json:"path,omitempty"`
	// Op compares the value at Path: equals, not_equals, contains, greater,
	// less, or exists.
	Op    string `json:"op,omitempty"`
	Value string `json:"value,omitempty"`
}

// Options are what a check can do beyond a plain GET. The zero value is one.
type Options struct {
	Method  string   `json:"method,omitempty"`
	Headers []Header `json:"headers,omitempty"`
	Body    string   `json:"body,omitempty"`
	Checks  []Check  `json:"checks,omitempty"`
}

// IsZero reports whether the options ask for nothing beyond a plain GET.
func (o *Options) IsZero() bool {
	return o == nil || ((o.Method == "" || o.Method == http.MethodGet) && len(o.Headers) == 0 && o.Body == "" && len(o.Checks) == 0)
}

// WithoutValues returns a copy that names its headers but not their values.
func (o *Options) WithoutValues() *Options {
	if o == nil {
		return nil
	}
	c := *o
	c.Headers = nil
	for _, h := range o.Headers {
		c.Headers = append(c.Headers, Header{Name: h.Name})
	}
	return &c
}

// Headers that describe the connection or are worked out from the request.
var reservedHeaders = []string{"Host", "Content-Length", "Transfer-Encoding", "Connection", "Upgrade", "Te", "Trailer", "Keep-Alive", "Proxy-Authorization", "Proxy-Connection", "Accept-Encoding", "Expect"}

// Normalize cleans the options and says what is wrong with them.
func (o *Options) Normalize() error {
	o.Method = strings.ToUpper(strings.TrimSpace(o.Method))
	if o.Method == "" {
		o.Method = http.MethodGet
	}
	if !slices.Contains(Methods, o.Method) {
		return fmt.Errorf("method must be one of %s", strings.Join(Methods, ", "))
	}
	if len(o.Headers) > MaxHeaders {
		return fmt.Errorf("at most %d headers", MaxHeaders)
	}
	seen := map[string]bool{}
	for i := range o.Headers {
		h := &o.Headers[i]
		h.Name = textproto.CanonicalMIMEHeaderKey(strings.TrimSpace(h.Name))
		h.Value = strings.TrimSpace(h.Value)
		switch {
		case !httpguts.ValidHeaderFieldName(h.Name):
			return fmt.Errorf("%q isn't a valid header name", h.Name)
		case slices.Contains(reservedHeaders, h.Name):
			return fmt.Errorf("the %s header is set for you", h.Name)
		case seen[h.Name]:
			return fmt.Errorf("the %s header is there twice", h.Name)
		case len(h.Value) > maxHeaderValue || !httpguts.ValidHeaderFieldValue(h.Value):
			return fmt.Errorf("the value of %s isn't a valid header value", h.Name)
		}
		seen[h.Name] = true
	}
	if len(o.Body) > MaxRequestBody {
		return fmt.Errorf("the request body must be %d KB or smaller", MaxRequestBody>>10)
	}
	if o.Body != "" && (o.Method == http.MethodGet || o.Method == http.MethodHead) {
		return fmt.Errorf("a %s request has no body", o.Method)
	}
	if len(o.Checks) > MaxChecks {
		return fmt.Errorf("at most %d response checks", MaxChecks)
	}
	if len(o.Checks) > 0 && o.Method == http.MethodHead {
		return errors.New("a HEAD response has no body to check")
	}
	for i := range o.Checks {
		if err := o.Checks[i].normalize(); err != nil {
			return err
		}
	}
	return nil
}

func (c *Check) normalize() error {
	if len(c.Value) > maxCheckText || len(c.Path) > maxCheckText {
		return fmt.Errorf("response checks must be %d characters or fewer", maxCheckText)
	}
	switch c.Kind {
	case "contains", "not_contains":
		c.Path, c.Op = "", ""
		if strings.TrimSpace(c.Value) == "" {
			return errors.New("say what text to look for")
		}
		return nil
	case "json":
	default:
		return errors.New("a response check is contains, not_contains, or json")
	}
	c.Path = strings.TrimSpace(c.Path)
	if _, err := parsePath(c.Path); err != nil {
		return err
	}
	switch c.Op {
	case "exists":
		c.Value = ""
	case "equals", "not_equals":
	case "contains":
		if c.Value == "" {
			return fmt.Errorf("say what %s should contain", c.Path)
		}
	case "greater", "less":
		if _, err := strconv.ParseFloat(strings.TrimSpace(c.Value), 64); err != nil {
			return fmt.Errorf("compare %s with a number", c.Path)
		}
	default:
		return errors.New("a JSON check uses equals, not_equals, contains, greater, less, or exists")
	}
	return nil
}

// verify runs the checks on a response body. cut says the body was longer
// than what was read.
func verify(checks []Check, body []byte, cut bool) error {
	var doc any
	parsed := false
	for _, c := range checks {
		switch c.Kind {
		case "contains":
			if !bytes.Contains(body, []byte(c.Value)) {
				if cut {
					return fmt.Errorf("%s isn't in the first %d KB of the response", quote(c.Value), maxBodyBytes>>10)
				}
				return fmt.Errorf("the response doesn't contain %s", quote(c.Value))
			}
		case "not_contains":
			if bytes.Contains(body, []byte(c.Value)) {
				return fmt.Errorf("the response contains %s", quote(c.Value))
			}
		case "json":
			if !parsed {
				if cut {
					return fmt.Errorf("the response is over %d KB, too big to check as JSON", maxBodyBytes>>10)
				}
				dec := json.NewDecoder(bytes.NewReader(body))
				dec.UseNumber()
				if dec.Decode(&doc) != nil {
					return errors.New("the response isn't valid JSON")
				}
				parsed = true
			}
			if err := c.verifyJSON(doc); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c Check) verifyJSON(doc any) error {
	steps, err := parsePath(c.Path)
	if err != nil {
		return err
	}
	v := doc
	for _, s := range steps {
		found := false
		switch at := v.(type) {
		case map[string]any:
			v, found = at[s.key]
			found = found && !s.isIndex
		case []any:
			if s.isIndex && s.index < len(at) {
				v, found = at[s.index], true
			}
		}
		if !found {
			return fmt.Errorf("%s isn't in the response", c.Path)
		}
	}
	if c.Op == "exists" {
		return nil
	}
	got := jsonText(v)
	want := strings.TrimSpace(c.Value)
	a, aErr := strconv.ParseFloat(got, 64)
	b, bErr := strconv.ParseFloat(want, 64)
	_, isNumber := v.(json.Number)
	switch c.Op {
	case "equals", "not_equals":
		same := got == c.Value || got == want
		if isNumber && bErr == nil {
			same = a == b
		}
		if same == (c.Op == "equals") {
			return nil
		}
		if c.Op == "equals" {
			return fmt.Errorf("%s is %s, expected %s", c.Path, quote(got), quote(c.Value))
		}
		return fmt.Errorf("%s is %s", c.Path, quote(got))
	case "contains":
		if list, ok := v.([]any); ok {
			for _, item := range list {
				if jsonText(item) == c.Value {
					return nil
				}
			}
		} else if strings.Contains(got, c.Value) {
			return nil
		}
		return fmt.Errorf("%s doesn't contain %s", c.Path, quote(c.Value))
	default: // greater, less
		if aErr != nil {
			return fmt.Errorf("%s is %s, not a number", c.Path, quote(got))
		}
		if c.Op == "greater" && a > b || c.Op == "less" && a < b {
			return nil
		}
		return fmt.Errorf("%s is %s, expected %s than %s", c.Path, got, c.Op, want)
	}
}

// jsonText is a JSON value as a person would type it: strings without quotes.
func jsonText(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	raw, _ := json.Marshal(v)
	return string(raw)
}

func quote(s string) string {
	if r := []rune(s); len(r) > 80 {
		s = string(r[:80]) + "…"
	}
	return `"` + s + `"`
}

type pathStep struct {
	key     string
	index   int
	isIndex bool
}

// parsePath reads paths like data.items[0].name and $["odd.key"]. A bare $ is
// the whole document.
func parsePath(p string) ([]pathStep, error) {
	bad := fmt.Errorf("%q isn't a JSON path; write it like data.items[0].status", p)
	if p == "" {
		return nil, errors.New("say which JSON value to check, like data.status")
	}
	rest := p
	first := true
	if rest == "$" || strings.HasPrefix(rest, "$.") || strings.HasPrefix(rest, "$[") {
		rest, first = rest[1:], false
	}
	var steps []pathStep
	for rest != "" {
		if rest[0] == '[' {
			if len(rest) > 1 && (rest[1] == '"' || rest[1] == '\'') {
				end := strings.Index(rest[2:], string(rest[1])+"]")
				if end < 0 {
					return nil, bad
				}
				steps = append(steps, pathStep{key: rest[2 : 2+end]})
				rest = rest[2+end+2:]
			} else {
				end := strings.IndexByte(rest, ']')
				if end < 0 {
					return nil, bad
				}
				n, err := strconv.Atoi(rest[1:end])
				if err != nil || n < 0 {
					return nil, bad
				}
				steps = append(steps, pathStep{index: n, isIndex: true})
				rest = rest[end+1:]
			}
			first = false
			continue
		}
		if !first {
			if rest[0] != '.' {
				return nil, bad
			}
			rest = rest[1:]
		}
		end := strings.IndexAny(rest, ".[")
		if end < 0 {
			end = len(rest)
		}
		if end == 0 {
			return nil, bad
		}
		steps = append(steps, pathStep{key: rest[:end]})
		rest, first = rest[end:], false
	}
	return steps, nil
}

// SameOrigin reports whether two URLs go to the same place over the same
// scheme, so headers meant for one may go to the other.
func SameOrigin(a, b string) bool {
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)
	return errA == nil && errB == nil && sameOrigin(ua, ub)
}

func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}
