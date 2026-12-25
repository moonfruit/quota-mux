package collect

import (
	"math"
	"os"
	"strings"
	"testing"
	"time"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, e := os.ReadFile("testdata/" + name + ".json")
	if e != nil {
		t.Fatal(e)
	}
	return b
}
func TestAntigravityStructuredWindows(t *testing.T) {
	r, e := parseAntigravity(fixture(t, "antigravity"))
	if e != nil {
		t.Fatal(e)
	}
	for i, label := range []string{"Gemini · 5h", "Gemini · Weekly", "Claude · 5h", "Claude · Weekly"} {
		if len(r.Windows) <= i || r.Windows[i].Label != label {
			t.Fatalf("window %d: want %s", i, label)
		}
	}
	if len(r.Windows) != 4 {
		t.Fatalf("windows: %v", r)
	}
	if r.Windows[1].ID != "gemini-weekly" || r.Windows[1].Kind != "weekly" || r.Windows[1].UsedPercent != 25 || r.Windows[1].ResetsAt != "2026-12-04T02:49:42Z" {
		t.Fatal(r.Windows[0])
	}
	if math.Abs(r.Windows[0].UsedPercent-20) > 1e-9 || r.Windows[0].Kind != "session" {
		t.Fatal(r.Windows[1])
	}
	if r.Windows[2].UsedPercent != 0 || r.Windows[2].ResetsAt != "" {
		t.Fatal("epoch must be absent", r.Windows[3])
	}
}
func TestAntigravityRejectsMalformedAndDuplicateBuckets(t *testing.T) {
	good := string(fixture(t, "antigravity"))
	for _, b := range []string{`{}`, `null`, `{"status":"FAILED"}`, good + `{}`, strings.Replace(good, `"remaining_fraction":0.75`, `"remaining_fraction":null`, 1), strings.Replace(good, `"remaining_fraction":0.75`, `"remaining_fraction":1.5`, 1), strings.Replace(good, "gemini-5h", "gemini-weekly", 1), strings.Replace(good, "2026-12-04T02:49:42Z", "tomorrow", 1)} {
		if _, e := parseAntigravity([]byte(b)); e == nil {
			t.Fatalf("accepted malformed data: %.100s", b)
		}
	}
}
func TestMiniMaxNormalizesBoostAndMilliseconds(t *testing.T) {
	now := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	r, e := parseMiniMax(fixture(t, "minimax"), now)
	if e != nil {
		t.Fatal(e)
	}
	if len(r.Windows) != 3 {
		t.Fatal(r)
	}
	if r.Windows[0].UsedPercent != 25 || r.Windows[0].ResetsAt != "2026-11-30T01:00:00Z" {
		t.Fatal(r.Windows[0])
	}
	if r.Windows[1].UsedPercent != 60 || r.Windows[1].ResetsAt != "2026-12-01T00:00:00Z" || r.Boosts["general-weekly"] != 2000 || r.Boosts["general-5h"] != 1000 {
		t.Fatal(r)
	}
}

