package cli_test

import (
	"errors"
	"fmt"
	"math"
	"os"
	"regexp"
	"strings"
	"testing"

	"lusql/internal/cli"
	"lusql/internal/dberr"
	"lusql/internal/engine"
	"lusql/internal/value"
)

// --- helpers ---

// format calls cli.Format, turning a panic into a test failure.
func format(t *testing.T, r engine.Result) (s string, err error) {
	t.Helper()
	defer func() {
		if p := recover(); p != nil {
			t.Fatalf("Format panicked: %v", p)
		}
	}()
	return cli.Format(r)
}

// wantFormat requires Format(r) to return exactly want and a nil error.
func wantFormat(t *testing.T, r engine.Result, want string) {
	t.Helper()
	got, err := format(t, r)
	if err != nil {
		t.Fatalf("Format: unexpected error %v", err)
	}
	if got != want {
		t.Fatalf("Format =\n%q\nwant\n%q", got, want)
	}
}

// wantFormatErr requires Format(r) to return a non-nil error without
// panicking, and returns that error.
func wantFormatErr(t *testing.T, r engine.Result) error {
	t.Helper()
	_, err := format(t, r)
	if err == nil {
		t.Fatalf("Format: want an error, got nil")
	}
	return err
}

// rowNum matches "row k" not followed by another digit.
func rowNum(k int) *regexp.Regexp {
	return regexp.MustCompile(fmt.Sprintf(`row %d([^0-9]|$)`, k))
}

var anyRowNum = regexp.MustCompile(`row [0-9]`)

// sel builds a successful SELECT Result with Count = len(rows).
func sel(cols []string, rows ...[]value.Value) engine.Result {
	return engine.Result{Tag: engine.TagSelect, Columns: cols, Rows: rows, Count: len(rows)}
}

func row(vs ...value.Value) []value.Value { return vs }

// execAll runs sql in one Execute call on a New engine.
func execAll(t *testing.T, sql string) []engine.Result {
	t.Helper()
	return engine.New().Execute(sql)
}

// lastOK runs sql and returns its last Result, requiring every Result to
// have a nil Err.
func lastOK(t *testing.T, sql string) engine.Result {
	t.Helper()
	rs := execAll(t, sql)
	if len(rs) == 0 {
		t.Fatalf("no results for %q", sql)
	}
	for i, r := range rs {
		if r.Err != nil {
			t.Fatalf("result %d of %q: unexpected error %v", i, sql, r.Err)
		}
	}
	return rs[len(rs)-1]
}

// batteryLines returns the given 1-based lines of acceptance/battery.sql,
// joined by "\n".
func batteryLines(t *testing.T, lines ...int) string {
	t.Helper()
	data, err := os.ReadFile("../../acceptance/battery.sql")
	if err != nil {
		t.Fatalf("reading battery: %v", err)
	}
	all := strings.Split(string(data), "\n")
	var out []string
	for _, n := range lines {
		out = append(out, all[n-1])
	}
	return strings.Join(out, "\n") + "\n"
}

// batteryFixture is battery section 1 (lines 39–44).
func batteryFixture(t *testing.T) string {
	return batteryLines(t, 39, 40, 41, 42, 43, 44)
}

// --- acceptance line 1: battery line 101 ---

func TestFormatBatteryLine101(t *testing.T) {
	r := lastOK(t, batteryFixture(t)+batteryLines(t, 101))
	if r.Tag != engine.TagSelect {
		t.Fatalf("Tag = %v, want TagSelect", r.Tag)
	}
	wantFormat(t, r, "id   | name | age  | city_id\n"+
		"-----+------+------+--------\n"+
		"1    | Ada  | 30   | 10\n"+
		"2    | Ben  | NULL | 10\n"+
		"3    | Cy   | 40   | 20\n"+
		"1000 | Zoe  | 30   | NULL\n"+
		"(4 rows)\n")
}

// --- acceptance line 2: row counts ---

func TestFormatOneRow(t *testing.T) {
	wantFormat(t, sel([]string{"a"}, row(value.Int(7))), "a\n-\n7\n(1 row)\n")
}

