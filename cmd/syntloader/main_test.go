package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// buildCLI compiles the command once per test binary invocation.
func buildCLI(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "syntloader.exe")
	if runtime.GOOS != "windows" {
		bin = filepath.Join(dir, "syntloader")
	}
	cmd := exec.Command("go", "build", "-o", bin, ".")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

func runCLI(t *testing.T, bin string, args ...string) []byte {
	t.Helper()
	cmd := exec.Command(bin, args...)
	out, err := cmd.Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			t.Fatalf("cli exit: %v\nstderr: %s", err, ee.Stderr)
		}
		t.Fatalf("cli: %v", err)
	}
	return out
}

func TestCLIProducesValidReport(t *testing.T) {
	bin := buildCLI(t)
	fixture := filepath.Join("..", "..", "fixture.json")
	out := runCLI(t, bin, "-in", fixture, "-compact")

	var rep map[string]any
	if err := json.Unmarshal(out, &rep); err != nil {
		t.Fatalf("output not JSON: %v\n%s", err, out)
	}
	for _, key := range []string{"mode", "bindings", "generations", "effectivePin"} {
		if _, ok := rep[key]; !ok {
			t.Errorf("report missing key %q", key)
		}
	}
}

func TestCLIIsDeterministic(t *testing.T) {
	bin := buildCLI(t)
	rich := filepath.Join("..", "..", "examples", "rich.json")
	a := runCLI(t, bin, "-in", rich)
	b := runCLI(t, bin, "-in", rich)
	if string(a) != string(b) {
		t.Fatal("CLI output is not deterministic across runs")
	}
}

func TestCLIOutFile(t *testing.T) {
	bin := buildCLI(t)
	fixture := filepath.Join("..", "..", "fixture.json")
	outPath := filepath.Join(t.TempDir(), "report.json")
	runCLI(t, bin, "-in", fixture, "-out", outPath)

	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read out file: %v", err)
	}
	var rep map[string]any
	if err := json.Unmarshal(raw, &rep); err != nil {
		t.Fatalf("out file not JSON: %v", err)
	}
}

func TestCLIBadInput(t *testing.T) {
	bin := buildCLI(t)
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-in", bad)
	err := cmd.Run()
	if err == nil {
		t.Fatal("expected non-zero exit on bad input")
	}
}

func TestCLIDoesNoProcessWork(t *testing.T) {
	// The command must only read the input file and write the report. Running
	// it against the fixture twice leaves the working files unchanged.
	bin := buildCLI(t)
	fixture := filepath.Join("..", "..", "fixture.json")
	before, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	runCLI(t, bin, "-in", fixture)
	after, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("analyzer modified its input file")
	}
}
