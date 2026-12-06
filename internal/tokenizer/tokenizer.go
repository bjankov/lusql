// Package tokenizer splits SQL text into tokens carrying their kind, exact
// source text and 1-based line:column position.
package tokenizer

import (
	"strings"
	"unicode/utf8"
)

// Kind is the closed set of token kinds.
type Kind int

const (
	KindEOF Kind = iota
	KindIllegal
	KindKeyword
	KindIdent
	KindInt
	KindString
	KindSymbol
)

// Token is one lexical unit. Text is the exact source text; Line and Col are
// 1-based and point at the token's first character (Col counts code points).
type Token struct {
	Kind Kind
	Text string
	Line int
	Col  int
}

// reserved holds the GRAMMAR §2 keywords plus the reserved GRAMMAR §5 words.
var reserved = map[string]bool{
	"ADD": true, "ALTER": true, "AND": true, "ASC": true, "BETWEEN": true,
	"BIGINT": true, "BOOLEAN": true, "BTREE": true, "BY": true, "COLUMN": true,
	"CREATE": true, "DELETE": true, "DESC": true, "DROP": true, "EXISTS": true,
	"FALSE": true, "FROM": true, "HASH": true, "IF": true, "INDEX": true,
	"INSERT": true, "INTEGER": true, "INTO": true, "IS": true, "JOIN": true,
	"NOT": true, "NULL": true, "ON": true, "OR": true, "ORDER": true,
	"SELECT": true, "SET": true, "TABLE": true, "TEXT": true, "TRUE": true,
	"UPDATE": true, "USING": true, "VALUES": true, "VARCHAR": true, "WHERE": true,

	"AS": true, "BEGIN": true, "CHECK": true, "COMMIT": true, "CROSS": true,
	"DEFAULT": true, "DISTINCT": true, "FULL": true, "GROUP": true,
	"HAVING": true, "IN": true, "INNER": true, "KEY": true, "LEFT": true,
	"LIKE": true, "LIMIT": true, "NATURAL": true, "OFFSET": true,
	"OUTER": true, "PRIMARY": true, "RIGHT": true, "ROLLBACK": true,
	"UNIQUE": true,
}

// scanner walks the input one code point at a time, tracking the position.
type scanner struct {
	src  string
	pos  int
	line int
	col  int
}

// peek returns the byte at offset off from the current position; callers
// check more(off) first.
func (s *scanner) peek(off int) byte { return s.src[s.pos+off] }

// more reports whether a byte exists at offset off from the current position.
func (s *scanner) more(off int) bool { return s.pos+off < len(s.src) }

// next advances past one code point (an invalid UTF-8 byte counts as one).
func (s *scanner) next() {
	_, size := utf8.DecodeRuneInString(s.src[s.pos:])
	if s.src[s.pos] == '\n' {
		s.line++
		s.col = 1
	} else {
		s.col++
	}
	s.pos += size
}

func isDigit(c byte) bool     { return c >= '0' && c <= '9' }
func isWordStart(c byte) bool { return c == '_' || (c|0x20) >= 'a' && (c|0x20) <= 'z' }
func isWordByte(c byte) bool  { return isWordStart(c) || isDigit(c) }

// Tokenize splits input into tokens. It never fails: bad input becomes
// KindIllegal tokens. The last token is always KindEOF.
func Tokenize(input string) []Token {
	s := &scanner{src: input, line: 1, col: 1}
	var toks []Token
	for {
		s.skipSpaceAndComments()
		start, line, col := s.pos, s.line, s.col
		if !s.more(0) {
			return append(toks, Token{Kind: KindEOF, Line: line, Col: col})
		}
		kind := s.scanToken()
		toks = append(toks, Token{Kind: kind, Text: input[start:s.pos], Line: line, Col: col})
	}
}

func (s *scanner) skipSpaceAndComments() {
	for s.more(0) {
		switch c := s.peek(0); {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			s.next()
		case c == '-' && s.more(1) && s.peek(1) == '-':
			for s.more(0) && s.peek(0) != '\n' {
				s.next()
			}
		default:
			return
		}
	}
}

// scanToken consumes one token at the current position and returns its kind.
func (s *scanner) scanToken() Kind {
	c := s.peek(0)
	switch {
	case isWordStart(c):
		start := s.pos
		for s.more(0) && isWordByte(s.peek(0)) {
			s.next()
		}
		if reserved[strings.ToUpper(s.src[start:s.pos])] {
			return KindKeyword
		}
		return KindIdent
	case isDigit(c) || c == '-' && s.more(1) && isDigit(s.peek(1)):
		s.next()
		for s.more(0) && isDigit(s.peek(0)) {
			s.next()
		}
		return KindInt
	case c == '\'':
		return s.scanString()
	case c == '<':
		s.next()
		if s.more(0) && (s.peek(0) == '>' || s.peek(0) == '=') {
			s.next()
		}
		return KindSymbol
	case c == '>':
		s.next()
		if s.more(0) && s.peek(0) == '=' {
			s.next()
		}
		return KindSymbol
	case strings.IndexByte("=(),.*;", c) >= 0:
		s.next()
		return KindSymbol
	default:
		s.next()
		return KindIllegal
	}
}

// scanString consumes a quoted string literal, where ” is an escaped quote.
// An unterminated string runs to the end of input and is KindIllegal.
func (s *scanner) scanString() Kind {
	s.next()
	for s.more(0) {
		if s.peek(0) == '\'' {
			s.next()
			if !s.more(0) || s.peek(0) != '\'' {
				return KindString
			}
		}
		s.next()
	}
	return KindIllegal
}