func TestMiniMaxWindowLabels(t *testing.T) {
	b := []byte(`{"base_resp":{"status_code":0},"model_remains":[
		{"model_name":"general","start_time":0,"end_time":18000000,"current_interval_remaining_percent":75,"current_weekly_remaining_percent":40},
		{"model_name":"video","start_time":0,"end_time":86400000,"current_interval_remaining_percent":90,"current_weekly_remaining_percent":80},
		{"model_name":"audio","current_interval_remaining_percent":100,"current_weekly_remaining_percent":90}
	]}`)
	r, err := parseMiniMax(b, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	want := []struct{ id, kind, label string }{
		{"general-5h", "session", "Session"},
		{"general-weekly", "weekly", "Weekly"},
		{"video-24h", "other", "Video 24h"},
		{"video-weekly", "weekly", "Video 7d"},
		{"audio-5h", "session", "Audio · 5h"},
		{"audio-weekly", "weekly", "Audio · Weekly"},
	}
	if len(r.Windows) != len(want) {
		t.Fatal(r.Windows)
	}
	for i, w := range r.Windows {
		if w.ID != want[i].id || w.Kind != want[i].kind || w.Label != want[i].label {
			t.Errorf("window %d: got %q %q %q, want %v", i, w.ID, w.Kind, w.Label, want[i])
		}
	}
}

func TestMiniMaxFourHourGeneralSession(t *testing.T) {
	b := []byte(`{"base_resp":{"status_code":0},"model_remains":[
		{"model_name":"general","start_time":72000000,"end_time":86400000,"current_interval_remaining_percent":75,"remains_time":3600000},
		{"model_name":"audio","start_time":72000000,"end_time":86400000,"current_interval_remaining_percent":90}
	]}`)
	r, err := parseMiniMax(b, time.Unix(23*3600, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Windows) != 2 {
		t.Fatal(r.Windows)
	}
	if w := r.Windows[0]; w.ID != "general-4h" || w.Kind != "session" || w.Label != "Session" || w.UsedPercent != 25 || w.ResetsAt != "1970-01-02T00:00:00Z" {
		t.Errorf("unexpected General session: %+v", w)
	}
	if w := r.Windows[1]; w.Kind != "other" || w.Label != "Audio · 4h" {
		t.Errorf("unexpected audio window: %+v", w)
	}
}

func TestMiniMaxZeroCountdownDoesNotInventFutureResets(t *testing.T) {
	b := []byte(`{"base_resp":{"status_code":0},"model_remains":[{"model_name":"general","current_interval_remaining_percent":75,"current_weekly_remaining_percent":40,"remains_time":0,"weekly_remains_time":0}]}`)
	base := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	for _, now := range []time.Time{base, base.Add(time.Minute)} {
		r, err := parseMiniMax(b, now)
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Windows) != 2 || r.Windows[0].UsedPercent != 25 || r.Windows[1].UsedPercent != 60 {
			t.Fatal("zero countdown must retain actual quota percentages")
		}
		for _, w := range r.Windows {
			if w.ResetsAt != "" {
				t.Fatal("zero countdown invented a fresh reset on every reading")
			}
		}
	}
}
func TestMiniMaxRejectsInvalidData(t *testing.T) {
	good := string(fixture(t, "minimax"))
	for _, b := range []string{`{}`, `{"base_resp":{},"model_remains":[]}`, `{"base_resp":{"status_code":1004}}`, strings.Replace(good, `"current_interval_remaining_percent":75`, `"current_interval_remaining_percent":-1`, 1), strings.Replace(good, `"remains_time":3600000`, `"remains_time":1e30`, 1), strings.Replace(good, `"model_name":"video"`, `"model_name":"general"`, 1), `{"base_resp":{"status_code":0},"model_remains":[{"model_name":"general","current_interval_total_count":0}]}`} {
		if _, e := parseMiniMax([]byte(b), time.Now()); e == nil {
			t.Fatalf("accepted malformed data: %.120s", b)
		}
	}
}
func TestGLMUsesCreditsNotPercentage(t *testing.T) {
	r, e := parseGLM(fixture(t, "glm"))
	if e != nil {
		t.Fatal(e)
	}
	if len(r.Windows) != 2 || r.Windows[0].UsedPercent != 25 || r.Windows[0].Kind != "session" || r.Windows[1].UsedPercent != 50 || r.Windows[1].Kind != "weekly" {
		t.Fatal(r)
	}
	if r.Windows[0].ResetsAt == "" {
		t.Fatal("missing reset")
	}
	for _, b := range []string{`{}`, `{"success":false}`, strings.Replace(string(fixture(t, "glm")), `"usage":1000`, `"usage":0`, 1), strings.Replace(string(fixture(t, "glm")), `"remaining":750`, `"remaining":1001`, 1)} {
		if _, e := parseGLM([]byte(b)); e == nil {
			t.Fatalf("accepted malformed data: %.100s", b)
		}
	}
}

func TestMiniMaxDistinguishesDailyVideoWindow(t *testing.T) {
	b := []byte(`{"base_resp":{"status_code":0},"model_remains":[{"model_name":"video","start_time":1795968000000,"end_time":1796054400000,"current_interval_remaining_percent":75,"remains_time":3600000}]}`)
	r, e := parseMiniMax(b, time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC))
	if e != nil {
		t.Fatal(e)
	}
	if r.Windows[0].Kind != "other" || r.Windows[0].Label != "Video 24h" || r.Windows[0].ID != "video-24h" {
		t.Fatal("daily video quota mislabeled as 5h", r)
	}
}
