package store

import (
	"regexp"
	"strings"
	"testing"
)

// Backend schema files are executed one blank-line-separated chunk per
// statement (applySchemaFile). MariaDB's driver rejects multi-statement
// chunks, so every chunk in the base schemas and the v44+ upgrade files
// must contain exactly one statement (one terminating semicolon). A
// single ALTER TABLE with several ADD/DROP actions is one statement
// and stays legal.
var ddlStarter = regexp.MustCompile(`(?i)\b(create table|create index|alter table)\b`)

func TestSchemaFilesHaveOneStatementPerChunk(t *testing.T) {
	entries, err := backendSchemas.ReadDir("schema")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		isBase := name == "postgres.sql" || name == "mariadb.sql" || name == "turso.sql"
		isV44Plus := strings.HasPrefix(name, "v44_") || strings.HasPrefix(name, "v45_") || strings.HasPrefix(name, "v46_")
		if !isBase && !isV44Plus {
			continue
		}
		data, err := backendSchemas.ReadFile("schema/" + name)
		if err != nil {
			t.Fatal(err)
		}
		chunks := 0
		for _, chunk := range strings.Split(string(data), "\n\n") {
			chunk = strings.TrimSpace(chunk)
			if chunk == "" {
				continue
			}
			chunks++
			if ddlStarter.MatchString(chunk) && strings.Count(chunk, ";") != 1 {
				t.Errorf("%s: chunk %d contains %d statements (blank-line separation broken):\n%.300s", name, chunks, strings.Count(chunk, ";"), chunk)
			}
		}
		if chunks == 0 {
			t.Errorf("%s: no statements found", name)
		}
	}
}