func TestFormatTwoRows(t *testing.T) {
	wantFormat(t, sel([]string{"a"}, row(value.Int(7)), row(value.Int(8))), "a\n-\n7\n8\n(2 rows)\n")
}

func TestFormatZeroRowsDirect(t *testing.T) {
	wantFormat(t, sel([]string{"a"}), "a\n-\n(0 rows)\n")
	wantFormat(t, sel([]string{"abc", "de"}), "abc | de\n----+---\n(0 rows)\n")
}

func TestFormatZeroRowsFromEngine(t *testing.T) {
	r := lastOK(t, "CREATE TABLE t (a INTEGER);\nSELECT a FROM t;")
	wantFormat(t, r, "a\n-\n(0 rows)\n")
}

func TestFormatOneAndTwoRowsFromEngine(t *testing.T) {
	r := lastOK(t, "CREATE TABLE t (a INTEGER);\nINSERT INTO t VALUES (5);\nSELECT a FROM t;")
	wantFormat(t, r, "a\n-\n5\n(1 row)\n")
	r = lastOK(t, "CREATE TABLE t (a INTEGER);\nINSERT INTO t VALUES (5), (6);\nSELECT a FROM t ORDER BY a;")
	wantFormat(t, r, "a\n-\n5\n6\n(2 rows)\n")
}

// N is len(Rows), never Count.
func TestFormatCountLineUsesLenRows(t *testing.T) {
	r := sel([]string{"a"}, row(value.Int(1)), row(value.Int(2)))
	r.Count = 0
	wantFormat(t, r, "a\n-\n1\n2\n(2 rows)\n")
	r = sel([]string{"a"}, row(value.Int(1)))
	r.Count = 5
	wantFormat(t, r, "a\n-\n1\n(1 row)\n")
	r = sel([]string{"a"})
	r.Count = 1
	wantFormat(t, r, "a\n-\n(0 rows)\n")
}

func TestFormatManyRows(t *testing.T) {
	var rows [][]value.Value
	var b strings.Builder
	b.WriteString("n\n--\n")
	for i := 1; i <= 11; i++ {
		rows = append(rows, row(value.Int(int64(i))))
		fmt.Fprintf(&b, "%d\n", i)
	}
	b.WriteString("(11 rows)\n")
	wantFormat(t, sel([]string{"n"}, rows...), b.String())
}

// --- acceptance line 3: widths ---

func TestFormatWidthFromValue(t *testing.T) {
	wantFormat(t, sel([]string{"a", "b"}, row(value.Text("xxxx"), value.Text("y"))),
		"a    | b\n-----+--\nxxxx | y\n(1 row)\n")
}

func TestFormatWidthFromHeader(t *testing.T) {
	wantFormat(t, sel([]string{"name", "n"}, row(value.Text("Al"), value.Int(1))),
		"name | n\n-----+--\nAl   | 1\n(1 row)\n")
}

func TestFormatWidthFromLaterRow(t *testing.T) {
	wantFormat(t, sel([]string{"a", "b"},
		row(value.Int(1), value.Int(1)),
		row(value.Int(22), value.Int(2)),
		row(value.Int(333), value.Int(3))),
		"a   | b\n----+--\n1   | 1\n22  | 2\n333 | 3\n(3 rows)\n")
}

func TestFormatWidthTieHeaderAndValue(t *testing.T) {
	wantFormat(t, sel([]string{"ab", "c"}, row(value.Text("xy"), value.Text("z"))),
		"ab | c\n---+--\nxy | z\n(1 row)\n")
}

func TestFormatLastCellNotPadded(t *testing.T) {
	// The last column's header and values are never padded, though its
	// separator is as wide as the column.
	wantFormat(t, sel([]string{"a", "bbbb"}, row(value.Int(1), value.Text("x"))),
		"a | bbbb\n--+-----\n1 | x\n(1 row)\n")
	wantFormat(t, sel([]string{"a", "b"}, row(value.Int(1), value.Text("long")), row(value.Int(2), value.Text("s"))),
		"a | b\n--+-----\n1 | long\n2 | s\n(2 rows)\n")
	wantFormat(t, sel([]string{"col"}, row(value.Text("x")), row(value.Text("wider"))),
		"col\n-----\nx\nwider\n(2 rows)\n")
}

