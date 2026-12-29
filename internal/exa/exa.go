// Package exa calls the Exa API. This file has what all calls share: requests,
// retries and errors.
//
// It follows 0g-router's backend/pkg/search/exa.go. Errors never carry the
// request, the response or the URL: callers log them.
package exa

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// maxErrorBody leaves room for an error that repeats the query.
	maxErrorBody = 64 << 10

	// requestTimeout bounds one attempt of a search, as in the router.
	requestTimeout = 5 * time.Second
	// maxRetries and retryBudget bound what a 429 can cost: the number of
	// further attempts, and the total wait between them.
	maxRetries  = 2
	retryBudget = 2 * time.Second
	// retryBackoff is the first wait when there is no Retry-After; it doubles.
	retryBackoff = 250 * time.Millisecond

	// After pingAfter without anything from Exa, a connection is checked with a
	// ping, and given up when no answer comes in time. This finds one that died
	// without a sign, as when a firewall forgets it. HTTP/2 puts all requests on
	// one connection, and one that times out does not close it: without the
	// pings, all would fail until the system gives up on the connection.
	//
	// Giving up fails every request on the connection, so searches and contents
	// each have their own. A search has little time: both waits fit in
	// requestTimeout. Contents can be slow, and a short stall must not end them.
	pingAfter         = 3 * time.Second
	searchPingTimeout = 1500 * time.Millisecond
	fetchPingTimeout  = 6 * time.Second
)

// MaxDuration is the longest Search can take.
const MaxDuration = (1+maxRetries)*requestTimeout + retryBudget

// ErrRefused is wrapped by the error for a request that Exa refuses, normally
// because of the query or the link in it. Trying again is no use. See refused for the doubt.
var ErrRefused = errors.New("exa: search refused")

// Client calls Exa. It is safe for concurrent use.
type Client struct {
	baseURL string
	apiKey  string
	http    *http.Client // for searches
	fetch   *http.Client // for contents
	sleep   func(context.Context, time.Duration) error
}

// New returns a client for baseURL. Only a certificate that leads to roots
// proves an https server, so https needs them: without, Go would read
// SSL_CERT_FILE and SSL_CERT_DIR.
func New(baseURL, apiKey string, roots *x509.CertPool) (*Client, error) {
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, errors.New("exa: base URL must be an http or https URL")
	}
	if u.Scheme == "https" && roots == nil {
		return nil, errors.New("exa: no root certificates")
	}
	if apiKey == "" {
		return nil, errors.New("exa: API key is empty")
	}
	// A redirect would send the query and the key to another host.
	stay := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	transport := func(pingTimeout time.Duration) *http.Transport {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.Proxy = nil // the default reads HTTPS_PROXY and the like
		t.TLSClientConfig = &tls.Config{RootCAs: roots}
		t.HTTP2 = &http.HTTP2Config{SendPingTimeout: pingAfter, PingTimeout: pingTimeout}
		return t
	}
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		apiKey:  apiKey,
		http:    &http.Client{Transport: transport(searchPingTimeout), Timeout: requestTimeout, CheckRedirect: stay},
		fetch:   &http.Client{Transport: transport(fetchPingTimeout), CheckRedirect: stay}, // Fetch sets a deadline
		sleep:   sleep,
	}, nil
}

// call is one request to Exa.
type call struct {
	path    string
	client  *http.Client
	maxBody int // of a successful reply
	payload []byte
}

// post makes a call, retrying when Exa answers 429. Exa limits the whole
// team per second, so a short wait is usually enough.
func (c *Client) post(ctx context.Context, call call) ([]byte, error) {
	budget := retryBudget
	for attempt := 0; ; attempt++ {
		body, status, retryAfter, err := c.once(ctx, call)
		if err != nil {
			return nil, err
		}
		if status == http.StatusOK {
			return body, nil
		}
		statusErr := fmt.Errorf("exa: status %d", status)
		if refused(status, body) {
			return nil, fmt.Errorf("%w: status %d", ErrRefused, status)
		}
		if status != http.StatusTooManyRequests || attempt == maxRetries {
			return nil, statusErr
		}
		wait, ok := retryWait(retryAfter, attempt, time.Now())
		if !ok || wait > budget {
			return nil, statusErr
		}
		budget -= wait
		if c.sleep(ctx, wait) != nil {
			return nil, statusErr
		}
	}
}

// refused reports whether an error reply counts as the request's fault and not
// as a failure of Exa or our account. Exa answers 403 for prohibited content,
// but also when the key lacks access, so there the tag in the body decides. A
// 400 or 422 can also mean that Exa no longer accepts our request format; every
// request then fails this way, which only an alert on the logged reason shows.
func refused(status int, body []byte) bool {
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return true
	case http.StatusForbidden:
		var reply struct {
			Tag string `json:"tag"`
		}
		return json.Unmarshal(body, &reply) == nil && reply.Tag == "PROHIBITED_CONTENT"
	}
	return false
}

// once makes one attempt. For a status other than 200, body is only the start
// of the reply and must not reach an error or a log.
func (c *Client) once(ctx context.Context, call call) (body []byte, status int, retryAfter string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+call.path, bytes.NewReader(call.payload))
	if err != nil {
		return nil, 0, "", errors.New("exa: cannot create request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("x-api-key", c.apiKey)

	resp, err := call.client.Do(req)
	if err != nil {
		return nil, 0, "", transportError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// Reading it also lets the connection be reused for the retry. The
		// status is known, so a reply that breaks off does not matter.
		body, _ = io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		return body, resp.StatusCode, resp.Header.Get("Retry-After"), nil
	}
	body, err = io.ReadAll(io.LimitReader(resp.Body, int64(call.maxBody)+1))
	if err != nil {
		return nil, 0, "", transportError(err)
	}
	if len(body) > call.maxBody {
		return nil, 0, "", errors.New("exa: response too large")
	}
	return body, http.StatusOK, "", nil
}

// transportError keeps only the kind of failure. *url.Error has the URL in it,
// and an HTTP parse error quotes what the server sent.
func transportError(err error) error {
	var timeout interface{ Timeout() bool }
	var op *net.OpError
	switch {
	case errors.Is(err, context.Canceled):
		return errors.New("exa: canceled")
	case errors.As(err, &timeout) && timeout.Timeout():
		return errors.New("exa: timeout")
	case errors.As(err, &op) && op.Op == "dial":
		return errors.New("exa: cannot connect")
	default:
		return errors.New("exa: request failed")
	}
}

// retryWait is how long to wait before retrying a 429: Retry-After (seconds or
// an HTTP date) when present, otherwise a backoff with up to 50% jitter so that
// requests refused together do not return together. ok is false for a header
// that makes no sense.
func retryWait(retryAfter string, attempt int, now time.Time) (wait time.Duration, ok bool) {
	retryAfter = strings.TrimSpace(retryAfter)
	if retryAfter == "" {
		base := retryBackoff << attempt
		return base + time.Duration(rand.Int63n(int64(base)/2+1)), true
	}
	if secs, err := strconv.Atoi(retryAfter); err == nil {
		// The upper bound keeps the multiplication from overflowing.
		return time.Duration(min(secs, 3600)) * time.Second, secs >= 0
	}
	if at, err := http.ParseTime(retryAfter); err == nil {
		return max(0, at.Sub(now)), true
	}
	return 0, false
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
