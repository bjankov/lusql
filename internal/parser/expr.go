package parser

import (
	"fmt"
	"strconv"
	"strings"

	"lusql/internal/ast"
	"lusql/internal/dberr"
	"lusql/internal/tokenizer"
	"lusql/internal/value"
)

// binding is the left binding power of an infix operator (D-06), from
// loosest to tightest (GRAMMAR §2). bindNone ends an expression.
type binding int

const (
	bindNone binding = iota
	bindOr
	bindAnd
	bindPredicate
)

// cmpOps translates comparison symbols to their operator.
var cmpOps = map[string]ast.CmpOp{
	"=": ast.OpEq, "<>": ast.OpNe, "<": ast.OpLt,
	"<=": ast.OpLe, ">": ast.OpGt, ">=": ast.OpGe,
}

// ParseExpr parses the whole of src as one expression; nothing may follow
// it. Positions in errors are relative to src.
func ParseExpr(src string) (ast.Expr, error) {
	p := &parser{toks: tokenizer.Tokenize(src)}
	e, err := p.expr(bindNone)
	if err != nil {
		return nil, err
	}
	if t := p.peek(); t.Kind != tokenizer.KindEOF {
		return nil, unexpected(t)
	}
	return e, nil
}

// infixBinding returns the binding power of t as an infix operator.
func infixBinding(t tokenizer.Token) binding {
	if isKeyword(t, "OR") {
		return bindOr
	}
	if isKeyword(t, "AND") {
		return bindAnd
	}
	if isKeyword(t, "IS") || isKeyword(t, "BETWEEN") {
		return bindPredicate
	}
	if _, ok := cmpOps[t.Text]; ok && t.Kind == tokenizer.KindSymbol {
		return bindPredicate
	}
	return bindNone
}

// expr parses operators binding tighter than min. AND and OR are
// left-associative; a predicate is non-associative, so a second predicate
// operator after one is an error at that operator.
func (p *parser) expr(min binding) (ast.Expr, error) {
	left, err := p.operand()
	if err != nil {
		return nil, err
	}
	predicate := false
	for {
		t := p.peek()
		bp := infixBinding(t)
		if bp <= min {
			return left, nil
		}
		switch bp {
		case bindOr:
			p.pos++
			right, err := p.expr(bindOr)
			if err != nil {
				return nil, err
			}
			left = ast.Or{Left: left, Right: right}
		case bindAnd:
			p.pos++
			right, err := p.expr(bindAnd)
			if err != nil {
				return nil, err
			}
			left = ast.And{Left: left, Right: right}
		case bindPredicate:
			if predicate {
				return nil, unexpected(t)
			}
			predicate = true
			if left, err = p.predicate(left); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("parser: unhandled binding %d", bp)
		}
	}
}

// predicate parses the operator at the current token and its right-hand
// operands: cmp_op operand, IS [NOT] NULL, or BETWEEN operand AND operand.
func (p *parser) predicate(left ast.Expr) (ast.Expr, error) {
	t := p.peek()
	p.pos++
	if isKeyword(t, "IS") {
		not := isKeyword(p.peek(), "NOT")
		if not {
			p.pos++
		}
		if err := p.expectKeyword("NULL"); err != nil {
			return nil, err
		}
		return ast.IsNull{Expr: left, Not: not}, nil
	}
	if isKeyword(t, "BETWEEN") {
		low, err := p.operand()
		if err != nil {
			return nil, err
		}
		if err := p.expectKeyword("AND"); err != nil {
			return nil, err
		}
		high, err := p.operand()
		if err != nil {
			return nil, err
		}
		return ast.Between{Expr: left, Low: low, High: high}, nil
	}
	op, ok := cmpOps[t.Text]
	if !ok {
		return nil, fmt.Errorf("parser: unhandled predicate operator %q", t.Text)
	}
	right, err := p.operand()
	if err != nil {
		return nil, err
	}
	return ast.Compare{Op: op, Left: left, Right: right}, nil
}

// operand parses column_ref | literal | "(" expr ")".
func (p *parser) operand() (ast.Expr, error) {
	t := p.peek()
	switch {
	case t.Kind == tokenizer.KindIdent:
		p.pos++
		return p.columnRef(t)
	case t.Kind == tokenizer.KindInt:
		n, err := strconv.ParseInt(t.Text, 10, 64)
		if err != nil {
			return nil, &dberr.ParseError{Line: t.Line, Col: t.Col, Msg: fmt.Sprintf("integer %s out of range", t.Text)}
		}
		p.pos++
		return ast.Literal{Value: value.Int(n)}, nil
	case t.Kind == tokenizer.KindString:
		p.pos++
		s := strings.ReplaceAll(t.Text[1:len(t.Text)-1], "''", "'")
		return ast.Literal{Value: value.Text(s)}, nil
	case isKeyword(t, "TRUE"):
		p.pos++
		return ast.Literal{Value: value.Bool(true)}, nil
	case isKeyword(t, "FALSE"):
		p.pos++
		return ast.Literal{Value: value.Bool(false)}, nil
	case isKeyword(t, "NULL"):
		p.pos++
		return ast.Literal{Value: value.Null()}, nil
	case isSymbol(t, "("):
		p.pos++
		e, err := p.expr(bindNone)
		if err != nil {
			return nil, err
		}
		if !isSymbol(p.peek(), ")") {
			return nil, unexpected(p.peek())
		}
		p.pos++
		return e, nil
	default:
		return nil, unexpected(t)
	}
}

// columnRef finishes ident [ "." ident ] after the first identifier first.
func (p *parser) columnRef(first tokenizer.Token) (ast.ColumnRef, error) {
	if !isSymbol(p.peek(), ".") {
		return ast.ColumnRef{Column: strings.ToLower(first.Text)}, nil
	}
	p.pos++
	c := p.peek()
	if c.Kind != tokenizer.KindIdent {
		return ast.ColumnRef{}, unexpected(c)
	}
	p.pos++
	return ast.ColumnRef{Table: strings.ToLower(first.Text), Column: strings.ToLower(c.Text)}, nil
}

func isSymbol(t tokenizer.Token, s string) bool {
	return t.Kind == tokenizer.KindSymbol && t.Text == s
}
