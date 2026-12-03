// Package state compares what two runs left behind, ignoring differences that mean nothing.
package state

import "slices"

// State is everything an action can leave behind.
type State struct {
	Tables []Table
	Calls  map[string]int
}

// Table is the full contents of one table.
type Table struct {
	Name       string
	Columns    []Column
	References []Reference
	Rows       []Row
}

// Column describes one column of a table.
type Column struct {
	Name string
	// IsGenerated is true for ids that PostgreSQL makes up, which are free to differ between runs.
	IsGenerated bool
	IsKey       bool
}

// Reference is a foreign key.
type Reference struct {
	Columns       []string
	Table         string
	TargetColumns []string
}

// Row holds the text form of each column, with nil for null.
type Row []*string

func (t Table) columnIndex(name string) int {
	return slices.IndexFunc(t.Columns, func(column Column) bool { return column.Name == name })
}

func (t Table) referencesColumn(name string) bool {
	return slices.ContainsFunc(t.References, func(reference Reference) bool {
		return slices.Contains(reference.Columns, name)
	})
}
