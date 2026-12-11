package sqltools_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"lusql/internal/engine"
	"lusql/internal/parser"
	"lusql/internal/sqltools"
)

// oneRowT is a table t with one row of every kind, so `SELECT * FROM t`
// has a defined result without ORDER BY; m has several rows for ORDER BY.
const oneRowT = `
CREATE TABLE t (a INTEGER, s TEXT, b BOOLEAN, n INTEGER);
INSERT INTO t VALUES (7, 'seven', TRUE, NULL);
CREATE INDEX t_a ON t (a) USING BTREE;
CREATE TABLE m (id INTEGER);
INSERT INTO m VALUES (3), (1), (2);
`

// sameSC checks that a and b both have isError and structuredContent equal
// as decoded JSON.
func sameSC(t *testing.T, label string, got, want reply) {
	t.Helper()
	if got.IsError != want.IsError || !reflect.DeepEqual(decode(t, got.SC), decode(t, want.SC)) {
		t.Errorf("%s:\n got isError=%v %s\nwant isError=%v %s", label,
			got.IsError, short(string(got.SC)), want.IsError, short(string(want.SC)))
	}
}

// wantClassMsg checks that r failed with the given class and message.
func wantClassMsg(t *testing.T, label string, r reply, class, msg string) {
	t.Helper()
	wantClass(t, label, r, class)
	var body struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(r.SC, &body); err != nil {
		t.Errorf("%s: decode error body: %v", label, err)
		return
	}
	if body.Error.Message != msg {
		t.Errorf("%s: message %q, want %q", label, body.Error.Message, msg)
	}
}

// Acceptance 1: one SELECT or `.plan` without its `;` gives what the same
// text with `;` gives, including after a trailing `--` comment.
func TestQueryWithoutSemicolon(t *testing.T) {
	o := newMemOpener(t, oneRowT)
	s := serve(t, sqltools.Tools(o.open, defaultLimits), 0)

	// The reference rows, to show the comparisons below are of successes.
	ref := s.call("query", argsJSON("sql", "SELECT * FROM t;"))
	wantJSON(t, "reference", ref, `{"kind":"rows","columns":["a","s","b","n"],
		"rows":[[7,"seven",true,null]],"row_count":1,"truncated":false}`)

	for _, q := range []string{
		"SELECT * FROM t",
		"SELECT * FROM t -- note",
		"  SELECT * FROM t  \n",
		"SELECT * FROM t\n",
		"SELECT * FROM t -- note\n",
		"\n\tSELECT a, s\nFROM t\nWHERE a = 7",
		"SELECT id FROM m ORDER BY id",
		"SELECT id FROM m ORDER BY id DESC -- newest first",
		".plan SELECT * FROM t",
		".plan SELECT * FROM t WHERE a = 7",
		".plan SELECT * FROM t -- note",
	} {
		got := s.call("query", argsJSON("sql", q))
		want := s.call("query", argsJSON("sql", q+";"))
		if got.IsError {
			t.Errorf("query %q: isError: %s", q, short(string(got.SC)))
			continue
		}
		sameSC(t, fmt.Sprintf("query %q vs with ;", q), got, want)
	}

	// The comparisons are against real results.
	wantJSON(t, "no ; ordered", s.call("query", argsJSON("sql", "SELECT id FROM m ORDER BY id DESC")),
		`{"kind":"rows","columns":["id"],"rows":[[3],[2],[1]],"row_count":3,"truncated":false}`)
	sameSC(t, "no ; vs reference", s.call("query", argsJSON("sql", "SELECT * FROM t")), ref)
	sameSC(t, "comment no ; vs reference", s.call("query", argsJSON("sql", "SELECT * FROM t -- note")), ref)
	m := wantOK(t, ".plan no ;", s.call("query", argsJSON("sql", ".plan SELECT * FROM t WHERE a = 7")))
	if m["kind"] != "plan" {
		t.Errorf(".plan no ;: kind %v, want plan", m["kind"])
	}
	if p, ok := m["plan"].([]any); !ok || len(p) == 0 {
		t.Errorf(".plan no ;: plan %v, want a non-empty array", m["plan"])
	}

	// A SELECT without `;` still reports the engine's errors by class.
	wantClass(t, "missing table no ;", s.call("query", argsJSON("sql", "SELECT * FROM nope")), "bind")
	wantClass(t, "type error no ;", s.call("query", argsJSON("sql", "SELECT * FROM t WHERE s = 1")), "type")
	wantAllClosed(t, o)
}

