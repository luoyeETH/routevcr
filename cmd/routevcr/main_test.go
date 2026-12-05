package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIDemoAndCassetteInspection(t *testing.T) {
	cassetteDir := filepath.Join(t.TempDir(), "cassettes")

	var out, errOut bytes.Buffer
	code := run([]string{"demo", "-keep-cassettes", cassetteDir}, &out, &errOut)
	if code != 0 {
		t.Fatalf("demo exited with %d: stderr=%s stdout=%s", code, errOut.String(), out.String())
	}
	if !strings.Contains(out.String(), "byte_identical=true") {
		t.Fatalf("demo output missing byte_identical=true:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "status=429") {
		t.Fatalf("demo output missing budget 429:\n%s", out.String())
	}

	// List recorded cassettes as JSON.
	out.Reset()
	errOut.Reset()
	code = run([]string{"cassettes", "list", "-dir", cassetteDir, "-json"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("cassettes list failed (%d): %s", code, errOut.String())
	}
	var list []struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(out.Bytes(), &list); err != nil || len(list) == 0 {
		t.Fatalf("expected recorded cassettes in list, got err=%v raw=%s", err, out.String())
	}

	// Inspect the first cassette.
	out.Reset()
	errOut.Reset()
	code = run([]string{"cassettes", "inspect", "-dir", cassetteDir, list[0].Key}, &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), list[0].Key) {
		t.Fatalf("cassettes inspect failed (%d): err=%s out=%s", code, errOut.String(), out.String())
	}
}

func TestCLICheckConfigAndVersion(t *testing.T) {
	cfgFile := filepath.Join(t.TempDir(), "gw.yaml")
	if err := os.WriteFile(cfgFile, []byte("vcr:\n  mode: replay\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	if code := run([]string{"check-config", "-config", cfgFile}, &out, &errOut); code != 0 {
		t.Fatalf("check-config failed (%d): %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "config valid") {
		t.Fatalf("unexpected check-config output: %s", out.String())
	}

	out.Reset()
	if code := run([]string{"version"}, &out, &errOut); code != 0 || !strings.Contains(out.String(), "routevcr") {
		t.Fatalf("version failed (%d): %s", code, out.String())
	}
}
