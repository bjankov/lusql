package engine

import (
	"fmt"

	"lusql/internal/ast"
	"lusql/internal/catalog"
	"lusql/internal/dberr"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// boundSelect is a SELECT resolved against the catalog: its tables in
// FROM/JOIN written order with their heaps and ON conditions, and for each
// output column its bare name and its position in the combined row (the
// tables' rows concatenated in written order), plus the WHERE, the ORDER
// BY keys and the scope every clause but the ONs sees.
type boundSelect struct {
	tables    []boundTable
	scope     scope
	names     []string
	positions []int
	where     expr
	keys      []sortKey
}

// boundTable is one table of a SELECT: its schema, its heap and, for a
// JOIN's table, its bound ON (nil for the FROM table).
type boundTable struct {
	table catalog.Table
	heap  *storage.Heap
	on    expr
}

// scope is what a column reference can see: tables in FROM/JOIN written
// order, each with the position of its first column in the combined row.
type scope []scopeTable

// scopeTable is one visible table and the name that qualifies its columns.
type scopeTable struct {
	name   string
	table  catalog.Table
	offset int
}

// singleScope is the scope of a statement over the one table t, known by
// name.
func singleScope(t catalog.Table, name string) scope {
	return scope{{name: name, table: t}}
}

// bindSelect resolves s against the catalog as it is now (D-13). The order
// is fixed (Phase 5 conventions): the FROM table, then each JOIN in turn
// (its table, then its ON, which sees the tables up to and including its
// own), then the select list left to right, then WHERE depth-first left to
// right, then the ORDER BY keys left to right, so the leftmost wrong item is
// the one reported. The caller holds the read lock.
func (e *Engine) bindSelect(s ast.Select) (boundSelect, error) {
	var b boundSelect
	var sc scope
	add := func(ref ast.TableRef) error {
		t, heap, err := e.table(ref.Name)
		if err != nil {
			return err
		}
		name := scopeOf(ref)
		for _, st := range sc {
			if st.name == name {
				return &dberr.BindError{Msg: fmt.Sprintf("table name %q specified more than once", name)}
			}
		}
		offset := 0
		if len(sc) > 0 {
			last := sc[len(sc)-1]
			offset = last.offset + len(last.table.Columns)
		}
		sc = append(sc, scopeTable{name: name, table: t, offset: offset})
		b.tables = append(b.tables, boundTable{table: t, heap: heap})
		return nil
	}
	if err := add(s.From); err != nil {
		return boundSelect{}, err
	}
	for _, j := range s.Joins {
		if err := add(j.Table); err != nil {
			return boundSelect{}, err
		}
		on, err := bindCondition(sc, j.On, "ON")
		if err != nil {
			return boundSelect{}, err
		}
		b.tables[len(b.tables)-1].on = on
	}
	if s.Star {
		for _, st := range sc {
			for i, col := range st.table.Columns {
				b.names = append(b.names, col.Name)
				b.positions = append(b.positions, st.offset+i)
			}
		}
	}
	for _, ref := range s.Columns {
		pos, col, err := bindColumn(sc, ref)
		if err != nil {
			return boundSelect{}, err
		}
		b.names = append(b.names, col.Name)
		b.positions = append(b.positions, pos)
	}
	if s.Where != nil {
		where, err := bindWhere(sc, s.Where)
		if err != nil {
			return boundSelect{}, err
		}
		b.where = where
	}
	// ORDER BY binds against the tables, not the select list, because Sort
	// runs below the projection.
	for _, item := range s.OrderBy {
		pos, _, err := bindColumn(sc, item.Column)
		if err != nil {
			return boundSelect{}, err
		}
		b.keys = append(b.keys, sortKey{pos: pos, desc: item.Desc})
	}
	b.scope = sc
	return b, nil
}

// tableAt is the index in sc of the table whose columns hold position pos
// of the combined row.
func tableAt(sc scope, pos int) int {
	i := len(sc) - 1
	for sc[i].offset > pos {
		i--
	}
	return i
}

// columnName is the column at position pos of the combined row, qualified
// by its table's scope name.
func columnName(sc scope, pos int) string {
	st := sc[tableAt(sc, pos)]
	return st.name + "." + st.table.Columns[pos-st.offset].Name
}

// scopeOf is the name that qualifies from's columns: once a table has an
// alias, only the alias does (GRAMMAR §3).
func scopeOf(from ast.TableRef) string {
	if from.Alias != "" {
		return from.Alias
	}
	return from.Name
}

// bindColumn returns the position in the combined row of the column ref
// names, and that column. A qualified column resolves to the visible table
// with that scope name, a bare one to the one visible table that has it.
// A qualifier that is no visible table's scope name, a column no candidate
// table has, or a bare column two or more visible tables have, yields a
// *dberr.BindError naming the reference as written, lowercase.
func bindColumn(sc scope, ref ast.ColumnRef) (int, catalog.Column, error) {
	if ref.Table != "" {
		for _, st := range sc {
			if st.name != ref.Table {
				continue
			}
			idx, err := st.table.ColumnIndex(ref.Column)
			if err != nil {
				return 0, catalog.Column{}, &dberr.BindError{Msg: fmt.Sprintf("column %q does not exist", ref.Table+"."+ref.Column)}
			}
			return st.offset + idx, st.table.Columns[idx], nil
		}
		return 0, catalog.Column{}, &dberr.BindError{Msg: fmt.Sprintf("unknown table or alias %q", ref.Table)}
	}
	found := false
	var pos int
	var col catalog.Column
	for _, st := range sc {
		idx, err := st.table.ColumnIndex(ref.Column)
		if err != nil {
			continue
		}
		if found {
			return 0, catalog.Column{}, &dberr.BindError{Msg: fmt.Sprintf("column %q is ambiguous", ref.Column)}
		}
		found = true
		pos, col = st.offset+idx, st.table.Columns[idx]
	}
	if !found {
		return 0, catalog.Column{}, &dberr.BindError{Msg: fmt.Sprintf("column %q does not exist", ref.Column)}
	}
	return pos, col, nil
}

// checkFits accepts v as a value of col when it is NULL or of col's kind;
// otherwise it is a *dberr.TypeError (INSERT's and UPDATE's message).
func checkFits(col catalog.Column, v value.Value) error {
	if v.Kind != value.KindNull && v.Kind != col.Type {
		return &dberr.TypeError{Msg: fmt.Sprintf("column %q is %v but the value is %v", col.Name, col.Type, v.Kind)}
	}
	return nil
}