// Acceptance 2: with `;` (and a trailing comment after it) nothing changes.
func TestQueryWithSemicolonUnchanged(t *testing.T) {
	o := newMemOpener(t, oneRowT)
	s := serve(t, sqltools.Tools(o.open, defaultLimits), 0)
	want := `{"kind":"rows","columns":["a","s","b","n"],
		"rows":[[7,"seven",true,null]],"row_count":1,"truncated":false}`
	for _, q := range []string{"SELECT * FROM t;", "SELECT * FROM t; -- note", "SELECT * FROM t; -- note\n", "  SELECT * FROM t ;  \n"} {
		wantJSON(t, fmt.Sprintf("query %q", q), s.call("query", argsJSON("sql", q)), want)
	}
	wantJSON(t, "ordered with ;", s.call("query", argsJSON("sql", "SELECT id FROM m ORDER BY id; -- note")),
		`{"kind":"rows","columns":["id"],"rows":[[1],[2],[3]],"row_count":3,"truncated":false}`)
	if o.count() != 5 {
		t.Errorf("open called %d times for 5 queries", o.count())
	}
	wantAllClosed(t, o)
}

// Acceptance 3: a write without `;` is still not_allowed, before open, and
// nothing changes on a writable engine.New.
func TestWriteWithoutSemicolonNotAllowed(t *testing.T) {
	shared := engine.New()
	mustRun(t, shared, `
CREATE TABLE t (a INTEGER);
INSERT INTO t VALUES (5), (6);`)
	o := &opener{t: t, fn: func() (*engine.Engine, error) { return shared, nil }}
	s := serve(t, sqltools.Tools(o.open, defaultLimits), 0)
	for _, q := range []string{
		"DROP TABLE t",
		"INSERT INTO t VALUES (1)",
		"CREATE INDEX i ON t (a) USING BTREE",
		"UPDATE t SET a = 1",
		"DELETE FROM t",
		"DROP TABLE t -- note",
		"INSERT INTO t VALUES (1)\n",
		"CREATE TABLE u (a INTEGER)",
	} {
		wantClass(t, fmt.Sprintf("query %q", q), s.call("query", argsJSON("sql", q)), "not_allowed")
	}
	if n := o.count(); n != 0 {
		t.Fatalf("open called %d times; the statement check must refuse writes first", n)
	}
	res := shared.Execute("SELECT a FROM t ORDER BY a;")
	if len(res) != 1 || res[0].Err != nil {
		t.Fatalf("select after: %+v", res)
	}
	var got []int64
	for _, row := range res[0].Rows {
		got = append(got, row[0].I)
	}
	if !reflect.DeepEqual(got, []int64{5, 6}) {
		t.Errorf("table t rows %v, want [5 6]", got)
	}
	tabs, err := shared.Tables()
	if err != nil || len(tabs) != 1 {
		t.Errorf("tables changed: %v %v", tabs, err)
	}
	ixs, err := shared.Indexes("t")
	if err != nil || len(ixs) != 0 {
		t.Errorf("indexes changed: %v %v", ixs, err)
	}
}

// Acceptance 4: several statements, or none, are not_allowed before open,
// with or without a final `;`.
func TestSeveralOrNoStatementsNotAllowed(t *testing.T) {
	o := newMemOpener(t, oneRowT)
	s := serve(t, sqltools.Tools(o.open, defaultLimits), 0)
	for _, q := range []string{
		"SELECT * FROM t; DROP TABLE t",
		"SELECT * FROM t; SELECT * FROM t",
		"SELECT * FROM t; .plan SELECT * FROM t",
		"SELECT * FROM t;\nSELECT * FROM t -- note",
		" ",
		"   \n\t",
		"\n",
		"-- only a comment",
		"-- only a comment\n",
		"-- one\n-- two",
	} {
		wantClass(t, fmt.Sprintf("query %q", q), s.call("query", argsJSON("sql", q)), "not_allowed")
	}
	if n := o.count(); n != 0 {
		t.Errorf("open called %d times; the statement check must come first", n)
	}
}

// Acceptance 5: text that doesn't parse with or without `;` keeps its own
// parse error, the one parser.ParseScript gives for that text.
func TestParseErrorKeepsOriginalMessage(t *testing.T) {
	o := newMemOpener(t, oneRowT)
	s := serve(t, sqltools.Tools(o.open, defaultLimits), 0)
	for _, q := range []string{
		";",
		"SELECT 1",
		"SELECT * FROM",
		"SELEC * FROM t",
		"SELECT * FROM -- note",
		"SELECT * FROM t WHERE",
		".plan SELECT",
	} {
		rs := parser.ParseScript(q)
		if len(rs) != 1 || rs[0].Err == nil {
			t.Fatalf("test bug: ParseScript(%q) = %+v, want one result with an error", q, rs)
		}
		wantClassMsg(t, fmt.Sprintf("query %q", q), s.call("query", argsJSON("sql", q)), "parse", rs[0].Err.Error())
	}
	if n := o.count(); n != 0 {
		t.Errorf("open called %d times on parse errors", n)
	}
}

