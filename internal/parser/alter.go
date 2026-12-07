package parser

import (
	"strings"

	"lusql/internal/ast"
	"lusql/internal/tokenizer"
)

// parseAlterTable parses ALTER TABLE ident ADD COLUMN column_def ";"
// (GRAMMAR §2). On error the parser is left at the offending token.
func (p *parser) parseAlterTable() (ast.Statement, error) {
	p.pos++ // ALTER
	if err := p.expectKeyword("TABLE"); err != nil {
		return nil, err
	}
	name := p.peek()
	if name.Kind != tokenizer.KindIdent {
		return nil, unexpected(name)
	}
	p.pos++
	if err := p.expectKeyword("ADD"); err != nil {
		return nil, err
	}
	if err := p.expectKeyword("COLUMN"); err != nil {
		return nil, err
	}
	def, err := p.columnDef()
	if err != nil {
		return nil, err
	}
	if !isSemicolon(p.peek()) {
		return nil, unexpected(p.peek())
	}
	p.pos++
	return ast.AddColumn{Table: strings.ToLower(name.Text), Column: def}, nil
}
