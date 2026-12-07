package parser

import (
	"fmt"
	"strings"

	"lusql/internal/ast"
	"lusql/internal/dberr"
	"lusql/internal/tokenizer"
)

// parseMeta parses a meta-command: ".plan" select or ".exit" ";"
// (GRAMMAR §2). The name is the dot plus the identifier or keyword that
// starts right after it on the same line; otherwise it is just the dot. An
// unknown name is reported at the dot and leaves the parser there, so it is
// never turned into an unterminated-statement error. Other errors leave the
// parser at the offending token.
func (p *parser) parseMeta() (ast.Statement, error) {
	dot := p.peek()
	name := "."
	next := p.toks[p.pos+1]
	if (next.Kind == tokenizer.KindIdent || next.Kind == tokenizer.KindKeyword) &&
		next.Line == dot.Line && next.Col == dot.Col+1 {
		name += next.Text
	}
	upper := strings.ToUpper(name)
	if upper != ".PLAN" && upper != ".EXIT" {
		return nil, &dberr.ParseError{Line: dot.Line, Col: dot.Col, Msg: fmt.Sprintf("unknown meta-command %q", name)}
	}
	p.pos += 2 // the dot and its word
	if upper == ".EXIT" {
		if !isSemicolon(p.peek()) {
			return nil, unexpected(p.peek())
		}
		p.pos++
		return ast.Exit{}, nil
	}
	if !isKeyword(p.peek(), "SELECT") {
		return nil, unexpected(p.peek())
	}
	stmt, err := p.parseSelect()
	if err != nil {
		return nil, err
	}
	switch n := stmt.(type) {
	case ast.Select:
		return ast.Plan{Select: n}, nil
	default:
		panic(fmt.Sprintf("unhandled node %T", n))
	}
}
