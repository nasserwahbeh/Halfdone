package experiment

import (
	"slices"
	"testing"
)

func TestListWrittenTables(t *testing.T) {
	tests := map[string][]string{
		"insert into orders (id) values ($1)":                                                {"orders"},
		`UPDATE "dbos"."workflow_status" SET status = $1`:                                    {"dbos.workflow_status"},
		"delete from public.leases where owner = $1":                                         {"leases"},
		"with moved as (delete from queue returning *) insert into done select * from moved": {"queue", "done"},
		"select pay(10)": nil,
	}

	for statement, want := range tests {
		if got := listWrittenTables(statement); !slices.Equal(got, want) {
			t.Errorf("tables written by %q are %v, want %v", statement, got, want)
		}
	}
}
