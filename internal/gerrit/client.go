package gerrit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// xssiPrefix is prepended by Gerrit to every JSON response.
var xssiPrefix = []byte(")]}'")

// ChangeOptions are the change query options needed to compute metrics.
var ChangeOptions = []string{
	"DETAILED_ACCOUNTS",
	"ALL_REVISIONS",
	"CURRENT_COMMIT",
	"MESSAGES",
	"DETAILED_LABELS",
}

// Client talks to the anonymous Gerrit REST API.
type Client struct {
	BaseURL    string
	UserAgent  string
	HTTPClient *http.Client
	// MaxRetries for 429, 5xx and network errors.
	MaxRetries int
	// sem limits concurrent requests.
	sem chan struct{}
}

// NewClient returns a client allowing at most `parallel` requests at once.
func NewClient(baseURL, userAgent string, parallel int) *Client {
	if parallel < 1 {
		parallel = 1
	}
	return &Client{
		BaseURL:    strings.TrimRight(baseURL, "/"),
		UserAgent:  userAgent,
		HTTPClient: &http.Client{Timeout: 5 * time.Minute},
		MaxRetries: 6,
		sem:        make(chan struct{}, parallel),
	}
}

// HTTPError is returned for non-retryable HTTP status codes.
type HTTPError struct {
	Status int
	URL    string
	Body   string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("GET %s: HTTP %d: %s", e.URL, e.Status, e.Body)
}

func (c *Client) get(ctx context.Context, path string, query url.Values, out any) error {
	u := c.BaseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}

	var lastErr error
	for attempt := 0; attempt <= c.MaxRetries; attempt++ {
		if attempt > 0 {
			if err := sleep(ctx, backoff(attempt, lastErr)); err != nil {
				return err
			}
		}
		body, err := c.do(ctx, u)
		if err == nil {
			return decode(body, out)
		}
		lastErr = err
		var he *HTTPError
		if errors.As(err, &he) && he.Status != http.StatusTooManyRequests && he.Status < 500 {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return fmt.Errorf("giving up after %d attempts: %w", c.MaxRetries+1, lastErr)
}

type retryAfterError struct {
	*HTTPError
	after time.Duration
}

func (c *Client) do(ctx context.Context, u string) ([]byte, error) {
	select {
	case c.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-c.sem }()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", c.UserAgent)
	req.Header.Set("Accept", "application/json")

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		he := &HTTPError{Status: resp.StatusCode, URL: u, Body: truncate(string(body), 200)}
		if s := resp.Header.Get("Retry-After"); s != "" {
			if secs, err := strconv.Atoi(s); err == nil {
				return nil, &retryAfterError{he, time.Duration(secs) * time.Second}
			}
		}
		return nil, he
	}
	return body, nil
}

func (e *retryAfterError) Unwrap() error { return e.HTTPError }

func decode(body []byte, out any) error {
	body = bytes.TrimPrefix(bytes.TrimSpace(body), xssiPrefix)
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decoding response: %w (body starts with %q)", err, truncate(string(body), 80))
	}
	return nil
}

func backoff(attempt int, err error) time.Duration {
	var ra *retryAfterError
	if errors.As(err, &ra) && ra.after > 0 {
		return ra.after
	}
	d := time.Duration(1<<min(attempt, 7)) * time.Second // 2s .. 128s
	return d + time.Duration(rand.Int64N(int64(time.Second)))
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// ListProjects returns all projects whose name starts with prefix
// (anonymous users may not list projects by regular expression).
func (c *Client) ListProjects(ctx context.Context, prefix string) ([]Project, error) {
	var m map[string]Project
	q := url.Values{"p": {prefix}, "d": {""}, "type": {"ALL"}}
	if err := c.get(ctx, "/projects/", q, &m); err != nil {
		return nil, err
	}
	projects := make([]Project, 0, len(m))
	for name, p := range m {
		p.Name = name
		projects = append(projects, p)
	}
	sort.Slice(projects, func(i, j int) bool { return projects[i].Name < projects[j].Name })
	return projects, nil
}

// QueryChanges runs one page of a change query. Gerrit sorts results by
// "updated", most recent first; the last change has MoreChanges set when
// another page follows.
func (c *Client) QueryChanges(ctx context.Context, query string, start, limit int) ([]Change, error) {
	q := url.Values{
		"q": {query},
		"n": {strconv.Itoa(limit)},
		"o": ChangeOptions,
	}
	if start > 0 {
		q.Set("S", strconv.Itoa(start))
	}
	var changes []Change
	if err := c.get(ctx, "/changes/", q, &changes); err != nil {
		return nil, err
	}
	return changes, nil
}

// FormatTime formats t for the "after:" and "before:" query operators.
func FormatTime(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04:05")
}
