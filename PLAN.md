# lusql plan

## Acceptance targets

These files belong to the user and are outside every agent's write scope:
read them, never edit them.

- `acceptance/GRAMMAR.md` is the frozen SQL subset: lexical rules, grammar,
  meaning, the error kind for each situation, and what's out of scope. Parser,
  analyzer and executor steps cite its sections in their acceptance lines.
- `acceptance/battery.sql` is every statement the engine must handle. It's
  the finish line for Phase 6, re-run in Phases 7–8: run top to bottom on a
  fresh engine, sections 1–7 and 9 succeed, and each failing statement in
  section 8 gives the error kind GRAMMAR.md §4 assigns it, while the script
  continues. Section 10 (Track A) becomes a Phase 7 kill-and-restart test.
  The battery has no expected rows; step tests check that results are right.

The choices behind these files (recorded here so later steps can cite them):
identifiers fold to lowercase (PostgreSQL); NULLs sort last in ASC and first
in DESC; UPDATE and DELETE report rows matched; `--` comments are whitespace,
and a `;` inside one doesn't end a statement (on top of D-44); `INNER JOIN`
and `AS` are rejected; ASC/DESC, multi-column ORDER BY, parentheses and
multi-assignment SET are accepted; meta-commands end with `;`; EOF and
`.exit;` both shut down normally; integer literals may start with `-`;
`VARCHAR(n)` is accepted and `n` ignored; a wrong number of INSERT values is
a BindError.

## Step 0: Go module, baseline test and agent harness
status: done

## Step 1: Typed error kinds
status: done
depends: none
decisions: D-46
mode: single
goal: Provide the four error kinds that every engine layer returns, each with its own fixed message prefix.
files: internal/dberr/dberr.go
interface:
- internal/dberr: type ParseError struct { Line int; Col int; Msg string }
- internal/dberr: type BindError struct { Msg string }
- internal/dberr: type TypeError struct { Msg string }
- internal/dberr: type ExecError struct { Msg string }
- internal/dberr: func (e *ParseError) Error() string
- internal/dberr: func (e *BindError) Error() string
- internal/dberr: func (e *TypeError) Error() string
- internal/dberr: func (e *ExecError) Error() string
acceptance:
- WHEN Error() is called on &ParseError{Line: 3, Col: 7, Msg: "unexpected token"}, it SHALL return "parse error at 3:7: unexpected token"
- WHEN Error() is called on &BindError{Msg: "x"}, &TypeError{Msg: "x"} or &ExecError{Msg: "x"}, it SHALL return "bind error: x", "type error: x" or "exec error: x" respectively
- WHEN any of the four is wrapped with fmt.Errorf("ctx: %w", err), errors.As SHALL find it through a target of its own pointer type, and SHALL NOT find it through a target of any of the other three types
- WHEN a wrapped *BindError is printed, the text SHALL be "ctx: bind error: x"
acceptance command: go test ./internal/dberr
out of scope:
- Using these types in any other package (Steps 2–5 and later)
- Message text after the prefix (pinned by golden files in Phase 4)
- Tracking line and column positions (Phase 3 tokenizer)
fix budget: 3
models: default

