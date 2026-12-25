// Package collect adapts upstream quota responses to T3 Code windows.
package collect

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"math"
	"net/http"
	"os/exec"
	"quota-mux/internal/config"
	"quota-mux/internal/quota"
	"strings"
	"sync"
	"time"
)

const maxOutput = 4 << 20

var (
	ErrInvalidData = errors.New("invalid upstream quota data")
	ErrBusiness    = errors.New("upstream rejected quota request")
	ErrAuth        = errors.New("upstream authentication failed")
	ErrHTTP        = errors.New("upstream HTTP request failed")
	ErrCommand     = errors.New("agy command failed")
	ErrTooLarge    = errors.New("upstream response exceeds 4 MiB")
)

type Collector struct {
	client          *http.Client
	agyTransport    *http.Transport
	gingkooSessions sync.Map // source ID -> *gingkooSession
}

func New() *Collector {
	// The service's per-probe context owns the configurable timeout.
	return &Collector{
		client:       &http.Client{CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }},
		agyTransport: &http.Transport{Proxy: anonymousProxyFromEnvironment},
	}
}
func (c *Collector) Collect(ctx context.Context, s config.Source) (quota.Reading, error) {
	var r quota.Reading
	var err error
	switch s.Type {
	case "gingkoo":
		return c.collectGingkoo(ctx, s)
	case "antigravity":
		if err := c.checkAgyService(ctx); err != nil {
			return quota.Reading{}, err
		}
		var b []byte
		b, err = runCommand(ctx, s.Binary)
		if err == nil {
			r, err = parseAntigravity(b)
		}
	case "minimax", "glm":
		var b []byte
		b, err = c.get(ctx, s)
		if err == nil {
			if s.Type == "minimax" {
				r, err = parseMiniMax(b, time.Now().UTC())
			} else {
				r, err = parseGLM(b)
			}
		}
	default:
		err = ErrInvalidData
	}
	return r, err
}
func (c *Collector) get(ctx context.Context, s config.Source) ([]byte, error) {
	resp, err := c.request(ctx, http.MethodGet, s.Endpoint, s.APIKey, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return readJSONResponse(ctx, resp)
}

// Never return a transport error containing a URL, ticket or credentials.
func (c *Collector) request(ctx context.Context, method, address, bearer string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, address, body)
	if err != nil {
		return nil, ErrHTTP
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrHTTP
	}
	return resp, nil
}

func readJSONResponse(ctx context.Context, resp *http.Response) ([]byte, error) {
	if resp.StatusCode != http.StatusOK {
		return nil, ErrHTTP
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxOutput+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrHTTP
	}
	if len(b) > maxOutput {
		return nil, ErrTooLarge
	}
	return b, nil
}

type boundedOutput struct {
	buffer   bytes.Buffer
	overflow bool
	cancel   context.CancelFunc
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	if len(p) > maxOutput-b.buffer.Len() {
		b.overflow = true
		b.cancel()
		return 0, ErrTooLarge
	}
	return b.buffer.Write(p)
}
func runCommand(ctx context.Context, binary string) ([]byte, error) {
	binary, err := findAgy(binary, agyCandidates())
	if err != nil {
		return nil, err
	}
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(child, binary, "usage", "--json")
	configureProcess(cmd)
	out := &boundedOutput{cancel: cancel}
	cmd.Stdout = out
	cmd.Stderr = io.Discard
	cmd.WaitDelay = 250 * time.Millisecond
	err = cmd.Run()
	if out.overflow {
		return nil, ErrTooLarge
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, ErrCommand
	}
	return out.buffer.Bytes(), nil
}
func decode(b []byte, v any) error {
	if json.Unmarshal(b, v) != nil {
		return ErrInvalidData
	}
	return nil
}
func validText(s string) bool {
	return strings.TrimSpace(s) == s && s != "" && !strings.ContainsAny(s, "\r\n\x00")
}
func percent(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 100 }
func validate(r quota.Reading) (quota.Reading, error) {
	if len(r.Windows) == 0 {
		return quota.Reading{}, ErrInvalidData
	}
	seen := map[string]bool{}
	for _, w := range r.Windows {
		if !validText(w.ID) || !validText(w.Label) || seen[w.ID] || !percent(w.UsedPercent) {
			return quota.Reading{}, ErrInvalidData
		}
		seen[w.ID] = true
	}
	return r, nil
}
func resetString(s string) (string, error) {
	if s == "" {
		return "", nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return "", ErrInvalidData
	}
	if t.Unix() <= 0 {
		return "", nil
	}
	return t.UTC().Format(time.RFC3339Nano), nil
}
func resetMillis(ms *int64) (string, error) {
	if ms == nil || *ms == 0 {
		return "", nil
	}
	if *ms < 0 || *ms > 253402300799999 {
		return "", ErrInvalidData
	}
	return time.UnixMilli(*ms).UTC().Format(time.RFC3339Nano), nil
}
