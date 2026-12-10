package state

import (
	"maps"
	"path"
	"slices"
	"strings"
)

const (
	// EveryColumn stands for all columns of a table.
	EveryColumn = "*"

	nullText = "\x00null"
)

// Rules says which differences between two runs mean nothing. All of them are learned from healthy runs.
type Rules struct {
	Volatile Volatile

	seededKeys map[string]map[string]bool
}

// Volatile names the columns whose contents change from one healthy run to the next, such as timestamps.
type Volatile map[string]map[string]bool

// LearnRules compares the database before the action with two healthy runs of it. Columns that came out different
// between those runs are volatile, and rows that were there beforehand keep their ids.
func LearnRules(before, first, second []Table) Rules {
	return Rules{Volatile: findVolatile(first, second), seededKeys: indexKeys(before)}
}

// Add marks one more column as volatile. EveryColumn leaves out the whole table, however many rows it has.
func (v Volatile) Add(table, column string) {
	if v[table] == nil {
		v[table] = map[string]bool{}
	}

	v[table][column] = true
}

// Has reports whether a column is volatile. Table and column names may be given as patterns, such as "dbos.*" for every
// table in a schema.
func (v Volatile) Has(table, column string) bool {
	if v[table][column] || v[table][EveryColumn] {
		return true
	}

	for pattern, columns := range v {
		if !isPattern(pattern) || !matches(pattern, table) {
			continue
		}

		for columnPattern := range columns {
			if matches(columnPattern, column) {
				return true
			}
		}
	}

	return false
}

// Names lists every volatile column as "table.column", sorted.
func (v Volatile) Names() []string {
	names := []string{}

	for table, columns := range v {
		for column := range columns {
			names = append(names, table+"."+column)
		}
	}

	slices.Sort(names)

	return names
}

func isPattern(name string) bool {
	return strings.ContainsAny(name, "*?[")
}

func matches(pattern, name string) bool {
	isMatch, err := path.Match(pattern, name)

	return err == nil && isMatch
}

func (r Rules) isSeeded(table, key string) bool {
	return r.seededKeys[table][key]
}

func findVolatile(first, second []Table) Volatile {
	volatile := Volatile{}
	secondByName := indexTables(second)

	for _, table := range first {
		other, isPresent := secondByName[table.Name]
		if !isPresent {
			continue
		}

		for i, column := range table.Columns {
			if column.IsGenerated || table.referencesColumn(column.Name) {
				continue
			}

			if !maps.Equal(countCells(table, i), countCells(other, i)) {
				volatile.Add(table.Name, column.Name)
			}
		}
	}

	return volatile
}

func indexKeys(tables []Table) map[string]map[string]bool {
	keysByTable := make(map[string]map[string]bool, len(tables))

	for _, table := range tables {
		keys := make(map[string]bool, len(table.Rows))

		for _, row := range table.Rows {
			if key, hasKey := readPrimaryKey(table, row); hasKey {
				keys[key] = true
			}
		}

		keysByTable[table.Name] = keys
	}

	return keysByTable
}

func indexTables(tables []Table) map[string]Table {
	byName := make(map[string]Table, len(tables))
	for _, table := range tables {
		byName[table.Name] = table
	}

	return byName
}

func countCells(table Table, column int) map[string]int {
	counts := make(map[string]int, len(table.Rows))
	for _, row := range table.Rows {
		counts[readCell(row[column])]++
	}

	return counts
}

func readCell(cell *string) string {
	if cell == nil {
		return nullText
	}

	return *cell
}
