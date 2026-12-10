package database

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/nasserwahbeh/halfdone/internal/state"
)

const (
	sequenceShift = 1000

	listTablesQuery = `
		select c.oid, n.nspname, c.relname
		from pg_class c
		join pg_namespace n on n.oid = c.relnamespace
		where c.relkind = 'r'
			and c.relpersistence <> 't'
			and n.nspname not in ('pg_catalog', 'information_schema')
			and not exists (
				select from pg_depend d
				where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype = 'e'
			)
		order by n.nspname, c.relname`

	listColumnsQuery = `
		select
			a.attname,
			a.attidentity <> '' or coalesce(pg_get_expr(d.adbin, d.adrelid) ~ 'nextval\(|gen_random_uuid\(|uuid_generate_v|uuidv[47]\(', false),
			coalesce(a.attnum = any (p.conkey), false)
		from pg_attribute a
		left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum and a.attgenerated = ''
		left join pg_constraint p on p.conrelid = a.attrelid and p.contype = 'p'
		where a.attrelid = $1 and a.attnum > 0 and not a.attisdropped
		order by a.attnum`

	listReferencesQuery = `
		select
			n.nspname,
			c.relname,
			array(
				select a.attname::text
				from unnest(k.conkey) with ordinality as key (attnum, position)
				join pg_attribute a on a.attrelid = k.conrelid and a.attnum = key.attnum
				order by key.position
			),
			array(
				select a.attname::text
				from unnest(k.confkey) with ordinality as key (attnum, position)
				join pg_attribute a on a.attrelid = k.confrelid and a.attnum = key.attnum
				order by key.position
			)
		from pg_constraint k
		join pg_class c on c.oid = k.confrelid
		join pg_namespace n on n.oid = c.relnamespace
		where k.conrelid = $1 and k.contype = 'f' and c.relkind = 'r'
		order by k.conname`

	listSequencesQuery = `
		select schemaname, sequencename, coalesce(last_value, start_value) + increment_by * $1::bigint
		from pg_sequences
		where not cycle
			and coalesce(last_value, start_value) + increment_by * $1::bigint between min_value and max_value`
)

type tableIdentity struct {
	oid    uint32
	schema string
	name   string
}

func (t tableIdentity) displayName() string {
	if t.schema == "public" {
		return t.name
	}

	return t.schema + "." + t.name
}

// Capture reads every row of every table in the workspace, apart from the tables skip names.
func (s *Server) Capture(ctx context.Context, skip func(table string) bool) ([]state.Table, error) {
	connection, err := s.connectWorkspace(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = connection.Close(ctx) }()

	snapshot, err := connection.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin capture: %w", err)
	}
	defer func() { _ = snapshot.Rollback(ctx) }()

	identities, err := collect(ctx, snapshot, func(row pgx.CollectableRow) (tableIdentity, error) {
		var identity tableIdentity
		err := row.Scan(&identity.oid, &identity.schema, &identity.name)

		return identity, err
	}, listTablesQuery)
	if err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}

	tables := make([]state.Table, 0, len(identities))

	for _, identity := range identities {
		if skip(identity.displayName()) {
			continue
		}

		table, err := captureTable(ctx, snapshot, identity)
		if err != nil {
			return nil, fmt.Errorf("capture table %s: %w", identity.displayName(), err)
		}

		tables = append(tables, table)
	}

	return tables, nil
}

// ShiftSequences moves every id counter in the workspace forward, so that anything derived from a generated id comes
// out different from an otherwise identical run.
func (s *Server) ShiftSequences(ctx context.Context) error {
	connection, err := s.connectWorkspace(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = connection.Close(ctx) }()

	type shiftedSequence struct {
		Schema string
		Name   string
		Next   int64
	}

	rows, err := connection.Query(ctx, listSequencesQuery, sequenceShift)
	if err != nil {
		return fmt.Errorf("list sequences: %w", err)
	}

	sequences, err := pgx.CollectRows(rows, pgx.RowToStructByPos[shiftedSequence])
	if err != nil {
		return fmt.Errorf("list sequences: %w", err)
	}

	for _, sequence := range sequences {
		name := pgx.Identifier{sequence.Schema, sequence.Name}.Sanitize()
		if _, err := connection.Exec(ctx, "select setval($1::text::regclass, $2)", name, sequence.Next); err != nil {
			return fmt.Errorf("shift sequence %s: %w", name, err)
		}
	}

	return nil
}

func captureTable(ctx context.Context, snapshot pgx.Tx, identity tableIdentity) (state.Table, error) {
	columns, err := collect(ctx, snapshot, func(row pgx.CollectableRow) (state.Column, error) {
		var column state.Column
		err := row.Scan(&column.Name, &column.IsGenerated, &column.IsKey)

		return column, err
	}, listColumnsQuery, identity.oid)
	if err != nil {
		return state.Table{}, fmt.Errorf("list columns: %w", err)
	}

	references, err := collect(ctx, snapshot, func(row pgx.CollectableRow) (state.Reference, error) {
		var (
			target    tableIdentity
			reference state.Reference
		)

		err := row.Scan(&target.schema, &target.name, &reference.Columns, &reference.TargetColumns)
		reference.Table = target.displayName()

		return reference, err
	}, listReferencesQuery, identity.oid)
	if err != nil {
		return state.Table{}, fmt.Errorf("list references: %w", err)
	}

	table := state.Table{Name: identity.displayName(), Columns: columns, References: references}
	if len(columns) == 0 {
		return table, nil
	}

	selections := make([]string, 0, len(columns))
	for _, column := range columns {
		selections = append(selections, quote(column.Name)+"::text")
	}

	query := fmt.Sprintf(
		"select %s from %s",
		strings.Join(selections, ", "),
		pgx.Identifier{identity.schema, identity.name}.Sanitize(),
	)

	table.Rows, err = collect(ctx, snapshot, func(row pgx.CollectableRow) (state.Row, error) {
		cells := make(state.Row, len(columns))
		targets := make([]any, len(columns))

		for i := range cells {
			targets[i] = &cells[i]
		}

		return cells, row.Scan(targets...)
	}, query)
	if err != nil {
		return state.Table{}, fmt.Errorf("read rows: %w", err)
	}

	return table, nil
}

func collect[T any](
	ctx context.Context, snapshot pgx.Tx, scan pgx.RowToFunc[T], query string, arguments ...any,
) ([]T, error) {
	rows, err := snapshot.Query(ctx, query, arguments...)
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, scan)
}
