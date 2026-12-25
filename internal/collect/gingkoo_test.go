package collect

import (
	"errors"
	"io"
	"net/http"
	"quota-mux/internal/config"
	"quota-mux/internal/quota"
	"strings"
	"testing"
)

const (
	testStart    = "https://manager-llm.gingkoo.com/api/auth/oidc/authorize?app_module=token-io&return_to=%2F"
	testIAM      = "https://iam.gingkoo.com/application/o/ai-gateway-manager/authorize/?client_id=test&response_type=code&redirect_uri=https%3A%2F%2Fmanager-llm.gingkoo.com%2Fapi%2Fauth%2Foidc%2Fcallback&state=private-state&code_challenge=test&code_challenge_method=S256&scope=openid+profile+email"
	testCallback = "https://manager-llm.gingkoo.com/api/auth/oidc/callback?code=private-code&state=private-state"
	testReturn   = "https://token-io-llm.gingkoo.com/sso/callback?return_to=%2F&ticket=private-ticket"
	testExchange = "https://token-io-llm.gingkoo.com/portal-api/auth/oidc/exchange"
	testCredits  = "https://token-io-llm.gingkoo.com/portal-api/credits"
	testWeekly   = `{"code":"OK","data":{"accounts":[{"balance":9999}],"limits":[
		{"status":"inactive","window_size":604800,"used":1,"credit_amount":2},
		{"status":"active","window_size":86400,"used":2,"credit_amount":10},
		{"status":"active","window_size":604800,"credit_limit_name":"每周限额","used":3,"credit_amount":8000,"remaining":7997,"reset_at":"2030-01-07T00:00:00+08:00"}
	]}}`
)

type gingkooStep struct {
	url, auth string
	status    int
	result    string
}

type gingkooTransport func(*http.Request) (*http.Response, error)

