package state

import (
	"maps"
	"slices"
)

// DifferenceKind says what is wrong with a row.
type DifferenceKind string

const (
	// Extra means the healthy run did not leave this row behind.
	Extra DifferenceKind = "extra"
	// Missing means the healthy run left this row behind and the crashed one did not.
	Missing DifferenceKind = "missing"
	// Changed means the row exists in both runs with different contents.
	Changed DifferenceKind = "changed"
)

// Cell is one column of a differing row.
type Cell struct {
	Column string  `json:"column"`
	Value  *string `json:"value"`
	// Expected is what the healthy run had, and is only set on the wrong cells of a changed row.
	Expected *string `json:"expected,omitempty"`
	IsWrong  bool    `json:"isWrong,omitempty"`
}

// RowDifference is one row that should not be the way it is.
type RowDifference struct {
	Table string         `json:"table"`
	Kind  DifferenceKind `json:"kind"`
	Cells []Cell         `json:"cells"`
}

// CallDifference is a call to another service that was made the wrong number of times.
type CallDifference struct {
	Call     string `json:"call"`
	Count    int    `json:"count"`
	Expected int    `json:"expected"`
}

// Comparison is everything that differs between a healthy run and a crashed one.
type Comparison struct {
	Rows  []RowDifference  `json:"rows,omitempty"`
	Calls []CallDifference `json:"calls,omitempty"`
}

// IsClean reports whether the crashed run ended up exactly where the healthy one did.
func (c Comparison) IsClean() bool {
	return len(c.Rows) == 0 && len(c.Calls) == 0
}

// Compare finds everything in actual that differs from expected.
func Compare(expected, actual State, rules Rules) Comparison {
	return Comparison{
		Rows:  compareTables(expected.Tables, actual.Tables, rules),
		Calls: compareCalls(expected.Calls, actual.Calls),
	}
}

// leftovers holds the positions of rows that have no counterpart in the other run.
type leftovers struct {
	missing []int
	extra   []int
}

func (l leftovers) isEmpty() bool {
	return len(l.missing) == 0 && len(l.extra) == 0
}

func compareTables(expected, actual []Table, rules Rules) []RowDifference {
	expectedPrints := fingerprintRows(expected, rules)
	actualPrints := fingerprintRows(actual, rules)
	expectedByName := indexTables(expected)
	actualByName := indexTables(actual)

	// A table is damaged when its rows differ even without looking at what they point to.
	isDamaged := make(map[string]bool, len(expected))

	for _, table := range expected {
		if rules.Volatile.Has(table.Name, EveryColumn) {
			continue
		}

		ownLeftovers := matchRows(
			listPositions(table), listPositions(actualByName[table.Name]),
			expectedPrints.own[table.Name], actualPrints.own[table.Name],
		)
		isDamaged[table.Name] = !ownLeftovers.isEmpty()
	}

	var differences []RowDifference

	for _, table := range expected {
		if rules.Volatile.Has(table.Name, EveryColumn) {
			continue
		}

		other := actualByName[table.Name]
		unmatched := matchRows(
			listPositions(table), listPositions(other),
			expectedPrints.full[table.Name], actualPrints.full[table.Name],
		)

		if hasDamagedAncestor(table, expectedByName, isDamaged) {
			unmatched = matchRows(
				unmatched.missing, unmatched.extra,
				expectedPrints.own[table.Name], actualPrints.own[table.Name],
			)
		}

		differences = append(differences, describeLeftovers(table, other, unmatched, rules)...)
	}

	return differences
}

// hasDamagedAncestor reports whether rows of this table may differ only because a row they point to does, which would
// otherwise repeat the same problem once per child row.
func hasDamagedAncestor(table Table, byName map[string]Table, isDamaged map[string]bool) bool {
	visited := map[string]bool{table.Name: true}
	remaining := slices.Clone(table.References)

	for len(remaining) > 0 {
		ancestor := remaining[0].Table
		remaining = remaining[1:]

		if visited[ancestor] {
			continue
		}

		if isDamaged[ancestor] {
			return true
		}

		visited[ancestor] = true
		remaining = append(remaining, byName[ancestor].References...)
	}

	return false
}

func matchRows(expected, actual []int, expectedPrints, actualPrints []fingerprint) leftovers {
	return leftovers{
		missing: subtractRows(expected, actual, expectedPrints, actualPrints),
		extra:   subtractRows(actual, expected, actualPrints, expectedPrints),
	}
}

// subtractRows returns the positions that remain once every row in others has cancelled out one equal row.
func subtractRows(positions, others []int, prints, otherPrints []fingerprint) []int {
	available := make(map[fingerprint]int, len(others))
	for _, position := range others {
		available[otherPrints[position]]++
	}

	var remaining []int

	for _, position := range positions {
		if available[prints[position]] > 0 {
			available[prints[position]]--
			continue
		}

		remaining = append(remaining, position)
	}

	return remaining
}

// describeLeftovers reports a missing and an extra row with the same primary key as one changed row.
func describeLeftovers(expected, actual Table, unmatched leftovers, rules Rules) []RowDifference {
	extraByKey := make(map[string]int, len(unmatched.extra))

	for _, position := range unmatched.extra {
		if key, hasKey := readPrimaryKey(actual, actual.Rows[position]); hasKey {
			extraByKey[key] = position
		}
	}

	var differences []RowDifference

	isPaired := map[int]bool{}

	for _, position := range unmatched.missing {
		row := expected.Rows[position]
		key, hasKey := readPrimaryKey(expected, row)
		counterpart, hasCounterpart := extraByKey[key]

		if !hasKey || !hasCounterpart {
			differences = append(differences, describeRow(expected, Missing, row))
			continue
		}

		isPaired[counterpart] = true

		differences = append(differences, describeChange(expected, row, actual.Rows[counterpart], rules))
	}

	for _, position := range unmatched.extra {
		if !isPaired[position] {
			differences = append(differences, describeRow(actual, Extra, actual.Rows[position]))
		}
	}

	return differences
}

func describeRow(table Table, kind DifferenceKind, row Row) RowDifference {
	cells := make([]Cell, 0, len(table.Columns))
	for i, column := range table.Columns {
		cells = append(cells, Cell{Column: column.Name, Value: row[i]})
	}

	return RowDifference{Table: table.Name, Kind: kind, Cells: cells}
}

func describeChange(table Table, expected, actual Row, rules Rules) RowDifference {
	cells := make([]Cell, 0, len(table.Columns))

	for i, column := range table.Columns {
		cell := Cell{Column: column.Name, Value: actual[i]}

		if readCell(expected[i]) != readCell(actual[i]) && !rules.Volatile.Has(table.Name, column.Name) {
			cell.IsWrong = true
			cell.Expected = expected[i]
		}

		cells = append(cells, cell)
	}

	return RowDifference{Table: table.Name, Kind: Changed, Cells: cells}
}

func compareCalls(expected, actual map[string]int) []CallDifference {
	calls := slices.Collect(maps.Keys(expected))

	for call := range actual {
		if _, isExpected := expected[call]; !isExpected {
			calls = append(calls, call)
		}
	}

	slices.Sort(calls)

	var differences []CallDifference

	for _, call := range calls {
		if expected[call] != actual[call] {
			differences = append(differences, CallDifference{Call: call, Count: actual[call], Expected: expected[call]})
		}
	}

	return differences
}

func listPositions(table Table) []int {
	positions := make([]int, len(table.Rows))
	for i := range positions {
		positions[i] = i
	}

	return positions
}
