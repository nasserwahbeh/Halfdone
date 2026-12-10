package state

import (
	"slices"
	"testing"
)

type rowOfText []string

func TestCompareIgnoresGeneratedIDs(t *testing.T) {
	expected := shopTables(ordersAt("1"), itemsOf("1", "lamp"))
	actual := shopTables(ordersAt("7"), itemsOf("7", "lamp"))

	assertDifferences(t, compareTables(expected, actual, Rules{}))
}

func TestCompareFindsExtraRowsAndTheirChildren(t *testing.T) {
	expected := shopTables(ordersAt("1"), itemsOf("1", "lamp"))
	actual := shopTables(ordersAt("1", "2"), slices.Concat(itemsOf("1", "lamp"), itemsOf("2", "lamp")))

	assertDifferences(t, compareTables(expected, actual, Rules{}), "extra orders", "extra items")
}

func TestCompareFindsMissingRows(t *testing.T) {
	expected := shopTables(ordersAt("1"), itemsOf("1", "lamp"))
	actual := shopTables(ordersAt("1"), nil)

	assertDifferences(t, compareTables(expected, actual, Rules{}), "missing items")
}

func TestCompareFindsRowThatPointsToAnotherParent(t *testing.T) {
	orders := []rowOfText{{"1", "paid"}, {"2", "refunded"}}
	expected := shopTables(orders, itemsOf("1", "lamp"))
	actual := shopTables(orders, itemsOf("2", "lamp"))

	assertDifferences(t, compareTables(expected, actual, Rules{}), "missing items", "extra items")
}

func TestCompareReportsChangedParentOnlyOnce(t *testing.T) {
	expected := shopTables([]rowOfText{{"1", "paid"}}, itemsOf("1", "lamp", "chair"))
	actual := shopTables([]rowOfText{{"1", "pending"}}, itemsOf("1", "lamp", "chair"))

	differences := compareTables(expected, actual, Rules{})
	assertDifferences(t, differences, "changed orders")

	wrong := slices.IndexFunc(differences[0].Cells, func(cell Cell) bool { return cell.IsWrong })
	if cell := differences[0].Cells[wrong]; cell.Column != "status" || *cell.Value != "pending" || *cell.Expected != "paid" {
		t.Errorf("wrong cell is %+v", cell)
	}
}

func TestCompareKeepsIDsOfSeededRows(t *testing.T) {
	seeded := shopTables([]rowOfText{{"1", "open"}, {"2", "open"}}, nil)
	expected := shopTables([]rowOfText{{"1", "paid"}, {"2", "open"}}, nil)
	actual := shopTables([]rowOfText{{"1", "open"}, {"2", "paid"}}, nil)

	assertDifferences(t, compareTables(expected, actual, LearnRules(seeded, expected, expected)),
		"changed orders", "changed orders")
}

func TestCompareSeparatesNullFromText(t *testing.T) {
	expected := shopTables([]rowOfText{{"1", "null"}}, nil)
	actual := shopTables([]rowOfText{{"1", "null"}}, nil)
	actual[0].Rows[0][1] = nil

	assertDifferences(t, compareTables(expected, actual, Rules{}), "changed orders")
}

func TestCompareHandlesTablesThatReferenceThemselves(t *testing.T) {
	employees := func(rows ...rowOfText) []Table {
		return []Table{{
			Name:       "employees",
			Columns:    []Column{{Name: "id", IsGenerated: true, IsKey: true}, {Name: "name"}, {Name: "boss_id"}},
			References: []Reference{{Columns: []string{"boss_id"}, Table: "employees", TargetColumns: []string{"id"}}},
			Rows:       buildRows(rows),
		}}
	}

	expected := employees(rowOfText{"1", "Ada", "2"}, rowOfText{"2", "Grace", "1"})
	same := employees(rowOfText{"8", "Grace", "9"}, rowOfText{"9", "Ada", "8"})
	different := employees(rowOfText{"1", "Ada", "1"}, rowOfText{"2", "Grace", "1"})

	assertDifferences(t, compareTables(expected, same, Rules{}))

	if len(compareTables(expected, different, Rules{})) == 0 {
		t.Error("a changed boss went unnoticed")
	}
}

