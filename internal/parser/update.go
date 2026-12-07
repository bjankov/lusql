package parser

import (
	"strings"

	"lusql/internal/ast"
	"lusql/internal/tokenizer"
)

// parseUpdate parses UPDATE ident SET assignment { "," assignment }
// [ WHERE expr ] ";" (GRAMMAR §2). On error the parser is left at the
// offending token.
func (p *parser) parseUpdate() (ast.Statement, error) {
	p.pos++ // UPDATE
	name := p.peek()
	if name.Kind != tokenizer.KindIdent {
		return nil, unexpected(name)
	}
	p.pos++
	stmt := ast.Update{Table: strings.ToLower(name.Text)}
	if err := p.expectKeyword("SET"); err != nil {
		return nil, err
	}
	for {
		a, err := p.assignment()
		if err != nil {
			return nil, err
		}
		stmt.Set = append(stmt.Set, a)
		if !isSymbol(p.peek(), ",") {
			break
		}
		p.pos++
	}
	where, err := p.whereTail()
	if err != nil {
		return nil, err
	}
	stmt.Where = where
	return stmt, nil
}

// assignment parses ident "=" literal.
func (p *parser) assignment() (ast.Assignment, error) {
	col := p.peek()
	if col.Kind != tokenizer.KindIdent {
		return ast.Assignment{}, unexpected(col)
	}
	p.pos++
	if !isSymbol(p.peek(), "=") {
		return ast.Assignment{}, unexpected(p.peek())
	}
	p.pos++
	v, err := p.literal()
	if err != nil {
		return ast.Assignment{}, err
	}
	return ast.Assignment{Column: strings.ToLower(col.Text), Value: v}, nil
}

// whereTail parses [ WHERE expr ] ";" ending an UPDATE or DELETE. The
// returned expression is nil without WHERE.
func (p *parser) whereTail() (ast.Expr, error) {
	var where ast.Expr
	if isKeyword(p.peek(), "WHERE") {
		p.pos++
		e, err := p.expr(bindNone)
		if err != nil {
			return nil, err
		}
		where = e
	}
	if !isSemicolon(p.peek()) {
		return nil, unexpected(p.peek())
	}
	p.pos++
	return where, nil
}
