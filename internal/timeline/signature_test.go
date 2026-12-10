package timeline

import "testing"

func TestSignatureLeavesOutValues(t *testing.T) {
	tests := map[string]string{
		"insert into orders (id, note) values ($1, $2)":                  "insert into orders (id, note) values (?)",
		"INSERT INTO orders VALUES (1, 'it''s'), (2, 'b'), (3, 'c')":     "insert into orders values (?)",
		"update tasks set owner = 'a1' where id in (4, 5, 6)":            "update tasks set owner = ? where id in (?)",
		"POST /runs/0b6a4c5e-2d1f-4f7e-9a3b-8c2d1e0f9a7b/steps/12":       "post /runs/?/steps/?",
		"select   pay(10)\n\tfrom   accounts":                            "select pay(?) from accounts",
		"insert into table1 (v2) values (3)":                             "insert into table1 (v2) values (?)",
		"select * from jobs where payload = E'line\\nbreak' and n = 2.5": "select * from jobs where payload = ? and n = ?",
	}

	for statement, want := range tests {
		if shape := shapeOf(statement); shape != want {
			t.Errorf("shape of %q is %q, want %q", statement, shape, want)
		}
	}
}
