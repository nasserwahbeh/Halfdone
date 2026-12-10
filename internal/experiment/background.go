package experiment

import (
	"regexp"
	"strings"
)

// writtenTablePattern finds the table after each INSERT INTO, UPDATE, DELETE FROM and MERGE INTO, with or without a
// schema and quotes.
var writtenTablePattern = regexp.MustCompile(
	`(?i)\b(?:insert\s+into|update|delete\s+from|merge\s+into)\s+(?:only\s+)?((?:"[^"]+"|[a-z_][a-z0-9_$]*)(?:\s*\.\s*(?:"[^"]+"|[a-z_][a-z0-9_$]*))?)`,
)

// listWrittenTables returns the tables a statement writes to, as "table" for the public schema and "schema.table"
// otherwise. It reads the statement's text, so a write hidden in a function call is not found.
func listWrittenTables(statement string) []string {
	var tables []string

	for _, match := range writtenTablePattern.FindAllStringSubmatch(statement, -1) {
		parts := strings.Split(match[1], ".")
		for i, part := range parts {
			parts[i] = strings.ToLower(strings.Trim(strings.TrimSpace(part), `"`))
		}

		if len(parts) == 2 && parts[0] == "public" {
			parts = parts[1:]
		}

		tables = append(tables, strings.Join(parts, "."))
	}

	return tables
}
