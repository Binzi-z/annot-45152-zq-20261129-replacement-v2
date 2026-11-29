// Command syntloader runs the read-only synthetic-loader constraint check.
//
// It reads a module graph (providers, versioned imports, cleanup order, and
// symbol-forward declarations) from a JSON file, performs no DLL or process
// operations, and writes a deterministic JSON report to stdout.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"example.invalid/localfixture/internal/loader"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "syntloader:", err)
		os.Exit(1)
	}
}

func run() error {
	in := flag.String("in", "fixture.json", "path to the input graph JSON")
	out := flag.String("out", "", "path to write the report JSON (default: stdout)")
	mode := flag.String("mode", loader.ModeAuto, "analysis mode: auto|small|large")
	compact := flag.Bool("compact", false, "emit compact (non-indented) JSON")
	flag.Parse()

	raw, err := os.ReadFile(*in)
	if err != nil {
		return fmt.Errorf("read input: %w", err)
	}
	spec, err := loader.ParseSpec(raw)
	if err != nil {
		return fmt.Errorf("parse input: %w", err)
	}

	rep := loader.Analyze(spec, *mode)

	var encoded []byte
	if *compact {
		encoded, err = json.Marshal(rep)
	} else {
		encoded, err = json.MarshalIndent(rep, "", "  ")
	}
	if err != nil {
		return fmt.Errorf("encode report: %w", err)
	}
	encoded = append(encoded, '\n')

	if *out == "" {
		if _, err := os.Stdout.Write(encoded); err != nil {
			return err
		}
		return nil
	}
	return os.WriteFile(*out, encoded, 0o644)
}