func TestFormatThreeColumnsMiddlePadded(t *testing.T) {
	wantFormat(t, sel([]string{"a", "b", "c"},
		row(value.Text("x"), value.Text("yyy"), value.Text("z")),
		row(value.Text("xx"), value.Text("y"), value.Text("zzzz"))),
		"a  | b   | c\n---+-----+-----\nx  | yyy | z\nxx | y   | zzzz\n(2 rows)\n")
}

func TestFormatWidthInRunes(t *testing.T) {
	// 'é' counts 1, 'Zürich' 6, '日本' 2.
	wantFormat(t, sel([]string{"c", "d"},
		row(value.Text("é"), value.Int(1)),
		row(value.Text("ab"), value.Int(2))),
		"c  | d\n---+--\né  | 1\nab | 2\n(2 rows)\n")
	wantFormat(t, sel([]string{"city", "d"},
		row(value.Text("Zürich"), value.Int(1)),
		row(value.Text("Split"), value.Int(2))),
		"city   | d\n-------+--\nZürich | 1\nSplit  | 2\n(2 rows)\n")
	wantFormat(t, sel([]string{"w", "d"},
		row(value.Text("日本"), value.Int(1)),
		row(value.Text("abc"), value.Int(2))),
		"w   | d\n----+--\n日本  | 1\nabc | 2\n(2 rows)\n")
	// A multi-byte header counts in runes too.
	wantFormat(t, sel([]string{"ü", "d"}, row(value.Text("x"), value.Int(1))),
		"ü | d\n--+--\nx | 1\n(1 row)\n")
	// An invalid byte counts as one rune (utf8.RuneCountInString).
	wantFormat(t, sel([]string{"a", "d"},
		row(value.Text("\xff\xfe"), value.Int(1)),
		row(value.Text("x"), value.Int(2))),
		"a  | d\n---+--\n\xff\xfe | 1\nx  | 2\n(2 rows)\n")
}

// --- acceptance line 4: values ---

func TestFormatValueKinds(t *testing.T) {
	cases := []struct {
		v    value.Value
		want string
	}{
		{value.Null(), "NULL"},
		{value.Value{Kind: value.KindNull}, "NULL"},
		{value.Bool(true), "true"},
		{value.Bool(false), "false"},
		{value.Int(math.MinInt64), "-9223372036854775808"},
		{value.Int(math.MaxInt64), "9223372036854775807"},
		{value.Int(0), "0"},
		{value.Int(-5), "-5"},
		{value.Text("L'Aquila"), "L'Aquila"},
		{value.Text("a\tb"), "a\tb"},
		{value.Text("a\nb"), "a\nb"},
		{value.Text("NULL"), "NULL"},
	}
	for _, c := range cases {
		// One column: the only cell is the last, so it isn't padded and the
		// separator is the value's rune width.
		w := len([]rune(c.want))
		if w < 1 {
			w = 1
		}
		want := "v\n" + strings.Repeat("-", w) + "\n" + c.want + "\n(1 row)\n"
		wantFormat(t, sel([]string{"v"}, row(c.v)), want)
	}
}

func TestFormatValueWidths(t *testing.T) {
	// Each kind's printed width sets the column width.
	wantFormat(t, sel([]string{"a", "b"},
		row(value.Null(), value.Int(1)),
		row(value.Bool(false), value.Int(2)),
		row(value.Bool(true), value.Int(3)),
		row(value.Int(math.MinInt64), value.Int(4))),
		"a                    | b\n"+
			"---------------------+--\n"+
			"NULL                 | 1\n"+
			"false                | 2\n"+
			"true                 | 3\n"+
			"-9223372036854775808 | 4\n"+
			"(4 rows)\n")
	wantFormat(t, sel([]string{"a", "b"}, row(value.Bool(false), value.Int(1)), row(value.Null(), value.Int(2))),
		"a     | b\n------+--\nfalse | 1\nNULL  | 2\n(2 rows)\n")
}

