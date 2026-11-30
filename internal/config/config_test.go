package config

import (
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
	if c.Listen != "127.0.0.1:8787" || c.RefreshInterval != 60*time.Second || c.Timeout != 30*time.Second || c.MaxStale != 15*time.Minute {
		t.Fatalf("wrong defaults: %+v", c)
	}
	if !c.Sources[0].Enabled || c.Sources[2].Enabled || c.Sources[0].APIKey != "key-a" || c.Sources[1].APIKey != "key-b" || c.Sources[0].Label != "a" {
		t.Fatal("source defaults or isolation broken")
	}
}

func TestRejectInvalidConfigWithoutLeakingSecrets(t *testing.T) {
	t.Setenv("MINIMAX_API_KEY", "ambient-secret")
	for name, input := range map[string]string{
		"unknown":                `{"secret-value":1}`,
		"duplicate json key":     `{"api_token":"secret-value","api_token":"x"}`,
		"null":                   `null`,
		"null sources":           `{"sources":null}`,
		"trailing":               `{} {}`,
		"duplicate source":       `{"sources":[{"id":"a","type":"antigravity"},{"id":"a","type":"antigravity"}]}`,
		"blank id":               `{"sources":[{"id":" ","type":"antigravity"}]}`,
		"unknown type":           `{"sources":[{"id":"a","type":"secret-value"}]}`,
		"missing key":            `{"sources":[{"id":"a","type":"minimax"}]}`,
		"header injection":       `{"sources":[{"id":"a","type":"minimax","api_key":"secret-value\r\nx:y"}]}`,
		"public without token":   `{"listen":"0.0.0.0:8787"}`,
		"hostname without token": `{"listen":"localhost:8787"}`,
		"negative duration":      `{"timeout":"-1s"}`,
		"zero interval":          `{"refresh_interval":"0s"}`,
		"bad duration":           `{"timeout":"secret-value"}`,
		"http remote":            `{"sources":[{"id":"a","type":"minimax","api_key":"secret-value","endpoint":"http://example.com/api"}]}`,
		"userinfo":               `{"sources":[{"id":"a","type":"minimax","api_key":"x","endpoint":"https://secret-value@example.com/api"}]}`,
		"wrong field":            `{"sources":[{"id":"a","type":"antigravity","api_key":"secret-value"}]}`,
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
	c, err := Parse([]byte(`{"listen":"[::1]:9999","refresh_interval":"5s","timeout":"2s","max_stale":"1m","sources":[{"id":"a","type":"antigravity","binary":"/tmp/agy"},{"id":"b","type":"glm","api_key":"k","endpoint":"http://127.0.0.1:1234/quota","provider_instance_id":"claude:glm"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Timeout != 2*time.Second || c.Sources[1].ProviderInstanceID != "claude:glm" {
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
