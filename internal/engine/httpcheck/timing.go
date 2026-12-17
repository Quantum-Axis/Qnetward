package httpcheck

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http/httptrace"
	"sync"
	"time"
)

// Timing splits a request's duration into what it was spent on, in
// milliseconds. Redirects add to the same numbers.
type Timing struct {
	// DNS is looking up the name; 0 for an IP address.
	DNS float64 `json:"dns_ms"`
	// Connect is opening the TCP connection.
	Connect float64 `json:"connect_ms"`
	// TLS is the handshake; 0 over plain http.
	TLS float64 `json:"tls_ms"`
	// Wait is from the request until the server's first byte.
	Wait float64 `json:"wait_ms"`
	// Download is reading the rest of the response.
	Download float64 `json:"download_ms"`
}

// tracer follows a request through its stages. The hooks can run on several
// goroutines, since more than one address may be tried at once.
type tracer struct {
	mu    sync.Mutex
	t     Timing
	stage string
	since time.Time
	doing *float64
}

// enter closes the running stage and starts the next.
func (tr *tracer) enter(stage string, into *float64) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	// A second address tried in parallel is still the same stage.
	if tr.stage == stage {
		return
	}
	now := time.Now()
	if tr.doing != nil {
		*tr.doing += float64(now.Sub(tr.since)) / float64(time.Millisecond)
	}
	tr.stage, tr.since, tr.doing = stage, now, into
}

func (tr *tracer) finish() Timing {
	tr.enter("", nil)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.t
}

const (
	stageDNS      = "looking up the name"
	stageConnect  = "connecting"
	stageTLS      = "in the TLS handshake"
	stageWait     = "waiting for the server to answer"
	stageDownload = "reading the response"
)

func (tr *tracer) trace(ctx context.Context) context.Context {
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		DNSStart:             func(httptrace.DNSStartInfo) { tr.enter(stageDNS, &tr.t.DNS) },
		ConnectStart:         func(string, string) { tr.enter(stageConnect, &tr.t.Connect) },
		TLSHandshakeStart:    func() { tr.enter(stageTLS, &tr.t.TLS) },
		TLSHandshakeDone:     func(tls.ConnectionState, error) {},
		GotConn:              func(httptrace.GotConnInfo) { tr.enter(stageWait, &tr.t.Wait) },
		GotFirstResponseByte: func() { tr.enter(stageDownload, &tr.t.Download) },
	})
}

// explain says what a request that ran out of time was doing.
func (tr *tracer) explain(err error, timeout time.Duration) error {
	tr.mu.Lock()
	stage := tr.stage
	tr.mu.Unlock()
	var timed interface{ Timeout() bool }
	if stage != "" && (errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timed) && timed.Timeout())) {
		return fmt.Errorf("timed out after %g seconds %s", timeout.Seconds(), stage)
	}
	return err
}
