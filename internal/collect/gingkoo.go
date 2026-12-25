package collect

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"net/http"
	"net/url"
	"quota-mux/internal/config"
	"quota-mux/internal/quota"
	"strings"
	"sync"
)

const (
	gingkooStart    = "https://manager-llm.gingkoo.com/api/auth/oidc/authorize?app_module=token-io&return_to=%2F"
	gingkooIAM      = "https://iam.gingkoo.com/application/o/ai-gateway-manager/authorize/"
	gingkooCallback = "https://manager-llm.gingkoo.com/api/auth/oidc/callback"
	gingkooPortal   = "https://token-io-llm.gingkoo.com"
)

// Keep the portal session in memory only. Login and renewal serialize per
// source, so an unavailable account cannot block other sources.
type gingkooSession struct {
	mu     sync.Mutex
	apiKey string
	token  string
}

func (c *Collector) collectGingkoo(ctx context.Context, s config.Source) (quota.Reading, error) {
	value, _ := c.gingkooSessions.LoadOrStore(s.ID, &gingkooSession{})
	session := value.(*gingkooSession)
	session.mu.Lock()
	defer session.mu.Unlock()

	// Let the portal decide when a session expires. Only a rejected cached
	// session warrants a new login within the same probe.
	if session.apiKey == s.APIKey && session.token != "" {
		r, err := c.gingkooCredits(ctx, session.token)
		if err != ErrAuth {
			return r, err
		}
	}
	session.token = ""
	token, err := c.loginGingkoo(ctx, s.APIKey)
	if err != nil {
		return quota.Reading{}, err
	}
	r, err := c.gingkooCredits(ctx, token)
	if err != ErrAuth {
		session.apiKey, session.token = s.APIKey, token
	}
	return r, err
}

type gingkooHop struct {
	address string
	url.Values
}

// Keep the original encoding of the query, but never send a credential or
// authorization code to a different origin or path.
func (c *Collector) gingkooRedirect(ctx context.Context, address, bearer, target string) (*gingkooHop, error) {
	resp, err := c.request(ctx, http.MethodGet, address, bearer, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect:
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, ErrAuth
	default:
		return nil, ErrHTTP
	}
	base, raw, ok := strings.Cut(resp.Header.Get("Location"), "?")
	if !ok || base != target || strings.Contains(raw, "#") {
		return nil, ErrAuth
	}
	q, err := url.ParseQuery(raw)
	if err != nil || q.Has("error") {
		return nil, ErrAuth
	}
	for _, values := range q {
		if len(values) != 1 {
			return nil, ErrAuth
		}
	}
	return &gingkooHop{address: target + "?" + raw, Values: q}, nil
}

func (c *Collector) loginGingkoo(ctx context.Context, apiKey string) (string, error) {
	auth, err := c.gingkooRedirect(ctx, gingkooStart, "", gingkooIAM)
	if err != nil {
		return "", err
	}
	if auth.Get("redirect_uri") != gingkooCallback || auth.Get("response_type") != "code" || auth.Get("state") == "" {
		return "", ErrAuth
	}
	callback, err := c.gingkooRedirect(ctx, auth.address, apiKey, gingkooCallback)
	if err != nil {
		return "", err
	}
	if callback.Get("state") != auth.Get("state") || callback.Get("code") == "" {
		return "", ErrAuth
	}
	result, err := c.gingkooRedirect(ctx, callback.address, "", gingkooPortal+"/sso/callback")
	if err != nil {
		return "", err
	}
	if !validText(result.Get("ticket")) {
		return "", ErrAuth
	}
	payload, err := json.Marshal(map[string]string{"ticket": result.Get("ticket")})
	if err != nil {
		return "", ErrInvalidData
	}
	resp, err := c.request(ctx, http.MethodPost, gingkooPortal+"/portal-api/auth/oidc/exchange", "", bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var exchange struct {
		Token string `json:"token"`
	}
	if err := readGingkoo(ctx, resp, &exchange); err != nil {
		return "", err
	}
	if !validText(exchange.Token) || exchange.Token == apiKey {
		return "", ErrInvalidData
	}
	return exchange.Token, nil
}

func readGingkoo[T any](ctx context.Context, resp *http.Response, data *T) error {
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return ErrAuth
	}
	b, err := readJSONResponse(ctx, resp)
	if err != nil {
		return err
	}
	var result struct {
		Code string `json:"code"`
		Data T      `json:"data"`
	}
	if err := decode(b, &result); err != nil {
		return err
	}
	switch result.Code {
	case "OK":
		*data = result.Data
		return nil
	case "UNAUTHORIZED":
		return ErrAuth
	default:
		return ErrBusiness
	}
}

func (c *Collector) gingkooCredits(ctx context.Context, token string) (quota.Reading, error) {
	resp, err := c.request(ctx, http.MethodGet, gingkooPortal+"/portal-api/credits", token, nil)
	if err != nil {
		return quota.Reading{}, err
	}
	defer resp.Body.Close()
	var data struct {
		Limits []struct {
			Status     string   `json:"status"`
			WindowSize int      `json:"window_size"`
			Amount     float64  `json:"credit_amount"`
			Used       *float64 `json:"used"`
			Reset      string   `json:"reset_at"`
		} `json:"limits"`
	}
	if err := readGingkoo(ctx, resp, &data); err != nil {
		return quota.Reading{}, err
	}
	var r quota.Reading
	for _, limit := range data.Limits {
		if limit.Status != "active" || limit.WindowSize != 7*24*60*60 {
			continue
		}
		if limit.Amount <= 0 || limit.Used == nil || *limit.Used < 0 {
			return quota.Reading{}, ErrInvalidData
		}
		reset, err := resetString(limit.Reset)
		if err != nil {
			return quota.Reading{}, err
		}
		r.Windows = append(r.Windows, quota.Window{
			ID: "weekly", Kind: "weekly", Label: "Weekly",
			UsedPercent: min(100, *limit.Used/limit.Amount*100), ResetsAt: reset,
		})
	}
	return validate(r)
}