func (f gingkooTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func gingkooLogin(iam, session string) []gingkooStep {
	return []gingkooStep{
		{testStart, "", 302, testIAM},
		{testIAM, "Bearer " + iam, 302, testCallback},
		{testCallback, "", 302, testReturn},
		{testExchange, "", 200, `{"code":"OK","data":{"token":"` + session + `","api_key":"unused"}}`},
	}
}

// Check each outgoing request before returning the next response. No request
// can reach the real IAM or portal during these tests.
func scriptedGingkoo(t *testing.T, steps []gingkooStep) *Collector {
	t.Helper()
	c := New()
	t.Cleanup(func() {
		if len(steps) > 0 {
			t.Errorf("%d expected requests missing", len(steps))
		}
	})
	c.client.Transport = gingkooTransport(func(r *http.Request) (*http.Response, error) {
		if len(steps) == 0 {
			t.Fatalf("unexpected request to %s", r.URL.Host)
		}
		next := steps[0]
		steps = steps[1:]
		if r.URL.String() != next.url || r.Header.Get("Authorization") != next.auth || r.Header.Get("Cookie") != "" || r.Header.Get("Referer") != "" {
			t.Fatalf("wrong destination or credentials at %s", r.URL.Host)
		}
		if next.url == testExchange {
			b, err := io.ReadAll(r.Body)
			r.Body.Close()
			if err != nil || r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" || string(b) != `{"ticket":"private-ticket"}` {
				t.Fatal("invalid ticket exchange")
			}
		} else if r.Method != "GET" {
			t.Fatal("expected GET")
		}
		h := make(http.Header)
		body := next.result
		if next.status == 302 {
			h.Set("Location", body)
			body = ""
		}
		return &http.Response{Request: r, StatusCode: next.status, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	return c
}

func TestGingkooWeeklySessionReuseAndRenewal(t *testing.T) {
	steps := gingkooLogin("key-a", "one")
	steps = append(steps, gingkooStep{testCredits, "Bearer one", 200, testWeekly}, gingkooStep{testCredits, "Bearer one", 401, "expired"})
	steps = append(steps, gingkooLogin("key-a", "two")...)
	steps = append(steps, gingkooStep{testCredits, "Bearer two", 200, testWeekly}, gingkooStep{testCredits, "Bearer two", 200, testWeekly})
	c := scriptedGingkoo(t, steps)
	src := config.Source{ID: "io", Type: "gingkoo", APIKey: "key-a"}
	want := quota.Window{ID: "weekly", Kind: "weekly", Label: "Weekly", UsedPercent: 0.0375, ResetsAt: "2030-01-06T16:00:00Z"}
	for range 3 {
		r, err := c.Collect(t.Context(), src)
		if err != nil || len(r.Windows) != 1 || r.Windows[0] != want {
			t.Fatalf("weekly: %+v, %v", r, err)
		}
	}
}

func TestGingkooSeparatesAccountsAndRotatedTokens(t *testing.T) {
	var steps []gingkooStep
	for _, token := range []string{"a", "b", "rotated"} {
		steps = append(steps, gingkooLogin(token, "portal-"+token)...)
		steps = append(steps, gingkooStep{testCredits, "Bearer portal-" + token, 200, testWeekly})
	}
	steps = append(steps, gingkooStep{testCredits, "Bearer portal-b", 200, testWeekly})
	c := scriptedGingkoo(t, steps)
	for _, s := range []struct{ id, token string }{{"one", "a"}, {"two", "b"}, {"one", "rotated"}, {"two", "b"}} {
		if _, err := c.Collect(t.Context(), config.Source{Type: "gingkoo", ID: s.id, APIKey: s.token}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGingkooRejectsInvalidLogin(t *testing.T) {
	for _, tc := range []struct {
		name     string
		step     int
		status   int
		response string
	}{
		{"wrong IAM origin", 0, 302, strings.Replace(testIAM, "iam.gingkoo.com", "iam.gingkoo.com.example.org", 1)},
		{"wrong IAM scheme", 0, 302, strings.Replace(testIAM, "https:", "http:", 1)},
		{"wrong IAM path", 0, 302, strings.Replace(testIAM, "/authorize/", "/other/", 1)},
		{"wrong callback parameter", 0, 302, strings.Replace(testIAM, "manager-llm.gingkoo.com", "example.org", 1)},
		{"repeated state", 0, 302, testIAM + "&state=other"},
		{"login required", 1, 302, "https://iam.gingkoo.com/login?next=private"},
		{"injected callback", 1, 302, strings.Replace(testCallback, "manager-llm.gingkoo.com", "example.org", 1)},
		{"wrong state", 1, 302, strings.Replace(testCallback, "private-state", "incorrect", 1)},
		{"denied", 1, 302, testCallback + "&error=access_denied"},
		{"wrong portal", 2, 302, strings.Replace(testReturn, "token-io-llm.gingkoo.com", "example.org", 1)},
		{"missing ticket", 2, 302, "https://token-io-llm.gingkoo.com/sso/callback"},
		{"exchange redirect", 3, 302, "https://example.org/?private"},
		{"missing session", 3, 200, `{"code":"OK","data":{"api_key":"private"}}`},
		{"exchange failed", 3, 200, `{"code":"FAILED","message":"private","data":{"token":"private"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps := gingkooLogin("private-iam", "private-session")[:tc.step+1]
			steps[tc.step].status, steps[tc.step].result = tc.status, tc.response
			_, err := scriptedGingkoo(t, steps).Collect(t.Context(), config.Source{Type: "gingkoo", ID: "io", APIKey: "private-iam"})
			if err == nil || strings.Contains(err.Error(), "private") {
				t.Fatalf("unsafe or missing error %v", err)
			}
		})
	}
}

func TestGingkooTransientFailureKeepsSession(t *testing.T) {
	steps := append(gingkooLogin("key", "session"),
		gingkooStep{testCredits, "Bearer session", 503, "private"},
		gingkooStep{testCredits, "Bearer session", 200, testWeekly})
	c := scriptedGingkoo(t, steps)
	src := config.Source{Type: "gingkoo", ID: "io", APIKey: "key"}
	if _, err := c.Collect(t.Context(), src); !errors.Is(err, ErrHTTP) {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, err := c.Collect(t.Context(), src); err != nil {
		t.Fatal(err)
	}
}

func TestGingkooInvalidSessionRetriesOnlyOnce(t *testing.T) {
	steps := append(gingkooLogin("key", "first"),
		gingkooStep{testCredits, "Bearer first", 200, testWeekly},
		gingkooStep{testCredits, "Bearer first", 401, "expired"})
	steps = append(steps, gingkooLogin("key", "second")...)
	steps = append(steps, gingkooStep{testCredits, "Bearer second", 401, "private"})
	c := scriptedGingkoo(t, steps)
	src := config.Source{Type: "gingkoo", ID: "io", APIKey: "key"}
	if _, err := c.Collect(t.Context(), src); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Collect(t.Context(), src); !errors.Is(err, ErrAuth) {
		t.Fatalf("got %v, want authentication failure", err)
	}
}

func TestGingkooRejectsBadCredits(t *testing.T) {
	for name, body := range map[string]string{
		"business":       strings.Replace(testWeekly, `"OK"`, `"FAILED"`, 1),
		"missing weekly": `{"code":"OK","data":{"limits":[]}}`,
		"missing used":   strings.Replace(testWeekly, `"used":3,`, "", 1),
		"zero total":     strings.Replace(testWeekly, "8000", "0", 1),
		"negative used":  strings.Replace(testWeekly, `"used":3`, `"used":-1`, 1),
		"invalid reset":  strings.Replace(testWeekly, "2030-01-07", "invalid", 1),
	} {
		t.Run(name, func(t *testing.T) {
			steps := append(gingkooLogin("key", "session"), gingkooStep{testCredits, "Bearer session", 200, body})
			_, err := scriptedGingkoo(t, steps).Collect(t.Context(), config.Source{Type: "gingkoo", ID: "io", APIKey: "key"})
			if !errors.Is(err, ErrInvalidData) && !errors.Is(err, ErrBusiness) {
				t.Fatalf("unexpected error %v", err)
			}
		})
	}
}
