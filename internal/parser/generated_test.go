package parser_test

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"lusql/internal/ast"
	"lusql/internal/dberr"
	"lusql/internal/parser"
	"lusql/internal/tokenizer"
	"lusql/internal/value"
)

// ---- Acceptance 10: statements generated from GRAMMAR §2 ----
//
// sgen builds one statement as a list of tokens together with the AST it
// should parse to. Tokens are joined with random separators (spaces, tabs,
// newlines, CRLF, `--` comments), never inside a literal and never between
// `.` and its meta-command word. A separator may be empty only next to a
// symbol, where no whitespace is needed (GRAMMAR §1).

// sgenIdents are non-reserved names; the generator writes them in random
// letter case and expects them folded to lowercase.
var sgenIdents = []string{
	"users", "t", "a", "b", "id", "name", "age", "city_id", "orders", "total",
	"u", "o", "x1", "_tmp", "_", "plan", "exit", "foo", "count", "start", "e",
	"int", "double", "transaction", "selected", "order_id", "isnull", "andy",
	"fromage", "nulls", "z9_",
}

// sgenTypes are non-reserved identifiers used as type names.
var sgenTypeIdents = []string{"foo", "int", "double", "real", "date", "varchar2", "integers", "texts"}

type sgenTok struct {
	text string
	sym  bool // a symbol: the separator next to it may be empty
}

type sgen struct {
	r    *rand.Rand
	toks []sgenTok
	seen map[string]int // features generated, for the coverage check
	// plain turns off random case and optional parentheses, so the
	// renderer itself can be checked against hand-written text.
	plain bool
}

func (g *sgen) note(feature string) {
	if g.seen != nil {
		g.seen[feature]++
	}
}

func randCase(r *rand.Rand, w string) string {
	b := []byte(w)
	for i, c := range b {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' {
			if r.IntN(2) == 0 {
				b[i] = c | 0x20
			} else {
				b[i] = c &^ 0x20
			}
		}
	}
	return string(b)
}

// word emits a keyword or identifier in random case.
func (g *sgen) word(w string) {
	if g.plain {
		g.toks = append(g.toks, sgenTok{text: strings.ToUpper(w)})
		return
	}
	g.toks = append(g.toks, sgenTok{text: randCase(g.r, w)})
}

// lit emits a literal exactly as given.
func (g *sgen) lit(text string) { g.toks = append(g.toks, sgenTok{text: text}) }

func (g *sgen) sym(s string) { g.toks = append(g.toks, sgenTok{text: s, sym: true}) }

func (g *sgen) ident() string {
	name := sgenIdents[g.r.IntN(len(sgenIdents))]
	g.word(name)
	return name
}

func (g *sgen) intValue() int64 {
	switch g.r.IntN(8) {
	case 0:
		g.note("maxint")
		return math.MaxInt64
	case 1:
		g.note("minint")
		return math.MinInt64
	case 2:
		return 0
	case 3:
		return -1
	case 4:
		return g.r.Int64()
	case 5:
		return -g.r.Int64()
	default:
		return int64(g.r.IntN(2001) - 1000)
	}
}