func TestFormatEmptyAndTrailingSpaceText(t *testing.T) {
	// '' prints as nothing; in the first column it is padded.
	wantFormat(t, sel([]string{"a", "b"}, row(value.Text(""), value.Int(1))),
		"a | b\n--+--\n  | 1\n(1 row)\n")
	// '' as the last cell: the line ends in " | ".
	wantFormat(t, sel([]string{"a", "b"}, row(value.Int(1), value.Text(""))),
		"a | b\n--+--\n1 | \n(1 row)\n")
	// A trailing space is kept and counts toward the width.
	wantFormat(t, sel([]string{"a", "b"}, row(value.Text("ab "), value.Text("end ")), row(value.Text("x"), value.Text("y"))),
		"a   | b\n----+-----\nab  | end \nx   | y\n(2 rows)\n")
}

func TestFormatTabRawInFirstColumn(t *testing.T) {
	// A tab is one rune and printed raw, so alignment may break.
	wantFormat(t, sel([]string{"a", "b"}, row(value.Text("x\ty"), value.Int(1)), row(value.Text("z"), value.Int(2))),
		"a   | b\n----+--\nx\ty | 1\nz   | 2\n(2 rows)\n")
}

func TestFormatTextFromEngine(t *testing.T) {
	r := lastOK(t, "CREATE TABLE t (a TEXT);\nINSERT INTO t VALUES ('L''Aquila');\nSELECT a FROM t;")
	wantFormat(t, r, "a\n--------\nL'Aquila\n(1 row)\n")
	r = lastOK(t, "CREATE TABLE t (a TEXT, b BOOLEAN);\nINSERT INTO t VALUES ('', TRUE);\nSELECT a, b FROM t;")
	wantFormat(t, r, "a | b\n--+-----\n  | true\n(1 row)\n")
	r = lastOK(t, "CREATE TABLE t (a INTEGER);\nINSERT INTO t VALUES (-9223372036854775808);\nSELECT a FROM t;")
	wantFormat(t, r, "a\n--------------------\n-9223372036854775808\n(1 row)\n")
}

// --- acceptance line 5: statement tags ---

func TestFormatTags(t *testing.T) {
	cases := []struct {
		r    engine.Result
		want string
	}{
		{engine.Result{Tag: engine.TagCreateTable}, "CREATE TABLE\n"},
		{engine.Result{Tag: engine.TagDropTable}, "DROP TABLE\n"},
		{engine.Result{Tag: engine.TagAlterTable}, "ALTER TABLE\n"},
		{engine.Result{Tag: engine.TagCreateIndex}, "CREATE INDEX\n"},
		{engine.Result{Tag: engine.TagInsert, Count: 4}, "INSERT 4\n"},
		{engine.Result{Tag: engine.TagInsert, Count: 0}, "INSERT 0\n"},
		{engine.Result{Tag: engine.TagInsert, Count: 1234}, "INSERT 1234\n"},
		{engine.Result{Tag: engine.TagUpdate, Count: 0}, "UPDATE 0\n"},
		{engine.Result{Tag: engine.TagUpdate, Count: 3}, "UPDATE 3\n"},
		{engine.Result{Tag: engine.TagDelete, Count: 1}, "DELETE 1\n"},
		{engine.Result{Tag: engine.TagDelete, Count: 10}, "DELETE 10\n"},
		{engine.Result{Tag: engine.TagExit}, ""},
	}
	for _, c := range cases {
		wantFormat(t, c.r, c.want)
	}
}

func TestFormatTagsFromEngine(t *testing.T) {
	rs := execAll(t, "CREATE TABLE t (a INTEGER);\n"+
		"INSERT INTO t VALUES (1), (2), (3), (4);\n"+
		"ALTER TABLE t ADD COLUMN b TEXT;\n"+
		"UPDATE t SET b = 'x' WHERE a > 100;\n"+
		"UPDATE t SET b = 'y' WHERE a > 2;\n"+
		"DELETE FROM t WHERE a = 1;\n"+
		"DROP TABLE t;\n"+
		"DROP TABLE IF EXISTS t;\n"+
		"DROP TABLE IF EXISTS never_was;\n"+
		".exit;\n")
	want := []string{"CREATE TABLE\n", "INSERT 4\n", "ALTER TABLE\n", "UPDATE 0\n", "UPDATE 2\n",
		"DELETE 1\n", "DROP TABLE\n", "DROP TABLE\n", "DROP TABLE\n", ""}
	if len(rs) != len(want) {
		t.Fatalf("got %d results, want %d", len(rs), len(want))
	}
	for i, r := range rs {
		if r.Err != nil {
			t.Fatalf("result %d: unexpected error %v", i, r.Err)
		}
		wantFormat(t, r, want[i])
	}
}

