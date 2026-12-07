// Package parser turns a script into one parse result per statement, by
// hand-written recursive descent (D-06).
package parser

import (
	"fmt"
	"strings"

	"lusql/internal/ast"
	"lusql/internal/dberr"
	"lusql/internal/tokenizer"
)

// Result is the outcome of parsing one statement: exactly one of Stmt and
// Err is non-nil.
type Result struct {
	Stmt ast.Statement
	Err  error
}

// parser walks the tokens of one script.
type parser struct {
	toks []tokenizer.Token
	pos  int
}

// ParseScript splits src into statements (D-44) and parses each one.
// Positions in errors are relative to src.
func ParseScript(src string) []Result {
	p := &parser{toks: tokenizer.Tokenize(src)}
	var results []Result
	for p.peek().Kind != tokenizer.KindEOF {
		results = append(results, p.statement())
	}
	return results
}

func (p *parser) peek() tokenizer.Token { return p.toks[p.pos] }

func isSemicolon(t tokenizer.Token) bool {
	return t.Kind == tokenizer.KindSymbol && t.Text == ";"
}

func isKeyword(t tokenizer.Token, word string) bool {
	return t.Kind == tokenizer.KindKeyword && strings.ToUpper(t.Text) == word
}

// statement parses one statement including its `;`. After an error it skips
// past the first `;` at or after the offending token.
func (p *parser) statement() Result {
	first := p.peek()
	if isSemicolon(first) {
		p.pos++
		return Result{Err: &dberr.ParseError{Line: first.Line, Col: first.Col, Msg: "empty statement"}}
	}
	var stmt ast.Statement
	var err error
	if isKeyword(first, "DROP") {
		stmt, err = p.parseDropTable()
	} else if isKeyword(first, "SELECT") {
		stmt, err = p.parseSelect()
	} else if isKeyword(first, "INSERT") {
		stmt, err = p.parseInsert()
	} else if isKeyword(first, "UPDATE") {
		stmt, err = p.parseUpdate()
	} else if isKeyword(first, "DELETE") {
		stmt, err = p.parseDelete()
	} else if isKeyword(first, "CREATE") {
		stmt, err = p.parseCreate()
	} else if isKeyword(first, "ALTER") {
		stmt, err = p.parseAlterTable()
	} else if isSymbol(first, ".") {
		stmt, err = p.parseMeta()
	} else {
		err = unexpected(first)
	}
	if err != nil {
		if p.peek().Kind == tokenizer.KindEOF {
			err = &dberr.ParseError{Line: first.Line, Col: first.Col, Msg: "unterminated statement"}
		}
		p.skipPastSemicolon()
		return Result{Err: err}
	}
	return Result{Stmt: stmt}
}

// skipPastSemicolon advances past the first `;` at or after the current
// token, or to EOF if there is none.
func (p *parser) skipPastSemicolon() {
	for p.peek().Kind != tokenizer.KindEOF {
		t := p.peek()
		p.pos++
		if isSemicolon(t) {
			return
		}
	}
}

// parseDropTable parses DROP TABLE [IF EXISTS] name ";". On error the
// parser is left at the offending token.
func (p *parser) parseDropTable() (ast.Statement, error) {
	p.pos++ // DROP
	if err := p.expectKeyword("TABLE"); err != nil {
		return nil, err
	}
	var stmt ast.DropTable
	if isKeyword(p.peek(), "IF") {
		p.pos++
		if err := p.expectKeyword("EXISTS"); err != nil {
			return nil, err
		}
		stmt.IfExists = true
	}
	name := p.peek()
	if name.Kind != tokenizer.KindIdent {
		return nil, unexpected(name)
	}
	p.pos++
	stmt.Name = strings.ToLower(name.Text)
	if !isSemicolon(p.peek()) {
		return nil, unexpected(p.peek())
	}
	p.pos++
	return stmt, nil
}

func (p *parser) expectKeyword(word string) error {
	if !isKeyword(p.peek(), word) {
		return unexpected(p.peek())
	}
	p.pos++
	return nil
}

// unexpected builds the ParseError for token t. An unterminated string is
// reported as such; other text is quoted with %q, so non-printable
// characters and invalid UTF-8 appear escaped.
func unexpected(t tokenizer.Token) error {
	msg := fmt.Sprintf("unexpected %q", t.Text)
	if t.Kind == tokenizer.KindIllegal && strings.HasPrefix(t.Text, "'") {
		msg = "unterminated string"
	}
	return &dberr.ParseError{Line: t.Line, Col: t.Col, Msg: msg}
}
