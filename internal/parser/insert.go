package parser

import (
	"strings"

	"lusql/internal/ast"
	"lusql/internal/tokenizer"
	"lusql/internal/value"
)

// parseInsert parses INSERT INTO ident [ "(" ident { "," ident } ")" ]
// VALUES row { "," row } ";" (GRAMMAR §2). On error the parser is left at
// the offending token.
func (p *parser) parseInsert() (ast.Statement, error) {
	p.pos++ // INSERT
	if err := p.expectKeyword("INTO"); err != nil {
		return nil, err
	}
	name := p.peek()
	if name.Kind != tokenizer.KindIdent {
		return nil, unexpected(name)
	}
	p.pos++
	stmt := ast.Insert{Table: strings.ToLower(name.Text)}
	if isSymbol(p.peek(), "(") {
		p.pos++
		cols, err := p.columnList()
		if err != nil {
			return nil, err
		}
		stmt.Columns = cols
	}
	if err := p.expectKeyword("VALUES"); err != nil {
		return nil, err
	}
	for {
		r, err := p.row()
		if err != nil {
			return nil, err
		}
		stmt.Rows = append(stmt.Rows, r)
		if !isSymbol(p.peek(), ",") {
			break
		}
		p.pos++
	}
	if !isSemicolon(p.peek()) {
		return nil, unexpected(p.peek())
	}
	p.pos++
	return stmt, nil
}

// columnList parses ident { "," ident } ")" after the opening "(".
func (p *parser) columnList() ([]string, error) {
	var cols []string
	for {
		t := p.peek()
		if t.Kind != tokenizer.KindIdent {
			return nil, unexpected(t)
		}
		p.pos++
		cols = append(cols, strings.ToLower(t.Text))
		if !isSymbol(p.peek(), ",") {
			break
		}
		p.pos++
	}
	if !isSymbol(p.peek(), ")") {
		return nil, unexpected(p.peek())
	}
	p.pos++
	return cols, nil
}

// row parses "(" literal { "," literal } ")".
func (p *parser) row() ([]value.Value, error) {
	if !isSymbol(p.peek(), "(") {
		return nil, unexpected(p.peek())
	}
	p.pos++
	var vals []value.Value
	for {
		v, err := p.literal()
		if err != nil {
			return nil, err
		}
		vals = append(vals, v)
		if !isSymbol(p.peek(), ",") {
			break
		}
		p.pos++
	}
	if !isSymbol(p.peek(), ")") {
		return nil, unexpected(p.peek())
	}
	p.pos++
	return vals, nil
}
