package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDefaultsAndIndependentKeys(t *testing.T) {
	t.Setenv("MINIMAX_API_KEY", "must-not-use")
	c, err := Parse([]byte(`{"sources":[{"id":"a","type":"minimax","api_key":"key-a"},{"id":"b","type":"minimax","api_key":"key-b"},{"id":"g","type":"glm","enabled":false}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != "127.0.0.1:8787" || c.RefreshInterval != time.Minute || c.ActiveRefreshInterval != 5*time.Minute || c.IdleRefreshInterval != time.Hour || c.ActivityWindow != time.Hour || c.Timeout != 30*time.Second || c.MaxStale != 2*time.Hour {
		t.Fatalf("wrong defaults: %+v", c)
	}
	if !c.Sources[0].Enabled || c.Sources[2].Enabled || c.Sources[0].APIKey != "key-a" || c.Sources[1].APIKey != "key-b" || c.Sources[0].Label != "a" {
		t.Fatal("source defaults or isolation broken")
	}
}

func TestGingkooSources(t *testing.T) {
	c, err := Parse([]byte(`{"sources":[
		{"id":"gingkoo","type":"gingkoo","api_key":"test-a"},
		{"id":"other","type":"gingkoo","enabled":false,"api_key":""}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Sources) != 2 || !c.Sources[0].Enabled || c.Sources[1].Enabled {
		t.Fatal("wrong account defaults")
	}
	if s := c.Sources[0]; s.Label != "gingkoo" || s.ProviderInstanceID != "gingkoo" || s.APIKey != "test-a" || s.Endpoint != "" {
		t.Fatal("wrong gingkoo identity, credential or endpoint")
	}
}

func TestCachePathDefaultsAndResolution(t *testing.T) {
	dir := t.TempDir()
	homeDir := filepath.Join(dir, "home")
	t.Setenv("HOME", homeDir)
	path := filepath.Join(dir, "settings.json")
	cacheHome := filepath.Join(dir, "xdg-cache")
	defaultPath := filepath.Join(homeDir, ".cache", "quota-mux", "cache.json")
	for _, tc := range []struct{ name, input, cacheHome, want string }{
		{"empty XDG", `{}`, "", defaultPath},
		{"absolute XDG", `{}`, cacheHome, filepath.Join(cacheHome, "quota-mux", "cache.json")},
		{"relative XDG ignored", `{}`, "relative/cache", defaultPath},
		{"relative override", `{"cache_file":"state/usage.json"}`, cacheHome, filepath.Join(dir, "state/usage.json")},
		{"absolute override", `{"cache_file":"/tmp/quota-mux-custom-cache.json"}`, cacheHome, "/tmp/quota-mux-custom-cache.json"},
		{"disabled", `{"cache_file":""}`, cacheHome, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_CACHE_HOME", tc.cacheHome)
			if err := os.WriteFile(path, []byte(tc.input), 0600); err != nil {
				t.Fatal(err)
			}
			c, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if c.CacheFile != tc.want {
				t.Fatalf("cache path %q, want %q", c.CacheFile, tc.want)
			}
		})
	}
	if err := os.WriteFile(path, []byte(`{"cache_file":"settings.json"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("cache can overwrite configuration")
	}
}

func TestRejectInvalidConfigWithoutLeakingSecrets(t *testing.T) {
	t.Setenv("MINIMAX_API_KEY", "ambient-secret")
	for name, input := range map[string]string{
		"unknown":                       `{"secret-value":1}`,
		"duplicate json key":            `{"api_token":"secret-value","api_token":"x"}`,
		"null":                          `null`,
		"null sources":                  `{"sources":null}`,
		"trailing":                      `{} {}`,
		"duplicate source":              `{"sources":[{"id":"a","type":"antigravity"},{"id":"a","type":"antigravity"}]}`,
		"blank id":                      `{"sources":[{"id":" ","type":"antigravity"}]}`,
		"unknown type":                  `{"sources":[{"id":"a","type":"secret-value"}]}`,
		"missing key":                   `{"sources":[{"id":"a","type":"minimax"}]}`,
		"missing gingkoo key":           `{"sources":[{"id":"a","type":"gingkoo"}]}`,
		"invalid gingkoo key":           `{"sources":[{"id":"a","type":"gingkoo","api_key":"secret-value\r\nInjected"}]}`,
		"obsolete gingkoo credential":   `{"sources":[{"id":"a","type":"gingkoo","api_key":"key","iam_token":"secret-value"}]}`,
		"custom gingkoo endpoint":       `{"sources":[{"id":"a","type":"gingkoo","api_key":"secret-value","endpoint":"https://example.org/"}]}`,
		"custom gingkoo binary":         `{"sources":[{"id":"a","type":"gingkoo","api_key":"secret-value","binary":"something"}]}`,
		"header injection":              `{"sources":[{"id":"a","type":"minimax","api_key":"secret-value\r\nx:y"}]}`,
		"public without token":          `{"listen":"0.0.0.0:8787"}`,
		"hostname without token":        `{"listen":"localhost:8787"}`,
		"negative duration":             `{"timeout":"-1s"}`,
		"zero interval":                 `{"refresh_interval":"0s"}`,
		"zero active interval":          `{"active_refresh_interval":"0s"}`,
		"bad idle interval":             `{"idle_refresh_interval":"secret-value"}`,
		"negative activity":             `{"activity_window":"-1s"}`,
		"active below minimum":          `{"refresh_interval":"6m","active_refresh_interval":"5m"}`,
		"idle below active":             `{"idle_refresh_interval":"1m"}`,
		"bad duration":                  `{"timeout":"secret-value"}`,
		"http remote":                   `{"sources":[{"id":"a","type":"minimax","api_key":"secret-value","endpoint":"http://example.com/api"}]}`,
		"userinfo":                      `{"sources":[{"id":"a","type":"minimax","api_key":"x","endpoint":"https://secret-value@example.com/api"}]}`,
		"wrong field":                   `{"sources":[{"id":"a","type":"antigravity","api_key":"secret-value"}]}`,
		"invalid inherited provider id": `{"sources":[{"id":"account 1","type":"antigravity"}]}`,
		"invalid explicit provider id":  `{"sources":[{"id":"a","type":"antigravity","provider_instance_id":"claude:minimax"}]}`,
		"provider id too long":          `{"sources":[{"id":"` + strings.Repeat("a", 65) + `","type":"antigravity"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(input))
			if err == nil {
				t.Fatal("accepted invalid config")
			}
			if strings.Contains(err.Error(), "secret-value") || strings.Contains(err.Error(), "ambient-secret") {
				t.Fatal("secret leaked")
			}
		})
	}
}

func TestExplicitConfig(t *testing.T) {
	c, err := Parse([]byte(`{"listen":"[::1]:9999","refresh_interval":"5s","active_refresh_interval":"10s","idle_refresh_interval":"30s","activity_window":"1m","timeout":"2s","max_stale":"1m","sources":[{"id":"a","type":"antigravity","binary":"/tmp/agy"},{"id":"b","type":"glm","api_key":"k","endpoint":"http://127.0.0.1:1234/quota","provider_instance_id":"claudeAgent_glm"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Timeout != 2*time.Second || c.RefreshInterval != 5*time.Second || c.ActiveRefreshInterval != 10*time.Second || c.IdleRefreshInterval != 30*time.Second || c.ActivityWindow != time.Minute || c.Sources[1].ProviderInstanceID != "claudeAgent_glm" {
		t.Fatal("lost config")
	}
}

func TestMiniMaxDefaultUsesDocumentedTokenPlanEndpoint(t *testing.T) {
	c, e := Parse([]byte(`{"sources":[{"id":"m","type":"minimax","api_key":"test"}]}`))
	if e != nil {
		t.Fatal(e)
	}
	if c.Sources[0].Endpoint != "https://www.minimaxi.com/v1/token_plan/remains" {
		t.Fatal("default is not the current official endpoint")
	}
}

func TestRejectCaseAliasesAndCollisions(t *testing.T) {
	for _, b := range []string{
		`{"api_token":"first","API_TOKEN":"second"}`,
		`{"sources":[{"id":"m","type":"minimax","api_key":"first","API_KEY":"second"}]}`,
		`{"sources":[{"id":"m","type":"minimax","API_KEY":"second"}]}`,
	} {
		if _, e := Parse([]byte(b)); e == nil {
			t.Fatal("case alias silently overrides canonical fields")
		}
	}
}

func TestOptionalLocalTokenAndBinary(t *testing.T) {
	for _, listen := range []string{"127.0.0.1:8787", "[::1]:8787"} {
		c, err := Parse([]byte(`{"listen":"` + listen + `","sources":[{"id":"a","type":"antigravity"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		if c.APIToken != "" || c.Sources[0].Binary != "" {
			t.Fatal("optional values must remain absent")
		}
	}
}

func TestProviderInstanceDefaultAndOverride(t *testing.T) {
	c, err := Parse([]byte(`{"sources":[{"id":"antigravity","type":"antigravity"},{"id":"account-2","type":"minimax","api_key":"test-key","provider_instance_id":"claudeAgent_minimax"},{"id":"standalone","type":"antigravity","provider_instance_id":""}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"antigravity", "claudeAgent_minimax", ""} {
		if c.Sources[i].ProviderInstanceID != want {
			t.Fatalf("source %d provider = %q, want %q", i, c.Sources[i].ProviderInstanceID, want)
		}
	}
}
