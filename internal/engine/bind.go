package engine

import (
	"fmt"

	"lusql/internal/ast"
	"lusql/internal/catalog"
	"lusql/internal/dberr"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// boundSelect is a single-table SELECT resolved against the catalog: the
// table, its heap, and for each output column its bare name and its index in
// the table's rows, plus the ORDER BY keys.
type boundSelect struct {
	table     catalog.Table
	heap      *storage.Heap
	names     []string
	positions []int
	where     expr
	keys      []sortKey
}

// bindSelect resolves s against the catalog as it is now (D-13). The order
// is fixed: any JOIN is an ExecError before anything is bound (Phase 4),
// then the FROM table, then the select list left to right, then WHERE
// depth-first left to right, then the ORDER BY
// keys left to right, so the leftmost wrong item is the one reported. The caller holds the read lock.
func (e *Engine) bindSelect(s ast.Select) (boundSelect, error) {
	if len(s.Joins) > 0 {
		return boundSelect{}, &dberr.ExecError{Msg: "joins are not supported yet"}
	}
	t, heap, err := e.table(s.From.Name)
	if err != nil {
		return boundSelect{}, err
	}
	b := boundSelect{table: t, heap: heap}
	scope := scopeOf(s.From)
	if s.Star {
		for i, col := range t.Columns {
			b.names = append(b.names, col.Name)
			b.positions = append(b.positions, i)
		}
	}
	for _, ref := range s.Columns {
		idx, err := bindColumn(t, scope, ref)
		if err != nil {
			return boundSelect{}, err
		}
		b.names = append(b.names, t.Columns[idx].Name)
		b.positions = append(b.positions, idx)
	}
	if s.Where != nil {
		where, err := bindWhere(t, scope, s.Where)
		if err != nil {
			return boundSelect{}, err
		}
		b.where = where
	}
	// ORDER BY binds against the table, not the select list, because Sort
	// runs below the projection.
	for _, item := range s.OrderBy {
		idx, err := bindColumn(t, scope, item.Column)
		if err != nil {
			return boundSelect{}, err
		}
		b.keys = append(b.keys, sortKey{pos: idx, desc: item.Desc})
	}
	return b, nil
}

// scopeOf is the name that qualifies from's columns: once a table has an
// alias, only the alias does (GRAMMAR §3).
func scopeOf(from ast.TableRef) string {
	if from.Alias != "" {
		return from.Alias
	}
	return from.Name
}

// bindColumn returns the index in t of the column ref names, where scope is
// the name t is known by. A qualifier other than scope, or a column t lacks,
// yields a *dberr.BindError naming the reference as written, lowercase.
func bindColumn(t catalog.Table, scope string, ref ast.ColumnRef) (int, error) {
	written := ref.Column
	if ref.Table != "" {
		if ref.Table != scope {
			return 0, &dberr.BindError{Msg: fmt.Sprintf("unknown table or alias %q", ref.Table)}
		}
		written = ref.Table + "." + ref.Column
	}
	idx, err := t.ColumnIndex(ref.Column)
	if err != nil {
		return 0, &dberr.BindError{Msg: fmt.Sprintf("column %q does not exist", written)}
	}
	return idx, nil
}

// checkFits accepts v as a value of col when it is NULL or of col's kind;
// otherwise it is a *dberr.TypeError (INSERT's and UPDATE's message).
func checkFits(col catalog.Column, v value.Value) error {
	if v.Kind != value.KindNull && v.Kind != col.Type {
		return &dberr.TypeError{Msg: fmt.Sprintf("column %q is %v but the value is %v", col.Name, col.Type, v.Kind)}
	}
	return nil
}
