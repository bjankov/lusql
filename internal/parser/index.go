package parser

import (
	"strings"

	"lusql/internal/ast"
	"lusql/internal/tokenizer"
)

// parseCreateIndex parses INDEX ident ON ident "(" ident ")" USING
// (HASH | BTREE) ";" after CREATE has been consumed. On error the parser is
// left at the offending token.
func (p *parser) parseCreateIndex() (ast.Statement, error) {
	if err := p.expectKeyword("INDEX"); err != nil {
		return nil, err
	}
	name, err := p.ident()
	if err != nil {
		return nil, err
	}
	if err := p.expectKeyword("ON"); err != nil {
		return nil, err
	}
	table, err := p.ident()
	if err != nil {
		return nil, err
	}
	if !isSymbol(p.peek(), "(") {
		return nil, unexpected(p.peek())
	}
	p.pos++
	column, err := p.ident()
	if err != nil {
		return nil, err
	}
	if !isSymbol(p.peek(), ")") {
		return nil, unexpected(p.peek())
	}
	p.pos++
	if err := p.expectKeyword("USING"); err != nil {
		return nil, err
	}
	var method ast.IndexMethod
	if isKeyword(p.peek(), "HASH") {
		method = ast.IndexHash
	} else if isKeyword(p.peek(), "BTREE") {
		method = ast.IndexBTree
	} else {
		return nil, unexpected(p.peek())
	}
	p.pos++
	if !isSemicolon(p.peek()) {
		return nil, unexpected(p.peek())
	}
	p.pos++
	return ast.CreateIndex{Name: name, Table: table, Column: column, Method: method}, nil
}

// ident consumes an identifier token and returns its text folded to
// lowercase.
func (p *parser) ident() (string, error) {
	t := p.peek()
	if t.Kind != tokenizer.KindIdent {
		return "", unexpected(t)
	}
	p.pos++
	return strings.ToLower(t.Text), nil
}
