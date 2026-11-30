package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInvalidConfigIsReportedWithoutContent(t *testing.T) {
	var out bytes.Buffer
	if err := run(context.Background(), []string{"-config", "/nonexistent/quota-mux.json"}, &out); err == nil {
		t.Fatal("missing configuration accepted")
	}
}
func TestHelp(t *testing.T) {
	var out bytes.Buffer
	if err := run(context.Background(), []string{"-help"}, &out); err != nil {
		t.Fatal(err)
	}
	if out.Len() == 0 {
		t.Fatal("missing usage")
	}
}

func TestConfigFlagForms(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(`{"unknown_field":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--config", path}, {"--config=" + path}, {"-c", path}, {"-c=" + path}, {"-config", path}, {"-config=" + path}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var out bytes.Buffer
			err := run(context.Background(), args, &out)
			if err == nil || err.Error() != "invalid configuration fields or types" {
				t.Fatalf("config flag not applied: %v", err)
			}
			if out.Len() != 0 {
				t.Fatalf("runtime failure printed redundant usage: %s", out.String())
			}
		})
	}
}

func TestCobraHelpAndArgumentErrors(t *testing.T) {
	for _, arg := range []string{"--help", "-h", "-help"} {
		var out bytes.Buffer
		if err := run(context.Background(), []string{arg}, &out); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "--config") || !strings.Contains(out.String(), "-c,") {
			t.Fatalf("missing Cobra config help: %s", out.String())
		}
	}
	for _, args := range [][]string{{"--unknown"}, {"-c"}, {"--config"}, {"unexpected"}, {"--", "-help"}} {
		var out bytes.Buffer
		if err := run(context.Background(), args, &out); err == nil {
			t.Fatalf("invalid arguments accepted: %v", args)
		}
	}
}