## Step 2: Value type and Compare
status: done
depends: 1
decisions: D-05, D-04
mode: single
goal: Define the tagged Value and the single total-order Compare that every layer uses.
files: internal/value/value.go
interface:
- internal/value: type Kind int
- internal/value: const ( KindNull Kind = iota; KindInt; KindText; KindBool )
- internal/value: type Value struct { Kind Kind; I int64; S string; B bool }
- internal/value: func Null() Value
- internal/value: func Int(i int64) Value
- internal/value: func Text(s string) Value
- internal/value: func Bool(b bool) Value
- internal/value: func Compare(a, b Value) (int, error)
acceptance:
- WHEN Null(), Int(5), Text("a") or Bool(true) is called, it SHALL return a Value with Kind KindNull/KindInt/KindText/KindBool and the argument in I/S/B; Null() SHALL equal the zero Value{}
- WHEN both values are INTEGER, Compare SHALL return exactly -1, 0 or 1 by numeric order, including Compare(Int(math.MinInt64), Int(math.MaxInt64)) == -1 and its reverse == 1 (no subtraction overflow)
- WHEN both values are TEXT, Compare SHALL order them byte by byte: "" < "a" < "ab", "B" < "a", and multi-byte UTF-8 by its bytes
- WHEN both values are BOOLEAN, Compare SHALL order false before true
- WHEN both values are NULL, Compare SHALL return 0; WHEN only a is NULL, it SHALL return 1; WHEN only b is NULL, it SHALL return -1 (NULLs sort last, as in PostgreSQL)
- WHEN two values of the same kind differ only in fields their Kind doesn't use (e.g. Value{Kind: KindInt, I: 1, S: "x"} vs Int(1), or Value{Kind: KindNull, I: 5} vs Null()), Compare SHALL return 0
- WHEN a and b are non-NULL values of different kinds (Int(1) vs Text("1"), Int(0) vs Bool(false)), Compare SHALL return a *dberr.TypeError
- WHEN either value has a Kind outside the four constants (e.g. Kind(99)), Compare SHALL return a non-nil error and SHALL NOT panic
acceptance command: go test ./internal/value
out of scope:
- Hash (Step 3)
- Type names and Kind.String (Step 4)
- Three-valued logic: the Phase 4 evaluator checks for NULL before it calls Compare
- DESC ordering (Phase 4; reversing Compare gives PostgreSQL's NULLs-first for DESC)
fix budget: 3
models: default

## Step 3: Hash consistent with Compare
status: done
depends: 2
decisions: D-05
mode: single
goal: Provide the single Hash function, which agrees with Compare's equality.
files: internal/value/hash.go
interface:
- internal/value: func Hash(v Value) (uint64, error)
acceptance:
- WHEN Compare(a, b) returns 0, Hash SHALL return equal results for a and b, including values whose unused fields differ and NULLs with stray fields
- WHEN the same Value is hashed twice in one process, Hash SHALL return the same result
- WHEN Int(0), Bool(false), Text("") and Null() are hashed, the four results SHALL all differ
- WHEN the distinct values Int(0), Int(1), Int(-1), Int(math.MinInt64), Int(math.MaxInt64), Text(""), Text("a"), Text("ab"), Text("ba"), Bool(false) and Bool(true) are hashed, the results SHALL all differ
- WHEN v has a Kind outside the four constants, Hash SHALL return a non-nil error and SHALL NOT panic
acceptance command: go test ./internal/value
out of scope:
- Hash indexes and hash joins (Phase 6)
- Stability across processes: hashes are never persisted (D-40)
fix budget: 3
models: default

## Step 4: SQL type names
status: done
depends: 2
decisions: D-04
mode: single
goal: Map SQL type names, including their aliases, to value kinds.
files: internal/value/types.go
interface:
- internal/value: func ParseType(name string) (Kind, error)
- internal/value: func (k Kind) String() string
acceptance:
- WHEN name is INTEGER or BIGINT, ParseType SHALL return KindInt; WHEN it is TEXT or VARCHAR, KindText; WHEN it is BOOLEAN, KindBool
- WHEN name differs from one of those only in letter case ("integer", "Varchar"), ParseType SHALL return the same kind
- WHEN name is "INT", "BOOL", "NULL", "", " INTEGER" or "VARCHAR(10)", ParseType SHALL return a *dberr.TypeError whose message contains the name it was given
- WHEN String() is called on KindNull, KindInt, KindText or KindBool, it SHALL return "NULL", "INTEGER", "TEXT" or "BOOLEAN"; on Kind(99) it SHALL return "Kind(99)"
acceptance command: go test ./internal/value
out of scope:
- Parsing VARCHAR(n) length syntax (Phase 3 parser)
- CREATE TABLE (Step 5, and Phase 3 for the SQL syntax)
fix budget: 3
models: default

## Step 5: Catalog of tables and columns
status: done
depends: 1, 4
decisions: D-43, D-04, D-46
mode: single
goal: Keep table schemas in a catalog that tests drive through the Go API: create, drop and look up.
files: internal/catalog/catalog.go
interface:
- internal/catalog: type Column struct { Name string; Type value.Kind }
- internal/catalog: type Table struct { Name string; Columns []Column }
- internal/catalog: type Catalog struct { /* unexported fields */ }
- internal/catalog: func New() *Catalog
- internal/catalog: func (c *Catalog) CreateTable(name string, cols []Column) error
- internal/catalog: func (c *Catalog) DropTable(name string) error
- internal/catalog: func (c *Catalog) Table(name string) (Table, error)
- internal/catalog: func (c *Catalog) TableNames() []string
- internal/catalog: func (t Table) ColumnIndex(name string) (int, error)
acceptance:
- WHEN a table is created, Table SHALL return its columns in declared order with their types
- WHEN names differ only in case, the catalog SHALL treat them as the same name and store them in lowercase (PostgreSQL folding): after CreateTable("Users", [{Name: "Name", Type: KindText}]), Table("USERS") SHALL return Name "users" with a column "name", and ColumnIndex("NAME") SHALL return 0
- WHEN TableNames is called, it SHALL return the lowercase names in ascending order, and an empty (len 0) slice for an empty catalog
- WHEN CreateTable names an existing table in any case, it SHALL return a *dberr.ExecError and leave the existing schema unchanged
- WHEN cols is empty, or two columns share a name ignoring case ("id", "ID"), CreateTable SHALL return a *dberr.ExecError and the table SHALL NOT exist afterwards
- WHEN a column's Type is KindNull or outside the four constants, CreateTable SHALL return a *dberr.TypeError and the table SHALL NOT exist afterwards
- WHEN Table or DropTable names a table that doesn't exist, it SHALL return a *dberr.BindError
- WHEN a table is dropped, Table SHALL then return a *dberr.BindError, and CreateTable SHALL accept the same name again with different columns
- WHEN ColumnIndex names an unknown column, it SHALL return a *dberr.BindError
- WHEN the caller modifies the cols slice after CreateTable, or the Columns of a Table it got back, the catalog's schema SHALL NOT change
acceptance command: go test ./internal/catalog
out of scope:
- ALTER TABLE ADD COLUMN and row padding (Step 6)
- Row storage (Phase 2)
- DROP TABLE IF EXISTS (Phase 4 executor; it ignores the BindError)
- Locking: D-41's engine-wide lock is the engine's job
- Persistence (Phase 7)
fix budget: 3
models: default

## Step 6: ALTER TABLE ADD COLUMN in the catalog
status: done
depends: 5
decisions: D-18, D-04, D-46
mode: single
goal: Let a table's schema grow by one trailing column at a time, through the catalog's Go API.
files: internal/catalog/alter.go
interface:
- internal/catalog: func (c *Catalog) AddColumn(table string, col Column) error
acceptance:
- WHEN AddColumn("t", {Name: "c", Type: KindBool}) is called on t(a INTEGER, b TEXT), Table("t") SHALL return the columns a, b, c in that order with types INTEGER, TEXT, BOOLEAN, and ColumnIndex("c") SHALL return 2
- WHEN AddColumn is called several times, each new column SHALL be appended after all earlier ones, and the existing columns' positions and types SHALL NOT change
- WHEN the table or column name differs only in case (AddColumn("T", {Name: "C", ...})), AddColumn SHALL find the table and store the column name in lowercase
- WHEN the table doesn't exist, AddColumn SHALL return a *dberr.BindError and TableNames SHALL be unchanged (no table is created)
- WHEN col.Name matches an existing column ignoring case ("A" on a table with column "a"), AddColumn SHALL return a *dberr.ExecError and the schema SHALL be unchanged
- WHEN col.Type is KindNull or outside the four constants (e.g. Kind(99)), AddColumn SHALL return a *dberr.TypeError and the schema SHALL be unchanged
- WHEN the caller holds a Table returned by Table() before AddColumn, that value's Columns SHALL still have the old length and contents afterwards; WHEN the caller changes the Table returned after AddColumn, the catalog's schema SHALL NOT change
- WHEN AddColumn is called on one table, every other table's schema SHALL be unchanged
- WHEN a table that had a column added is dropped and created again under the same name, Table SHALL return only the new CREATE's columns
acceptance command: go test ./internal/catalog
out of scope:
- Padding stored rows with NULL on read (Step 7, row encoding, D-21 + D-18)
- Checking that ALTER rewrites no stored rows and keeps row IDs stable (Step 8, Phase 2 heap)
- The ALTER TABLE ... ADD COLUMN syntax, and rejecting other ALTER forms with a ParseError (Phase 3 parser)
- Running ALTER through Execute and SELECT * output (Phase 4)
- Indexing a column added later (Phase 6; NULLs aren't indexed, D-38)
- Persisting the schema change to the catalog file (Phase 7, D-30)
- Locking (D-41 is the engine's job)
fix budget: 3
models: default

## Step 7: Row encoding with column count, decoded with NULL padding
depends: 6
decisions: D-21, D-18, D-04, D-05
notes: decided 2026-12-05: a stored row with more values than the schema has columns SHALL make decoding fail with a *dberr.ExecError, never be silently truncated. Detail this step when Phase 2 is planned.

## Step 8: Heap file insert and scan (old rows padded after ALTER, never rewritten)
depends: 7
decisions: D-15, D-16, D-18
notes: also depends on the slotted-page and pager steps (D-14, D-19, D-20), not planned yet; its number and depends will change when Phase 2 is planned. Acceptance should cover rows written before ALTER scanning the new column as NULL, rows after storing it, unchanged RIDs and column counts, and mixed old/new rows.
