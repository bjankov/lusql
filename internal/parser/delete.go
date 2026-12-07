package parser

import (
	"strings"

	"lusql/internal/ast"
	"lusql/internal/tokenizer"
)

// parseDelete parses DELETE FROM ident [ WHERE expr ] ";" (GRAMMAR §2). On
// error the parser is left at the offending token.
func (p *parser) parseDelete() (ast.Statement, error) {
	p.pos++ // DELETE
	if err := p.expectKeyword("FROM"); err != nil {
		return nil, err
	}
	name := p.peek()
	if name.Kind != tokenizer.KindIdent {
		return nil, unexpected(name)
	}
	p.pos++
	where, err := p.whereTail()
	if err != nil {
		return nil, err
	}
	return ast.Delete{Table: strings.ToLower(name.Text), Where: where}, nil
}
