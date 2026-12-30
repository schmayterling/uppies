package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// A nonzero go test exit can mean a failed assertion or a test binary that
// never ran. Only a completed suite may enter the nightly or forced-beta path.
func checkTestRun(input io.Reader, log io.Writer, packages []string) error {
	pending := make(map[string]bool)
	for _, pkg := range packages {
		pending[pkg] = true
	}
	databases := map[string]bool{
		"TestDatabaseBackendWorkflow/sqlite":       true,
		"TestDatabaseBackendWorkflow/turso-sqlite": true,
		"TestDatabaseBackendWorkflow/postgres":     true,
		"TestDatabaseBackendWorkflow/mariadb":      true,
	}
	stream := json.NewDecoder(input)
	buildFailed := false
	for {
		var event struct{ Action, Package, Test, Output, FailedBuild string }
		err := stream.Decode(&event)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read Go test events: %w", err)
		}
		if event.Output != "" {
			if _, err := io.WriteString(log, event.Output); err != nil {
				return err
			}
		}
		if event.FailedBuild != "" || event.Action == "build-fail" {
			buildFailed = true
		}
		if event.Action != "pass" && event.Action != "fail" {
			continue
		}
		if event.Test == "" {
			delete(pending, event.Package)
		}
		if event.Package == "uppies/internal/store" {
			delete(databases, event.Test)
		}
	}
	if buildFailed {
		return errors.New("a test binary could not be built")
	}
	for pkg := range pending {
		return fmt.Errorf("no completed race test run for %s", pkg)
	}
	for test := range databases {
		return fmt.Errorf("required database test did not finish: %s", test)
	}
	return nil
}

func testResults(ctx context.Context) error {
	packages, err := command(ctx, "go", "list", "-race", "-f", "{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}", "./...")
	if err != nil {
		return err
	}
	if err := checkTestRun(os.Stdin, os.Stdout, strings.Fields(packages)); err != nil {
		return err
	}
	file, err := os.OpenFile(os.Getenv("GITHUB_OUTPUT"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(file, "complete=true"); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}
