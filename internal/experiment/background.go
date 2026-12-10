package experiment

import (
	"regexp"
	"slices"
	"strings"
)

// writtenTablePattern finds the table after each INSERT INTO, UPDATE, DELETE FROM and MERGE INTO, with or without a
// schema and quotes.
var writtenTablePattern = regexp.MustCompile(
	`(?i)\b(?:insert\s+into|update|delete\s+from|merge\s+into)\s+(?:only\s+)?((?:"[^"]+"|[a-z_][a-z0-9_$]*)(?:\s*\.\s*(?:"[^"]+"|[a-z_][a-z0-9_$]*))?)`,
)

// lockingWords come right before an UPDATE that is not a statement of its own: ON CONFLICT … DO UPDATE SET, and the
// row locks FOR UPDATE, FOR NO KEY UPDATE and ON UPDATE.
var lockingWords = []string{"do", "for", "key", "on"}

// listWrittenTables returns the tables a statement writes to, as "table" for the public schema and "schema.table"
// otherwise. It reads the statement's text, so a write hidden in a function call is not found.
func listWrittenTables(statement string) []string {
	var tables []string

	for _, match := range writtenTablePattern.FindAllStringSubmatchIndex(statement, -1) {
		if isClauseUpdate(statement, match[0]) {
			continue
		}

		parts := strings.Split(statement[match[2]:match[3]], ".")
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

// isClauseUpdate reports whether the UPDATE at start belongs to another clause rather than starting a statement.
func isClauseUpdate(statement string, start int) bool {
	if !strings.EqualFold(statement[start:min(start+len("update"), len(statement))], "update") {
		return false
	}

	before := strings.Fields(statement[:start])
	if len(before) == 0 {
		return false
	}

	return slices.Contains(lockingWords, strings.ToLower(before[len(before)-1]))
}
