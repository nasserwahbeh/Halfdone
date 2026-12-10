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
		"insert into workers (id) values ($1) on conflict (id) do update set beat_at = excluded.beat_at": {"workers"},
		"select id from jobs where status = 'queued' for update skip locked":                             nil,
		"select id from jobs for no key update":                                                          nil,
		"select * from jobs for update of jobs":                                                          nil,
		"UPDATE jobs SET status = 'done' WHERE id = $1":                                                  {"jobs"},
	}

	for statement, want := range tests {
		if got := listWrittenTables(statement); !slices.Equal(got, want) {
			t.Errorf("tables written by %q are %v, want %v", statement, got, want)
		}
	}
}