// --- acceptance line 6: errors ---

func TestFormatErrors(t *testing.T) {
	errs := []struct {
		err  error
		want string
	}{
		{&dberr.ParseError{Line: 3, Col: 1, Msg: `unexpected "SELET"`}, "parse error at 3:1: unexpected \"SELET\"\n"},
		{&dberr.BindError{Msg: `table "nope" does not exist`}, "bind error: table \"nope\" does not exist\n"},
		{&dberr.TypeError{Msg: "cannot compare INTEGER with TEXT"}, "type error: cannot compare INTEGER with TEXT\n"},
		{&dberr.ExecError{Msg: `table "t" already exists`}, "exec error: table \"t\" already exists\n"},
	}
	tags := []engine.Tag{engine.TagNone, engine.TagSelect, engine.TagPlan, engine.TagInsert, engine.TagCreateTable}
	for _, e := range errs {
		for _, tag := range tags {
			wantFormat(t, engine.Result{Tag: tag, Err: e.err}, e.want)
		}
	}
}

// With an Err, nothing else in the Result is printed.
func TestFormatErrorHidesOtherFields(t *testing.T) {
	err := &dberr.BindError{Msg: `column "nope" does not exist`}
	want := "bind error: column \"nope\" does not exist\n"
	wantFormat(t, engine.Result{Tag: engine.TagSelect, Columns: []string{"a"},
		Rows: [][]value.Value{{value.Int(1)}}, Count: 1, Err: err}, want)
	wantFormat(t, engine.Result{Tag: engine.TagPlan, Plan: []string{"Project t.a", "  SeqScan t"}, Err: err}, want)
	wantFormat(t, engine.Result{Tag: engine.TagInsert, Count: 3, Err: err}, want)
	wantFormat(t, engine.Result{Tag: engine.TagUpdate, Count: 2, Err: err}, want)
	wantFormat(t, engine.Result{Tag: engine.TagDelete, Count: 2, Err: err}, want)
	wantFormat(t, engine.Result{Tag: engine.TagCreateIndex, Err: err}, want)
	wantFormat(t, engine.Result{Tag: engine.TagDropTable, Err: err}, want)
	wantFormat(t, engine.Result{Tag: engine.TagAlterTable, Err: err}, want)
}

func TestFormatParseErrorFromEngine(t *testing.T) {
	rs := execAll(t, "CREATE TABLE t (a INTEGER);\nINSERT INTO t VALUES (1);\nSELET a FROM t;\n")
	if len(rs) != 3 {
		t.Fatalf("got %d results, want 3", len(rs))
	}
	var pe *dberr.ParseError
	if !errors.As(rs[2].Err, &pe) {
		t.Fatalf("Err = %v, want a ParseError", rs[2].Err)
	}
	wantFormat(t, rs[2], "parse error at 3:1: unexpected \"SELET\"\n")
}

func TestFormatEngineErrorsOfEachKind(t *testing.T) {
	rs := execAll(t, "CREATE TABLE t (a INTEGER);\n"+
		"CREATE TABLE t (a INTEGER);\n"+
		"SELECT * FROM nope;\n"+
		"SELECT * FROM t WHERE a = 'x';\n"+
		"CREATE INDEX i ON t(a) USING HASH;\n")
	want := []string{
		"CREATE TABLE\n",
		"exec error: table \"t\" already exists\n",
		"bind error: table \"nope\" does not exist\n",
		"type error: cannot compare INTEGER with TEXT\n",
		"exec error: CREATE INDEX is not supported yet\n",
	}
	if len(rs) != len(want) {
		t.Fatalf("got %d results, want %d", len(rs), len(want))
	}
	for i, r := range rs {
		wantFormat(t, r, want[i])
	}
}

