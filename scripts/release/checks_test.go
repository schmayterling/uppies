package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestTestRunCompletion(t *testing.T) {
	packages := []string{"uppies/internal/store", "uppies/cmd/uppies"}
	events := `
{"Action":"output","Package":"uppies/internal/store","Output":"a failed assertion\n"}
{"Action":"pass","Package":"uppies/internal/store","Test":"TestDatabaseBackendWorkflow/sqlite"}
{"Action":"pass","Package":"uppies/internal/store","Test":"TestDatabaseBackendWorkflow/turso-sqlite"}
{"Action":"fail","Package":"uppies/internal/store","Test":"TestDatabaseBackendWorkflow/postgres"}
{"Action":"pass","Package":"uppies/internal/store","Test":"TestDatabaseBackendWorkflow/mariadb"}
{"Action":"skip","Package":"uppies/internal/store","Test":"TestDatabaseBackendWorkflow/tursopg"}
{"Action":"fail","Package":"uppies/internal/store"}
{"Action":"pass","Package":"uppies/cmd/uppies"}`
	for _, tc := range []struct {
		name, from, to string
		complete       bool
	}{
		{"completed failure", "", "", true},
		{"all passed", `"fail"`, `"pass"`, true},
		{"skipped backend", `"fail"`, `"skip"`, false},
		{"missing backend", `Workflow/mariadb`, `Workflow/other`, false},
		{"package skipped", `"pass","Package":"uppies/cmd/uppies"`, `"skip","Package":"uppies/cmd/uppies"`, false},
		{"compilation failure", `"fail","Package":"uppies/internal/store"}`,
			`"fail","Package":"uppies/internal/store","FailedBuild":"uppies/internal/store"}`, false},
		{"truncated", `"uppies/cmd/uppies"}`, `"uppies/cmd/uppies"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var log bytes.Buffer
			data := strings.ReplaceAll(events, tc.from, tc.to)
			err := checkTestRun(strings.NewReader(data), &log, packages)
			if (err == nil) != tc.complete {
				t.Fatalf("complete=%v, error=%v", tc.complete, err)
			}
			if log.String() != "a failed assertion\n" {
				t.Fatalf("test log %q", log.String())
			}
		})
	}
}