var sgenStringPieces = []string{"a", "Z", " ", ";", "--", "'", "''", ".exit;", `\`, "\n", "é", "x y", "-- c\n", "SELECT * FROM t;"}

func (g *sgen) stringValue() string {
	var b strings.Builder
	for n := g.r.IntN(5); n > 0; n-- {
		p := sgenStringPieces[g.r.IntN(len(sgenStringPieces))]
		switch p {
		case "'", "''":
			g.note("quote-in-string")
		case ";":
			g.note("semicolon-in-string")
		case "--", "-- c\n":
			g.note("comment-in-string")
		}
		b.WriteString(p)
	}
	return b.String()
}

// newValue picks a literal value of a random kind.
func (g *sgen) newValue() value.Value {
	switch g.r.IntN(5) {
	case 0, 1:
		return value.Int(g.intValue())
	case 2:
		return value.Text(g.stringValue())
	case 3:
		return value.Bool(g.r.IntN(2) == 0)
	default:
		return value.Null()
	}
}

// emitValue writes v as a GRAMMAR §1 literal.
func (g *sgen) emitValue(v value.Value) {
	switch v.Kind {
	case value.KindInt:
		g.lit(strconv.FormatInt(v.I, 10))
		g.note("int")
	case value.KindText:
		g.lit("'" + strings.ReplaceAll(v.S, "'", "''") + "'")
		g.note("text")
	case value.KindBool:
		if v.B {
			g.word("TRUE")
		} else {
			g.word("FALSE")
		}
		g.note("bool")
	case value.KindNull:
		g.word("NULL")
		g.note("null")
	default:
		panic(fmt.Sprintf("emitValue: kind %v", v.Kind))
	}
}

func (g *sgen) literal() value.Value {
	v := g.newValue()
	g.emitValue(v)
	return v
}

// typ emits a GRAMMAR §2 type and returns the ColumnDef.Type it gives.
func (g *sgen) typ() string {
	kws := []string{"INTEGER", "BIGINT", "TEXT", "VARCHAR", "BOOLEAN"}
	if g.r.IntN(4) == 0 {
		name := sgenTypeIdents[g.r.IntN(len(sgenTypeIdents))]
		g.word(name)
		g.note("type-ident")
		return name
	}
	kw := kws[g.r.IntN(len(kws))]
	g.word(kw)
	g.note("type-" + kw)
	if kw == "VARCHAR" && g.r.IntN(2) == 0 {
		lengths := []string{"0", "1", "255", "65535", "9223372036854775807"}
		g.sym("(")
		g.lit(lengths[g.r.IntN(len(lengths))])
		g.sym(")")
		g.note("varchar-n")
	}
	return strings.ToLower(kw)
}

func (g *sgen) columnDef() ast.ColumnDef {
	name := g.ident()
	return ast.ColumnDef{Name: name, Type: g.typ()}
}

// newColumnRef picks a column, qualified half the time.
func (g *sgen) newColumnRef() ast.ColumnRef {
	c := ast.ColumnRef{Column: sgenIdents[g.r.IntN(len(sgenIdents))]}
	if g.r.IntN(2) == 0 {
		c.Table = sgenIdents[g.r.IntN(len(sgenIdents))]
	}
	return c
}

func (g *sgen) emitColumnRef(c ast.ColumnRef) {
	if c.Table != "" {
		g.word(c.Table)
		g.sym(".")
	}
	g.word(c.Column)
}

func (g *sgen) columnRef() ast.ColumnRef {
	c := g.newColumnRef()
	g.emitColumnRef(c)
	return c
}

// newExpr builds a random WHERE/ON expression tree of depth at most depth.
func (g *sgen) newExpr(depth int) ast.Expr {
	if depth == 0 || g.r.IntN(4) == 0 {
		if g.r.IntN(2) == 0 {
			return g.newColumnRef()
		}
		return ast.Literal{Value: g.newValue()}
	}
	switch g.r.IntN(5) {
	case 0:
		ops := []ast.CmpOp{ast.OpEq, ast.OpNe, ast.OpLt, ast.OpLe, ast.OpGt, ast.OpGe}
		return ast.Compare{Op: ops[g.r.IntN(len(ops))], Left: g.newExpr(depth - 1), Right: g.newExpr(depth - 1)}
	case 1:
		return ast.IsNull{Expr: g.newExpr(depth - 1), Not: g.r.IntN(2) == 0}
	case 2:
		return ast.Between{Expr: g.newExpr(depth - 1), Low: g.newExpr(depth - 1), High: g.newExpr(depth - 1)}
	case 3:
		return ast.And{Left: g.newExpr(depth - 1), Right: g.newExpr(depth - 1)}
	default:
		return ast.Or{Left: g.newExpr(depth - 1), Right: g.newExpr(depth - 1)}
	}
}

// exprPrec is the GRAMMAR §2 precedence level: OR 1, AND 2, predicates 3,
// operands 4.
func exprPrec(e ast.Expr) int {
	switch e.(type) {
	case ast.Or:
		return 1
	case ast.And:
		return 2
	case ast.Compare, ast.IsNull, ast.Between:
		return 3
	default:
		return 4
	}
}

var sgenOps = map[ast.CmpOp]string{
	ast.OpEq: "=", ast.OpNe: "<>", ast.OpLt: "<", ast.OpLe: "<=", ast.OpGt: ">", ast.OpGe: ">=",
}

// emitExpr writes e, parenthesised when its precedence is below minPrec
// and, at random, otherwise too. AND and OR are left-associative, so their
// right operand needs one level more; a predicate's operands must be
// operands (column, literal or parenthesised expression).
func (g *sgen) emitExpr(e ast.Expr, minPrec int) {
	paren := exprPrec(e) < minPrec || !g.plain && g.r.IntN(6) == 0
	if paren {
		g.sym("(")
		g.note("parens")
	}
	switch e := e.(type) {
	case ast.ColumnRef:
		g.emitColumnRef(e)
	case ast.Literal:
		g.emitValue(e.Value)
	case ast.Compare:
		g.emitExpr(e.Left, 4)
		g.sym(sgenOps[e.Op])
		g.emitExpr(e.Right, 4)
		g.note("compare")
	case ast.IsNull:
		g.emitExpr(e.Expr, 4)
		g.word("IS")
		if e.Not {
			g.word("NOT")
		}
		g.word("NULL")
		g.note("isnull")
	case ast.Between:
		g.emitExpr(e.Expr, 4)
		g.word("BETWEEN")
		g.emitExpr(e.Low, 4)
		g.word("AND")
		g.emitExpr(e.High, 4)
		g.note("between")
	case ast.And:
		g.emitExpr(e.Left, 2)
		g.word("AND")
		g.emitExpr(e.Right, 3)
		g.note("and")
	case ast.Or:
		g.emitExpr(e.Left, 1)
		g.word("OR")
		g.emitExpr(e.Right, 2)
		g.note("or")
	default:
		panic(fmt.Sprintf("emitExpr: unhandled node %T", e))
	}
	if paren {
		g.sym(")")
	}
}

func (g *sgen) expr() ast.Expr {
	e := g.newExpr(3)
	g.emitExpr(e, 1)
	return e
}

func (g *sgen) optWhere() ast.Expr {
	if g.r.IntN(2) == 0 {
		return nil
	}
	g.word("WHERE")
	return g.expr()
}

func (g *sgen) tableRef() ast.TableRef {
	ref := ast.TableRef{Name: g.ident()}
	if g.r.IntN(2) == 0 {
		ref.Alias = g.ident()
	}
	return ref
}

func (g *sgen) selectStmt() ast.Select {
	var s ast.Select
	g.word("SELECT")
	if g.r.IntN(3) == 0 {
		g.sym("*")
		s.Star = true
	} else {
		for i := g.r.IntN(3); i >= 0; i-- {
			s.Columns = append(s.Columns, g.columnRef())
			if i > 0 {
				g.sym(",")
			}
		}
	}
	g.word("FROM")
	s.From = g.tableRef()
	for i := g.r.IntN(3); i > 0; i-- {
		g.word("JOIN")
		tr := g.tableRef()
		g.word("ON")
		s.Joins = append(s.Joins, ast.Join{Table: tr, On: g.expr()})
	}
	s.Where = g.optWhere()
	if g.r.IntN(2) == 0 {
		g.word("ORDER")
		g.word("BY")
		for i := g.r.IntN(3); i >= 0; i-- {
			item := ast.OrderItem{Column: g.columnRef()}
			switch g.r.IntN(3) {
			case 0:
				g.word("ASC")
			case 1:
				g.word("DESC")
				item.Desc = true
			}
			s.OrderBy = append(s.OrderBy, item)
			if i > 0 {
				g.sym(",")
			}
		}
	}
	g.sym(";")
	return s
}

// statement emits one random statement form, `;` included, and returns
// the AST it should parse to.
func (g *sgen) statement() ast.Statement {
	switch g.r.IntN(10) {
	case 0:
		g.word("CREATE")
		g.word("TABLE")
		s := ast.CreateTable{Name: g.ident()}
		g.sym("(")
		for i := g.r.IntN(4); i >= 0; i-- {
			s.Columns = append(s.Columns, g.columnDef())
			if i > 0 {
				g.sym(",")
			}
		}
		g.sym(")")
		g.sym(";")
		return s
	case 1:
		g.word("DROP")
		g.word("TABLE")
		var s ast.DropTable
		if g.r.IntN(2) == 0 {
			g.word("IF")
			g.word("EXISTS")
			s.IfExists = true
		}
		s.Name = g.ident()
		g.sym(";")
		return s
	case 2:
		g.word("ALTER")
		g.word("TABLE")
		s := ast.AddColumn{Table: g.ident()}
		g.word("ADD")
		g.word("COLUMN")
		s.Column = g.columnDef()
		g.sym(";")
		return s
	case 3:
		g.word("CREATE")
		g.word("INDEX")
		s := ast.CreateIndex{Name: g.ident()}
		g.word("ON")
		s.Table = g.ident()
		g.sym("(")
		s.Column = g.ident()
		g.sym(")")
		g.word("USING")
		if g.r.IntN(2) == 0 {
			g.word("HASH")
			s.Method = ast.IndexHash
		} else {
			g.word("BTREE")
			s.Method = ast.IndexBTree
		}
		g.sym(";")
		return s
	case 4:
		g.word("INSERT")
		g.word("INTO")
		s := ast.Insert{Table: g.ident()}
		if g.r.IntN(2) == 0 {
			g.sym("(")
			for i := g.r.IntN(3); i >= 0; i-- {
				s.Columns = append(s.Columns, g.ident())
				if i > 0 {
					g.sym(",")
				}
			}
			g.sym(")")
		}
		g.word("VALUES")
		for i := g.r.IntN(3); i >= 0; i-- {
			g.sym("(")
			var row []value.Value
			for j := g.r.IntN(4); j >= 0; j-- {
				row = append(row, g.literal())
				if j > 0 {
					g.sym(",")
				}
			}
			g.sym(")")
			s.Rows = append(s.Rows, row)
			if i > 0 {
				g.sym(",")
			}
		}
		g.sym(";")
		return s
	case 5:
		g.word("UPDATE")
		s := ast.Update{Table: g.ident()}
		g.word("SET")
		for i := g.r.IntN(3); i >= 0; i-- {
			c := g.ident()
			g.sym("=")
			s.Set = append(s.Set, ast.Assignment{Column: c, Value: g.literal()})
			if i > 0 {
				g.sym(",")
			}
		}
		s.Where = g.optWhere()
		g.sym(";")
		return s
	case 6:
		g.word("DELETE")
		g.word("FROM")
		s := ast.Delete{Table: g.ident()}
		s.Where = g.optWhere()
		g.sym(";")
		return s
	case 7:
		return g.selectStmt()
	case 8:
		// No separator between the dot and the word: one token here.
		g.toks = append(g.toks, sgenTok{text: "." + randCase(g.r, "plan")})
		return ast.Plan{Select: g.selectStmt()}
	default:
		g.toks = append(g.toks, sgenTok{text: "." + randCase(g.r, "exit")})
		g.sym(";")
		return ast.Exit{}
	}
}

// sgenSep is a random separator; it is non-empty unless mayBeEmpty.
func sgenSep(r *rand.Rand, mayBeEmpty bool) string {
	switch r.IntN(12) {
	case 0, 1, 2:
		if mayBeEmpty {
			return ""
		}
		return " "
	case 3, 4, 5:
		return " "
	case 6:
		return "\t"
	case 7:
		return "\n"
	case 8:
		return "\r\n  "
	case 9:
		return " \t \n\n "
	case 10:
		return " -- c ; .exit; 'x\n"
	default:
		return "\n\t--SELECT * FROM t;\n"
	}
}

func (g *sgen) render() string {
	var b strings.Builder
	for i, tk := range g.toks {
		if i > 0 {
			b.WriteString(sgenSep(g.r, g.toks[i-1].sym || tk.sym))
		}
		b.WriteString(tk.text)
	}
	return b.String()
}

func TestGeneratedStatementsParse(t *testing.T) {
	r := rand.New(rand.NewPCG(28, 2026))
	seen := map[string]int{}
	var srcs []string
	var wants []ast.Statement
	failures := 0
	for n := 0; n < 2000; n++ {
		g := &sgen{r: r, seen: seen}
		want := g.statement()
		src := sgenSep(r, true) + g.render() + sgenSep(r, true)
		seen[stmtKind(want)]++
		srcs = append(srcs, src)
		wants = append(wants, want)
		got := parser.ParseScript(src)
		if len(got) != 1 || got[0].Err != nil || !stmtEqual(got[0].Stmt, want) {
			failures++
			if failures <= 10 {
				var b strings.Builder
				for _, res := range got {
					b.WriteString("\n  " + describe(res))
				}
				t.Errorf("ParseScript(%q):\n want %T %#v\n  got %d results:%s", src, want, want, len(got), b.String())
			}
		}
	}
	if failures > 10 {
		t.Errorf("... %d failing statements in total", failures)
	}

	var b strings.Builder
	for _, s := range srcs {
		b.WriteString(s)
		b.WriteString(sgenSep(r, true))
	}
	script := b.String()
	got := parser.ParseScript(script)
	if len(got) != len(wants) {
		t.Fatalf("joined script: %d results, want %d", len(got), len(wants))
	}
	failures = 0
	for i, w := range wants {
		if got[i].Err != nil || !stmtEqual(got[i].Stmt, w) {
			failures++
			if failures <= 10 {
				t.Errorf("joined script [%d] (source %q):\n want %T %#v\n  got %s", i, srcs[i], w, w, describe(got[i]))
			}
		}
	}

	// The generator must cover what the step lists, or the test is weak.
	for _, f := range []string{
		"ast.CreateTable", "ast.DropTable", "ast.AddColumn", "ast.CreateIndex", "ast.Insert",
		"ast.Update", "ast.Delete", "ast.Select", "ast.Plan", "ast.Exit",
		"maxint", "minint", "int", "text", "bool", "null",
		"quote-in-string", "semicolon-in-string", "comment-in-string",
		"type-INTEGER", "type-BIGINT", "type-TEXT", "type-VARCHAR", "type-BOOLEAN", "varchar-n", "type-ident",
		"compare", "isnull", "between", "and", "or", "parens",
	} {
		if seen[f] < 20 {
			t.Errorf("generator too weak: %q generated %d times", f, seen[f])
		}
	}
}

// TestGeneratorAgreesWithExamples checks the generator's renderer against
// hand-written text, so that a renderer bug cannot hide a parser bug.
func TestGeneratorAgreesWithExamples(t *testing.T) {
	cases := []struct {
		e    ast.Expr
		want string
	}{
		{or(eq(col("a"), ilit(1)), and(eq(col("a"), ilit(2)), eq(col("b"), ilit(3)))), "A = 1 OR A = 2 AND B = 3"},
		{and(or(col("a"), col("b")), col("c")), "( A OR B ) AND C"},
		{or(col("a"), or(col("b"), col("c"))), "A OR ( B OR C )"},
		{or(or(col("a"), col("b")), col("c")), "A OR B OR C"},
		{and(col("a"), and(col("b"), col("c"))), "A AND ( B AND C )"},
		{eq(eq(col("a"), col("b")), col("c")), "( A = B ) = C"},
		{between(col("a"), and(col("b"), col("c")), ilit(-5)), "A BETWEEN ( B AND C ) AND -5"},
		{isNull(or(col("a"), nlit())), "( A OR NULL ) IS NULL"},
		{notNull(qcol("t", "a")), "T . A IS NOT NULL"},
		{cmp(ast.OpLe, tlit("it's"), blit(false)), "'it''s' <= FALSE"},
	}
	for _, c := range cases {
		g := &sgen{r: rand.New(rand.NewPCG(1, 2)), plain: true}
		g.emitExpr(c.e, 1)
		var parts []string
		for _, tk := range g.toks {
			parts = append(parts, tk.text)
		}
		if got := strings.Join(parts, " "); got != c.want {
			t.Errorf("renderer wrote %#v as %q, want %q", c.e, got, c.want)
		}
		got, err := parser.ParseExpr(c.want)
		if err != nil || !looseEqual(reflect.ValueOf(&got).Elem(), reflect.ValueOf(&c.e).Elem()) {
			t.Errorf("ParseExpr(%q) = %#v, %v; want %#v", c.want, got, err, c.e)
		}
	}
}

// ---- Acceptance 11: random scripts never break the invariants ----

var fuzzPieces = []string{
	// GRAMMAR §2 words
	"CREATE", "TABLE", "INDEX", "DROP", "IF", "EXISTS", "ALTER", "ADD", "COLUMN", "ON", "USING",
	"HASH", "BTREE", "INSERT", "INTO", "VALUES", "UPDATE", "SET", "WHERE", "DELETE", "FROM",
	"SELECT", "JOIN", "ORDER", "BY", "ASC", "DESC", "AND", "OR", "IS", "NOT", "NULL", "BETWEEN",
	"TRUE", "FALSE", "INTEGER", "BIGINT", "TEXT", "VARCHAR", "BOOLEAN", "select", "Varchar",
	// identifiers
	"a", "t", "u", "users", "Users", "plan", "exit", "foo", "x1", "_",
	// symbols
	"=", "<>", "<", "<=", ">", ">=", "(", ")", ",", ".", "*", ";", ";", ";", ";",
	// literals
	"5", "-5", "0", "9223372036854775807", "-9223372036854775808", "9223372036854775808",
	"'a'", "'x;y'", "''", "'it''s'", "'--'", "'.exit;'",
	// meta-commands
	".plan", ".exit", ". plan", ".PLAN", ".Exit", ".exit;", ".plan SELECT * FROM t", ".foo", ".", "..", ".\nexit",
	// §5 words
	"INNER", "LEFT", "AS", "LIKE", "IN", "DISTINCT", "LIMIT", "OFFSET", "GROUP", "HAVING",
	"BEGIN", "COMMIT", "ROLLBACK", "PRIMARY", "KEY", "UNIQUE", "DEFAULT", "CHECK", "count",
	"!=", "+", "-", "/", "/*", "*/", "\\", "E'x'",
	// quotes, comments, whitespace
	"'", "'", "\"", "--", "-- ;", "-- .exit;", "\n", "\n", "\r\n", "\t", " ",
	// illegal characters
	"!", "@", "é", "😀", "\x00", "\xff",
}

func fuzzScript(r *rand.Rand) string {
	var b strings.Builder
	for n := r.IntN(20); n > 0; n-- {
		switch k := r.IntN(12); {
		case k < 2:
			// A well-formed statement.
			g := &sgen{r: r}
			g.statement()
			b.WriteString(g.render())
		case k < 4:
			// A well-formed statement, cut short or with a piece spliced in.
			g := &sgen{r: r}
			g.statement()
			s := g.render()
			cut := r.IntN(len(s) + 1)
			if r.IntN(2) == 0 {
				b.WriteString(s[:cut])
			} else {
				b.WriteString(s[:cut] + " " + fuzzPieces[r.IntN(len(fuzzPieces))] + " " + s[cut:])
			}
		case k < 5:
			b.WriteByte(byte(r.IntN(256)))
		default:
			b.WriteString(fuzzPieces[r.IntN(len(fuzzPieces))])
		}
		if r.IntN(10) < 6 {
			b.WriteByte(' ')
		}
	}
	return b.String()
}

// checkFuzzScript runs ParseScript on src and describes every broken
// invariant ("" if none). It also counts Plan and Exit results and errors.
func checkFuzzScript(src string, stats map[string]int) string {
	var b strings.Builder
	report := func(format string, args ...any) { fmt.Fprintf(&b, "\n  "+format, args...) }
	var results []parser.Result
	func() {
		defer func() {
			if p := recover(); p != nil {
				report("panic: %v", p)
			}
		}()
		results = parser.ParseScript(src)
	}()
	if b.Len() > 0 {
		return b.String()
	}
	segs := segments(tokenizer.Tokenize(src))
	if len(results) != len(segs) {
		report("got %d results, count rule says %d", len(results), len(segs))
		return b.String()
	}
	for i, res := range results {
		if (res.Stmt == nil) == (res.Err == nil) {
			report("[%d]: want exactly one of Stmt and Err non-nil, got %s", i, describe(res))
			continue
		}
		if res.Stmt != nil {
			stats[stmtKind(res.Stmt)]++
			continue
		}
		stats["error"]++
		var pe *dberr.ParseError
		if !errors.As(res.Err, &pe) {
			report("[%d]: Err is %T (%v), want *dberr.ParseError", i, res.Err, res.Err)
			continue
		}
		at := false
		for _, tk := range segs[i] {
			if tk.Kind != tokenizer.KindEOF && tk.Line == pe.Line && tk.Col == pe.Col {
				at = true
				break
			}
		}
		if !at {
			report("[%d]: ParseError at %d:%d (%q) is not at a token of its statement", i, pe.Line, pe.Col, pe.Msg)
		}
		if segs[i][0].Kind == tokenizer.KindSymbol && segs[i][0].Text == "." {
			stats["meta-error"]++
		}
	}
	return b.String()
}

func TestRandomScriptsWithMetaCommands(t *testing.T) {
	r := rand.New(rand.NewPCG(28, 7))
	stats := map[string]int{}
	failures := 0
	for n := 0; n < 10000; n++ {
		src := fuzzScript(r)
		if p := checkFuzzScript(src, stats); p != "" {
			failures++
			if failures <= 10 {
				t.Errorf("ParseScript(%q):%s", src, p)
			}
		}
	}
	if failures > 10 {
		t.Errorf("... %d failing inputs in total", failures)
	}
	for _, k := range []string{"ast.Plan", "ast.Exit", "ast.Select", "ast.Insert", "error", "meta-error"} {
		if stats[k] < 200 {
			t.Errorf("generator too weak: %d results of kind %s", stats[k], k)
		}
	}
}
