package parser

import (
	"strings"

	"lusql/internal/ast"
	"lusql/internal/tokenizer"
)

// parseSelect parses a SELECT statement including its ";" (GRAMMAR §2).
// Clauses are taken in grammar order, so a misplaced or out-of-scope clause
// is reported at its first token. On error the parser is left at the
// offending token.
func (p *parser) parseSelect() (ast.Statement, error) {
	p.pos++ // SELECT
	var stmt ast.Select
	if isSymbol(p.peek(), "*") {
		p.pos++
		stmt.Star = true
	} else {
		for {
			c, err := p.selectColumn()
			if err != nil {
				return nil, err
			}
			stmt.Columns = append(stmt.Columns, c)
			if !isSymbol(p.peek(), ",") {
				break
			}
			p.pos++
		}
	}
	if err := p.expectKeyword("FROM"); err != nil {
		return nil, err
	}
	from, err := p.tableRef()
	if err != nil {
		return nil, err
	}
	stmt.From = from
	for isKeyword(p.peek(), "JOIN") {
		p.pos++
		j, err := p.join()
		if err != nil {
			return nil, err
		}
		stmt.Joins = append(stmt.Joins, j)
	}
	if isKeyword(p.peek(), "WHERE") {
		p.pos++
		if stmt.Where, err = p.expr(bindNone); err != nil {
			return nil, err
		}
	}
	if isKeyword(p.peek(), "ORDER") {
		p.pos++
		if stmt.OrderBy, err = p.orderBy(); err != nil {
			return nil, err
		}
	}
	if !isSemicolon(p.peek()) {
		return nil, unexpected(p.peek())
	}
	p.pos++
	return stmt, nil
}

// selectColumn parses one column_ref of the select list.
func (p *parser) selectColumn() (ast.ColumnRef, error) {
	t := p.peek()
	if t.Kind != tokenizer.KindIdent {
		return ast.ColumnRef{}, unexpected(t)
	}
	p.pos++
	return p.columnRef(t)
}

// tableRef parses ident [ ident ]. Keywords are reserved, so a join word or
// AS after the table is never taken as its alias.
func (p *parser) tableRef() (ast.TableRef, error) {
	name := p.peek()
	if name.Kind != tokenizer.KindIdent {
		return ast.TableRef{}, unexpected(name)
	}
	p.pos++
	ref := ast.TableRef{Name: strings.ToLower(name.Text)}
	if alias := p.peek(); alias.Kind == tokenizer.KindIdent {
		p.pos++
		ref.Alias = strings.ToLower(alias.Text)
	}
	return ref, nil
}

// join parses table_ref ON expr after JOIN.
func (p *parser) join() (ast.Join, error) {
	table, err := p.tableRef()
	if err != nil {
		return ast.Join{}, err
	}
	if err := p.expectKeyword("ON"); err != nil {
		return ast.Join{}, err
	}
	on, err := p.expr(bindNone)
	if err != nil {
		return ast.Join{}, err
	}
	return ast.Join{Table: table, On: on}, nil
}

// orderBy parses BY order_item { "," order_item } after ORDER.
func (p *parser) orderBy() ([]ast.OrderItem, error) {
	if err := p.expectKeyword("BY"); err != nil {
		return nil, err
	}
	var items []ast.OrderItem
	for {
		c, err := p.selectColumn()
		if err != nil {
			return nil, err
		}
		item := ast.OrderItem{Column: c}
		if isKeyword(p.peek(), "DESC") {
			p.pos++
			item.Desc = true
		} else if isKeyword(p.peek(), "ASC") {
			p.pos++
		}
		items = append(items, item)
		if !isSymbol(p.peek(), ",") {
			return items, nil
		}
		p.pos++
	}
}