// --- acceptance line 7: .plan ---

func TestFormatPlanBatteryLine162(t *testing.T) {
	r := lastOK(t, batteryFixture(t)+batteryLines(t, 162))
	if r.Tag != engine.TagPlan {
		t.Fatalf("Tag = %v, want TagPlan", r.Tag)
	}
	wantFormat(t, r, "Project users.id, users.name, users.age, users.city_id\n"+
		"  Filter users.id = 1000\n"+
		"    SeqScan users\n")
}

func TestFormatPlanDirect(t *testing.T) {
	wantFormat(t, engine.Result{Tag: engine.TagPlan, Plan: []string{"A", "  B", "    C x"}}, "A\n  B\n    C x\n")
	wantFormat(t, engine.Result{Tag: engine.TagPlan, Plan: []string{"Only"}}, "Only\n")
}

// --- acceptance line 8 and the notes: errors from Format itself ---

func TestFormatUnknownTag(t *testing.T) {
	for _, tag := range []engine.Tag{engine.Tag(99), engine.TagExit + 1, engine.Tag(-1)} {
		err := wantFormatErr(t, engine.Result{Tag: tag})
		// Not tied to a row: no row number.
		if anyRowNum.MatchString(err.Error()) {
			t.Fatalf("Tag %d: error %q names a row", tag, err)
		}
		err = wantFormatErr(t, engine.Result{Tag: tag, Columns: []string{"a"},
			Rows: [][]value.Value{{value.Int(1)}}, Count: 1})
		if anyRowNum.MatchString(err.Error()) {
			t.Fatalf("Tag %d with rows: error %q names a row", tag, err)
		}
	}
}

func TestFormatUnknownKind(t *testing.T) {
	bad := []value.Kind{value.Kind(99), value.KindBool + 1, value.Kind(-1)}
	for _, k := range bad {
		v := value.Value{Kind: k, I: 1, S: "x", B: true}
		good := value.Int(1)
		cases := []struct {
			rows [][]value.Value
			k    int
		}{
			{[][]value.Value{{v, good}}, 1},
			{[][]value.Value{{good, v}}, 1},
			{[][]value.Value{{good, good}, {good, v}}, 2},
			{[][]value.Value{{good, good}, {v, good}, {good, good}}, 2},
			{[][]value.Value{{good, good}, {good, good}, {good, good}, {good, v}}, 4},
		}
		for _, c := range cases {
			err := wantFormatErr(t, sel([]string{"a", "b"}, c.rows...))
			if !rowNum(c.k).MatchString(err.Error()) {
				t.Fatalf("Kind %d in row %d: error %q does not contain %q", k, c.k, err, fmt.Sprintf("row %d", c.k))
			}
		}
	}
}

func TestFormatRowWidthMismatch(t *testing.T) {
	g := value.Int(1)
	cases := []struct {
		rows [][]value.Value
		k    int
	}{
		{[][]value.Value{{g}}, 1},
		{[][]value.Value{{g, g, g}}, 1},
		{[][]value.Value{{}}, 1},
		{[][]value.Value{{g, g}, {g}}, 2},
		{[][]value.Value{{g, g}, {g, g, g}}, 2},
		{[][]value.Value{{g, g}, {g, g}, {}}, 3},
		{[][]value.Value{{g, g}, {g, g}, {g, g}, {g}, {g, g}}, 4},
	}
	for _, c := range cases {
		err := wantFormatErr(t, sel([]string{"a", "b"}, c.rows...))
		if !rowNum(c.k).MatchString(err.Error()) {
			t.Fatalf("rows %v: error %q does not contain %q", c.rows, err, fmt.Sprintf("row %d", c.k))
		}
	}
	// A wide value in a later row must not hide a short row before it.
	err := wantFormatErr(t, sel([]string{"a"}, row(g), row(g, g), row(value.Text("long text"))))
	if !rowNum(2).MatchString(err.Error()) {
		t.Fatalf("error %q does not contain %q", err, "row 2")
	}
}
