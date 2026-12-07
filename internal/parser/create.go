package parser

import (
	"fmt"
	"strconv"
	"strings"

	"lusql/internal/ast"
	"lusql/internal/dberr"
	"lusql/internal/tokenizer"
)

// parseCreate parses a statement starting with CREATE: CREATE TABLE or
// CREATE INDEX. On error the parser is left at the offending token.
func (p *parser) parseCreate() (ast.Statement, error) {
	p.pos++ // CREATE
	if isKeyword(p.peek(), "INDEX") {
		return p.parseCreateIndex()
	}
	if err := p.expectKeyword("TABLE"); err != nil {
		return nil, err
	}
	return p.parseCreateTable()
}

// parseCreateTable parses ident "(" column_def { "," column_def } ")" ";"
// after CREATE TABLE (GRAMMAR §2, §4).
func (p *parser) parseCreateTable() (ast.Statement, error) {
	name := p.peek()
	if name.Kind != tokenizer.KindIdent {
		return nil, unexpected(name)
	}
	p.pos++
	stmt := ast.CreateTable{Name: strings.ToLower(name.Text)}
	if !isSymbol(p.peek(), "(") {
		return nil, unexpected(p.peek())
	}
	p.pos++
	for {
		def, err := p.columnDef()
		if err != nil {
			return nil, err
		}
		stmt.Columns = append(stmt.Columns, def)
		if !isSymbol(p.peek(), ",") {
			break
		}
		p.pos++
	}
	if !isSymbol(p.peek(), ")") {
		return nil, unexpected(p.peek())
	}
	p.pos++
	if !isSemicolon(p.peek()) {
		return nil, unexpected(p.peek())
	}
	p.pos++
	return stmt, nil
}

// columnDef parses ident type, where type is a type keyword or a
// non-reserved identifier, and VARCHAR may take "(" digits ")".
func (p *parser) columnDef() (ast.ColumnDef, error) {
	name := p.peek()
	if name.Kind != tokenizer.KindIdent {
		return ast.ColumnDef{}, unexpected(name)
	}
	p.pos++
	typ := p.peek()
	if typ.Kind != tokenizer.KindIdent && !isTypeKeyword(typ) {
		return ast.ColumnDef{}, unexpected(typ)
	}
	p.pos++
	if isKeyword(typ, "VARCHAR") && isSymbol(p.peek(), "(") {
		p.pos++
		if err := p.varcharLength(); err != nil {
			return ast.ColumnDef{}, err
		}
	}
	return ast.ColumnDef{Name: strings.ToLower(name.Text), Type: strings.ToLower(typ.Text)}, nil
}

// varcharLength parses digits ")" after VARCHAR's "(": a non-negative
// integer in 0..MaxInt64, which is then dropped.
func (p *parser) varcharLength() error {
	n := p.peek()
	if n.Kind != tokenizer.KindInt || strings.HasPrefix(n.Text, "-") {
		return unexpected(n)
	}
	if _, err := strconv.ParseInt(n.Text, 10, 64); err != nil {
		return &dberr.ParseError{Line: n.Line, Col: n.Col, Msg: fmt.Sprintf("integer %s out of range", n.Text)}
	}
	p.pos++
	if !isSymbol(p.peek(), ")") {
		return unexpected(p.peek())
	}
	p.pos++
	return nil
}

// isTypeKeyword reports whether t is one of the reserved type names
// (GRAMMAR §4). Only keyword tokens can carry these texts, since the
// names are reserved.
func isTypeKeyword(t tokenizer.Token) bool {
	switch strings.ToUpper(t.Text) {
	case "INTEGER", "BIGINT", "TEXT", "VARCHAR", "BOOLEAN":
		return true
	default:
		return false
	}
}