func TestLearnRulesFindsColumnsThatChangeOnTheirOwn(t *testing.T) {
	first := shopTables([]rowOfText{{"1", "ref-1"}}, nil)
	second := shopTables([]rowOfText{{"1001", "ref-1001"}}, nil)

	rules := LearnRules(nil, first, second)

	if names := rules.Volatile.Names(); !slices.Equal(names, []string{"orders.status"}) {
		t.Errorf("volatile columns are %v", names)
	}

	assertDifferences(t, compareTables(first, second, rules))
}

func TestCompareLeavesOutIgnoredTables(t *testing.T) {
	rules := Rules{Volatile: Volatile{}}
	rules.Volatile.Add("orders", EveryColumn)

	assertDifferences(t, compareTables(shopTables(ordersAt("1"), nil), shopTables(ordersAt("1", "2"), nil), rules))
}

func TestVolatileMatchesPatterns(t *testing.T) {
	volatile := Volatile{}
	volatile.Add("dbos.*", EveryColumn)
	volatile.Add("*", "updated_at")

	tests := map[[2]string]bool{
		{"dbos.workflow_status", "status"}:  true,
		{"orders", "updated_at"}:            true,
		{"orders", "status"}:                false,
		{"public_dbos.workflows", "status"}: false,
	}

	for name, want := range tests {
		if got := volatile.Has(name[0], name[1]); got != want {
			t.Errorf("%s.%s is volatile: %v, want %v", name[0], name[1], got, want)
		}
	}
}

func TestCompareCalls(t *testing.T) {
	expected := map[string]int{"POST /charges": 1, "POST /emails": 1}
	actual := map[string]int{"POST /charges": 2, "POST /refunds": 1}

	want := []CallDifference{
		{Call: "POST /charges", Count: 2, Expected: 1},
		{Call: "POST /emails", Count: 0, Expected: 1},
		{Call: "POST /refunds", Count: 1, Expected: 0},
	}

	if got := compareCalls(expected, actual); !slices.Equal(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func shopTables(orders, items []rowOfText) []Table {
	return []Table{
		{
			Name:    "orders",
			Columns: []Column{{Name: "id", IsGenerated: true, IsKey: true}, {Name: "status"}},
			Rows:    buildRows(orders),
		},
		{
			Name:       "items",
			Columns:    []Column{{Name: "order_id"}, {Name: "product"}},
			References: []Reference{{Columns: []string{"order_id"}, Table: "orders", TargetColumns: []string{"id"}}},
			Rows:       buildRows(items),
		},
	}
}

func ordersAt(ids ...string) []rowOfText {
	orders := make([]rowOfText, 0, len(ids))
	for _, id := range ids {
		orders = append(orders, rowOfText{id, "paid"})
	}

	return orders
}

func itemsOf(orderID string, products ...string) []rowOfText {
	items := make([]rowOfText, 0, len(products))
	for _, product := range products {
		items = append(items, rowOfText{orderID, product})
	}

	return items
}

func buildRows(texts []rowOfText) []Row {
	rows := make([]Row, 0, len(texts))

	for _, cells := range texts {
		row := make(Row, len(cells))
		for i := range cells {
			row[i] = &cells[i]
		}

		rows = append(rows, row)
	}

	return rows
}

func assertDifferences(t *testing.T, differences []RowDifference, want ...string) {
	t.Helper()

	got := make([]string, 0, len(differences))
	for _, difference := range differences {
		got = append(got, string(difference.Kind)+" "+difference.Table)
	}

	if !slices.Equal(got, want) {
		t.Errorf("got differences %q, want %q", got, want)
	}
}
