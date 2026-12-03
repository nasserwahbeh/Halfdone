package state

import (
	"crypto/sha256"
	"strings"
)

const (
	fieldSeparator   = "\x1f"
	danglingText     = "\x00dangling"
	seededText       = "\x00seeded"
	maxReferenceHops = 12
)

type fingerprint [sha256.Size]byte

// fingerprints identifies every row without relying on ids that were generated during the run.
type fingerprints struct {
	// own covers a row's own cells.
	own map[string][]fingerprint
	// full also covers the rows its foreign keys point to.
	full map[string][]fingerprint
}

// rowTarget is what one foreign key of one row points to.
type rowTarget struct {
	// label stands in for the target when it is null, missing, or was there before the action ran.
	label string
	table string
	row   int
}

func fingerprintRows(tables []Table, rules Rules) fingerprints {
	own := make(map[string][]fingerprint, len(tables))
	for _, table := range tables {
		own[table.Name] = fingerprintOwnCells(table, rules)
	}

	targets := resolveTargets(tables, rules)
	full := own

	for range min(len(tables), maxReferenceHops) {
		folded := make(map[string][]fingerprint, len(tables))
		for _, table := range tables {
			folded[table.Name] = foldTargets(own[table.Name], full, targets[table.Name])
		}

		full = folded
	}

	return fingerprints{own: own, full: full}
}

func fingerprintOwnCells(table Table, rules Rules) []fingerprint {
	prints := make([]fingerprint, len(table.Rows))

	for i, row := range table.Rows {
		var content strings.Builder

		if key, hasKey := readPrimaryKey(table, row); hasKey && rules.isSeeded(table.Name, key) {
			content.WriteString(seededText + key + fieldSeparator)
		}

		for j, column := range table.Columns {
			if column.IsGenerated || rules.Volatile.Has(table.Name, column.Name) || table.referencesColumn(column.Name) {
				continue
			}

			content.WriteString(column.Name + fieldSeparator + readCell(row[j]) + fieldSeparator)
		}

		prints[i] = sha256.Sum256([]byte(content.String()))
	}

	return prints
}

func resolveTargets(tables []Table, rules Rules) map[string][][]rowTarget {
	byName := indexTables(tables)
	resolved := make(map[string][][]rowTarget, len(tables))

	for _, table := range tables {
		targets := make([][]rowTarget, 0, len(table.References))
		for _, reference := range table.References {
			targets = append(targets, resolveReference(table, reference, byName[reference.Table], rules))
		}

		resolved[table.Name] = targets
	}

	return resolved
}

func resolveReference(table Table, reference Reference, target Table, rules Rules) []rowTarget {
	positions := make(map[string]int, len(target.Rows))
	for i, row := range target.Rows {
		key, _ := joinCells(target, row, reference.TargetColumns)
		positions[key] = i
	}

	targets := make([]rowTarget, len(table.Rows))

	for i, row := range table.Rows {
		key, hasNull := joinCells(table, row, reference.Columns)
		position, isFound := positions[key]

		switch {
		case hasNull:
			targets[i] = rowTarget{label: nullText}
		case !isFound:
			targets[i] = rowTarget{label: danglingText}
		default:
			targets[i] = rowTarget{table: target.Name, row: position}
			if primaryKey, hasKey := readPrimaryKey(target, target.Rows[position]); hasKey &&
				rules.isSeeded(target.Name, primaryKey) {
				targets[i].label = seededText + primaryKey
			}
		}
	}

	return targets
}

// foldTargets mixes each row's targets into its fingerprint, reaching one foreign key further on every call.
func foldTargets(own []fingerprint, full map[string][]fingerprint, targets [][]rowTarget) []fingerprint {
	if len(targets) == 0 {
		return own
	}

	folded := make([]fingerprint, len(own))

	for i, print := range own {
		content := append([]byte(nil), print[:]...)

		for _, referenceTargets := range targets {
			target := referenceTargets[i]
			if target.label != "" {
				content = append(content, target.label...)
				continue
			}

			targetPrint := full[target.table][target.row]
			content = append(content, targetPrint[:]...)
		}

		folded[i] = sha256.Sum256(content)
	}

	return folded
}

func readPrimaryKey(table Table, row Row) (key string, hasKey bool) {
	var columns []string

	for _, column := range table.Columns {
		if column.IsKey {
			columns = append(columns, column.Name)
		}
	}

	if len(columns) == 0 {
		return "", false
	}

	key, _ = joinCells(table, row, columns)

	return key, true
}

func joinCells(table Table, row Row, columns []string) (joined string, hasNull bool) {
	cells := make([]string, 0, len(columns))

	for _, name := range columns {
		cell := row[table.columnIndex(name)]
		hasNull = hasNull || cell == nil
		cells = append(cells, readCell(cell))
	}

	return strings.Join(cells, fieldSeparator), hasNull
}