// Argument checks still come before the statement check, for text without
// `;` too.
func TestArgumentsCheckedBeforeSemicolonRetry(t *testing.T) {
	o := newMemOpener(t, oneRowT)
	s := serve(t, sqltools.Tools(o.open, defaultLimits), 0)
	for _, args := range []string{
		`{"sql": "SELECT * FROM t", "x": 1}`,
		`{"sql": "DROP TABLE t", "x": 1}`,
		argsJSON("sql", "SELECT * FROM t WHERE s = '"+strings.Repeat("x", 65536)+"'"),
	} {
		wantClass(t, short(args), s.call("query", args), "invalid_arguments")
	}
	if n := o.count(); n != 0 {
		t.Errorf("open called %d times on invalid arguments", n)
	}
}

// listTools sends tools/list and returns each tool's raw JSON by name.
func (s *server) listTools() map[string]json.RawMessage {
	s.t.Helper()
	s.nextID++
	id := s.nextID
	req := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/list","params":{"_meta":{%q:%q}}}`+"\n",
		id, metaKey, protoVersion)
	errc := make(chan error, 1)
	go func() { _, err := io.WriteString(s.in, req); errc <- err }()
	select {
	case err := <-errc:
		if err != nil {
			s.t.Fatalf("write tools/list: %v", err)
		}
	case <-time.After(replyWait):
		s.t.Fatalf("server did not read tools/list within %v", replyWait)
	}
	var line []byte
	select {
	case l, ok := <-s.lines:
		if !ok {
			s.t.Fatalf("server closed its output without answering tools/list")
		}
		line = l
	case <-time.After(replyWait):
		s.t.Fatalf("no response to tools/list within %v", replyWait)
	}
	var resp struct {
		ID     json.Number `json:"id"`
		Result struct {
			Tools []json.RawMessage `json:"tools"`
		} `json:"result"`
	}
	d := json.NewDecoder(bytes.NewReader(line))
	d.UseNumber()
	if err := d.Decode(&resp); err != nil {
		s.t.Fatalf("decode tools/list: %v: %s", err, short(string(line)))
	}
	if resp.ID.String() != fmt.Sprint(id) {
		s.t.Fatalf("tools/list id %s, want %d", resp.ID, id)
	}
	out := map[string]json.RawMessage{}
	for _, tl := range resp.Result.Tools {
		var n struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(tl, &n); err != nil {
			s.t.Fatalf("tool is not an object: %s", tl)
		}
		out[n.Name] = tl
	}
	return out
}

// mentionsOptionalSemicolon reports whether text says the `;` is optional.
// The wording is the implementer's; it must have "optional" within 40 bytes
// of a `;` (a `;` used as punctuation elsewhere doesn't count on its own).
func mentionsOptionalSemicolon(text string) bool {
	lower := strings.ToLower(text)
	for i := 0; i < len(text); i++ {
		if text[i] != ';' {
			continue
		}
		if strings.Contains(lower[max(0, i-40):min(len(lower), i+41)], "optional") {
			return true
		}
	}
	return false
}

// Acceptance 6: tools/list shows the query tool's description and its sql
// field's description each saying the trailing `;` is optional.
func TestDescriptionsSaySemicolonOptional(t *testing.T) {
	o := newMemOpener(t, "")
	s := serve(t, sqltools.Tools(o.open, defaultLimits), 0)
	tools := s.listTools()
	raw, ok := tools["query"]
	if !ok {
		t.Fatalf("tools/list has no query tool")
	}
	var q struct {
		Description string `json:"description"`
		InputSchema struct {
			Properties struct {
				SQL struct {
					Description string `json:"description"`
				} `json:"sql"`
			} `json:"properties"`
		} `json:"inputSchema"`
	}
	if err := json.Unmarshal(raw, &q); err != nil {
		t.Fatalf("decode query tool: %v", err)
	}
	if !mentionsOptionalSemicolon(q.Description) {
		t.Errorf("query description does not say the trailing ; is optional: %q", q.Description)
	}
	if !mentionsOptionalSemicolon(q.InputSchema.Properties.SQL.Description) {
		t.Errorf("sql field description does not say the trailing ; is optional: %q", q.InputSchema.Properties.SQL.Description)
	}
	if o.count() != 0 {
		t.Errorf("tools/list called open %d times", o.count())
	}
	s.noMoreLines()
}
