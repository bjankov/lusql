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
status: done
depends: 2, 6
decisions: D-21, D-18, D-04, D-05, D-46
mode: single
goal: Provide a reversible byte encoding for rows whose decoding pads missing trailing columns with NULL.
files: internal/storage/row.go
interface:
- internal/storage: func EncodeRow(cols []value.Kind, row []value.Value) ([]byte, error)
- internal/storage: func DecodeRow(cols []value.Kind, data []byte) ([]value.Value, error)
acceptance:
- WHEN a row for cols [INTEGER, TEXT, BOOLEAN] is encoded and then decoded with the same cols, DecodeRow SHALL return values equal (Go ==) to the originals, for Int(0), Int(-1), Int(math.MinInt64), Int(math.MaxInt64), Text(""), Text("héllo"), Text("a\x00b"), Bool(false), Bool(true), and Null() in each position
- WHEN Text(""), Int(0) or Bool(false) is round-tripped, the result SHALL NOT be NULL; WHEN Null() is round-tripped in a column of any kind, the result SHALL == value.Null() (no stray fields)
- WHEN a row's values carry stray fields (Value{Kind: KindInt, I: 1, S: "x"}), the decoded value SHALL == value.Int(1)
- WHEN the schema has 1, 7, 8, 9, 16 or 17 columns, a row with NULL only in the last column, a row with NULL only at index 8 (where the schema is long enough), an all-NULL row and a no-NULL row SHALL each round-trip exactly (null bitmap byte boundaries)
- WHEN a row encoded with k columns is decoded with those k column kinds plus 1, 2 or 3 more trailing kinds of any type, DecodeRow SHALL return the k original values followed by NULLs up to the new length, for k = 1, 8 and 9 (D-18 pad-on-read)
- WHEN a row encoded with k columns is decoded with fewer than k column kinds (3 decoded as 2, 9 decoded as 8, 1 decoded as 0), DecodeRow SHALL return a *dberr.ExecError and SHALL NOT truncate (decided 2026-12-05)
- WHEN len(row) != len(cols) (one shorter or one longer), EncodeRow SHALL return a *dberr.ExecError
- WHEN cols is empty, EncodeRow SHALL return a *dberr.ExecError
- WHEN a non-NULL value's kind differs from its column's kind (Text("1") in an INTEGER column, Int(0) in a BOOLEAN column), EncodeRow SHALL return a *dberr.TypeError
- WHEN a column kind is KindNull or Kind(99), or a value's Kind is Kind(99), EncodeRow (and DecodeRow, for the cols case) SHALL return a non-nil error and SHALL NOT panic
- WHEN data is nil, or any proper prefix of a valid encoding (every length from 0 to len-1), DecodeRow SHALL return a *dberr.ExecError and SHALL NOT panic; WHEN a valid encoding has one extra trailing byte, DecodeRow SHALL return a *dberr.ExecError
- WHEN data's stored column count is 0 (e.g. data = 00 00), DecodeRow SHALL return a *dberr.ExecError for any cols, never a row of NULLs: EncodeRow never writes a 0-column row, so it can only be corrupt (decided 2026-12-05)
- WHEN the same cols and row are encoded twice, the bytes SHALL be identical; WHEN the caller changes the returned bytes or the input row afterwards, earlier decoded results SHALL NOT change
- WHEN single INTEGER rows Int(0) and Int(math.MaxInt64) are encoded, the encodings SHALL have equal length (fixed-size field); WHEN single TEXT rows Text("a") and Text("ab") are encoded, the lengths SHALL differ by exactly 1
- WHEN any row is encoded, the first two bytes SHALL be its column count as a little-endian uint16; WHEN len(cols) > 65535, EncodeRow SHALL return a *dberr.ExecError
acceptance command: go test ./internal/storage
out of scope:
- Storing rows in pages (Step 10)
- Spilling large TEXT values into overflow pages (Step 13)
- A row too wide for a page (Step 10 rejects it)
- Wrong number of INSERT values reported as a BindError (Phase 4 binder)
- Page checksums and corruption detection (Phase 7, D-24)
fix budget: 3
models: default

## Step 8: Slotted page with stable slot ids
status: done
depends: 1
decisions: D-19, D-20, D-16, D-17, D-46
mode: single
goal: Store variable-length cells in a 4 KiB slotted page whose slot ids never change.
files: internal/storage/page.go
interface:
- internal/storage: const PageSize = 4096
- internal/storage: const MaxCellSize = <untyped int constant chosen by the implementer: the largest cell an empty page accepts>
- internal/storage: type SlotID uint16
- internal/storage: type SlottedPage struct { /* unexported fields */ }
- internal/storage: func InitSlottedPage(buf []byte) (SlottedPage, error)
- internal/storage: func LoadSlottedPage(buf []byte) (SlottedPage, error)
- internal/storage: func (p SlottedPage) Insert(cell []byte) (SlotID, error)
- internal/storage: func (p SlottedPage) Get(s SlotID) ([]byte, error)
- internal/storage: func (p SlottedPage) Update(s SlotID, cell []byte) error
- internal/storage: func (p SlottedPage) Delete(s SlotID) error
- internal/storage: func (p SlottedPage) CanInsert(n int) bool
- internal/storage: func (p SlottedPage) SlotCount() int
acceptance:
- WHEN buf's length is 0, 4095 or 4097, InitSlottedPage and LoadSlottedPage SHALL return a *dberr.ExecError; WHEN buf is an all-zero 4096-byte slice, LoadSlottedPage SHALL return a *dberr.ExecError; WHEN buf was initialised, LoadSlottedPage SHALL succeed with SlotCount() == 0
- WHEN cells are inserted into an empty page, Insert SHALL return slots 0, 1, 2… in order and Get SHALL return bytes equal to each cell; WHEN the caller changes the cell slice after Insert, or the slice Get returned, the stored cell SHALL NOT change
- WHEN MaxCellSize is checked, PageSize-128 <= MaxCellSize < PageSize SHALL hold (header space for the D-24 magic/version/CRC and D-28 pageLSN is reserved now, decided 2026-12-05)
- WHEN the page is empty, CanInsert(MaxCellSize) SHALL be true and CanInsert(MaxCellSize+1) false, and Insert of MaxCellSize+1 bytes SHALL return a *dberr.ExecError with SlotCount() still 0; WHEN a MaxCellSize cell has been inserted, CanInsert(1) SHALL be false and Insert of 1 byte SHALL return a *dberr.ExecError
- WHEN the page is partly filled, for every n from 1 up to one past the largest accepted size, Insert of n bytes SHALL succeed exactly when CanInsert(n) was true just before; a failed Insert SHALL leave SlotCount and every cell unchanged
- WHEN the cell is empty (len 0), Insert and Update SHALL return a *dberr.ExecError, and CanInsert(0) and CanInsert(-1) SHALL be false
- WHEN a slot is deleted, Get and Update on it SHALL return a *dberr.ExecError, a second Delete SHALL return a *dberr.ExecError, SlotCount SHALL be unchanged, and every other slot SHALL keep its bytes
- WHEN slots 0, 1, 2 exist and slot 1 is deleted, the next Insert SHALL return slot 1 and SlotCount SHALL stay 3; WHEN slots 1 and 3 of 0..4 are deleted, the next two Inserts SHALL return 1 then 3 (lowest free slot first, decided 2026-12-05) and the third SHALL return 5
- WHEN a page has been filled with 100-byte cells until CanInsert(100) is false and every other cell is then deleted, Insert of a 150-byte cell (larger than any single hole) SHALL succeed, and every live cell SHALL keep its slot id and bytes (compaction keeps slot ids)
- WHEN Update gives a live slot a cell of the same size, a smaller size, or a larger size that fits in the page's free space, the slot id SHALL be unchanged and Get SHALL return the new bytes; WHEN the larger cell can't fit even after compaction, Update SHALL return a *dberr.ExecError and Get SHALL still return the old bytes
- WHEN Update shrinks a cell by k bytes, CanInsert SHALL then accept a cell k bytes larger than it accepted before
- WHEN Update grows a cell, the old cell's space SHALL count toward fitting: on a page packed until CanInsert(1) is false, growing a cell of length L to exactly L + free bytes SHALL succeed (slot id unchanged, Get returns the new bytes), and growing it to one byte more SHALL return a *dberr.ExecError with Get still returning the old bytes (decided 2026-12-05)
- WHEN a page has been packed until CanInsert(1) is false and one cell is then shrunk by 90 bytes, Insert of the largest n for which CanInsert(n) is true SHALL succeed, and every other live cell SHALL keep its slot id and bytes
- WHEN Get, Update or Delete names a slot >= SlotCount(), it SHALL return a *dberr.ExecError
- WHEN the buffer of a page modified through one SlottedPage (inserts, deletes, an update, slot reuse) is copied and loaded with LoadSlottedPage, the copy SHALL show the same cells, the same deleted slots, and the same next reused slot id (all state lives in the bytes)
acceptance command: go test ./internal/storage
out of scope:
- Fetching pages through a pool (Step 9)
- Row-level forwarding stubs (Step 12; the page stores opaque cells)
- pageLSN semantics and CRC checks (Phase 7, D-24/D-28; only header space is reserved here)
- Detecting corrupt (non-zero garbage) pages (Phase 7, D-24)
fix budget: 4
models: default

## Step 9: In-memory buffer pool with pin guards
status: done
depends: 1, 8
decisions: D-14, D-19, D-26, D-41, D-46
mode: single
goal: Hand out pinned page handles from an unbounded in-memory pool that has the same API the Track A pool will have.
files: internal/storage/pool.go
interface:
- internal/storage: type FileID uint32
- internal/storage: type PageID uint32
- internal/storage: type Pool struct { /* unexported fields */ }
- internal/storage: func NewMemPool() *Pool
- internal/storage: func (p *Pool) CreateFile() FileID
- internal/storage: func (p *Pool) DropFile(f FileID) error
- internal/storage: func (p *Pool) NumPages(f FileID) (int, error)
- internal/storage: func (p *Pool) Allocate(f FileID) (*Handle, error)
- internal/storage: func (p *Pool) Fetch(f FileID, id PageID) (*Handle, error)
- internal/storage: func (p *Pool) Pinned() int
- internal/storage: func (p *Pool) IsDirty(f FileID, id PageID) (bool, error)
- internal/storage: func (p *Pool) FlushFile(f FileID) error
- internal/storage: type Handle struct { /* unexported fields */ }
- internal/storage: func (h *Handle) ID() PageID
- internal/storage: func (h *Handle) Data() []byte
- internal/storage: func (h *Handle) Release()
acceptance:
- WHEN CreateFile is called repeatedly on a new pool, it SHALL return 0, 1, 2… in order (ids count up from 0, like page ids; decided 2026-12-05), and NumPages SHALL be 0 for each new file
- WHEN Allocate is called on a file, it SHALL return page ids 0, 1, 2… for that file regardless of other files, NumPages SHALL grow by exactly 1 each time, and Data() SHALL be PageSize zero bytes
- WHEN bytes are written through a handle that is then released, a later Fetch of the same file and page SHALL see them; page 0 of another file SHALL be unaffected
- WHEN Fetch names id >= NumPages (e.g. id == NumPages), or Fetch, Allocate, NumPages, IsDirty or FlushFile names an unknown or dropped file, it SHALL return a *dberr.ExecError and Pinned SHALL be unchanged
- WHEN Allocate or Fetch succeeds, Pinned SHALL grow by 1 (two Fetches of one page count 2); WHEN each handle is released, Pinned SHALL fall by 1; WHEN a handle is released a second time, Pinned SHALL NOT change
- WHEN a page is allocated, IsDirty SHALL be true; WHEN FlushFile has run, IsDirty SHALL be false for every page of that file; WHEN a page is then fetched and released, IsDirty SHALL be true (D-26: Release unpins the page and marks it dirty; there is no separate MarkDirty, decided 2026-12-05)
- WHEN DropFile names a file with a pinned page, it SHALL return a *dberr.ExecError and the file SHALL stay usable; WHEN no page is pinned, DropFile SHALL succeed and later Fetches SHALL fail; WHEN CreateFile is called after a drop, it SHALL NOT return the dropped id
- WHEN 8 goroutines each Fetch and Release pages of a shared file 1000 times concurrently, the race detector SHALL report nothing and Pinned SHALL be 0 afterwards (D-41 allows concurrent readers)
acceptance command: go test -race -count=1 ./internal/storage
out of scope:
- Bounded capacity, LRU eviction and hit/miss counters (Phase 7, D-25)
- Disk files, writing and fsync in FlushFile (Phase 7, D-23/D-27/D-29); here FlushFile only clears dirty flags
- Durable vs scratch file kinds (Phase 7, D-23; add a new constructor or method then, rather than changing CreateFile)
- Reusing freed pages (Step 14)
fix budget: 3
models: default

## Step 10: Heap file insert, get and scan, with NULL padding after ALTER
status: done
depends: 6, 7, 8, 9
decisions: D-15, D-16, D-14, D-18, D-21, D-46
mode: single
goal: Store a table's rows in slotted pages through the pool, addressed by stable RIDs.
files: internal/storage/heap.go
interface:
- internal/storage: type RID struct { Page PageID; Slot SlotID }
- internal/storage: type Heap struct { /* unexported fields */ }
- internal/storage: func NewHeap(p *Pool) (*Heap, error)
- internal/storage: func (h *Heap) File() FileID
- internal/storage: func (h *Heap) Insert(cols []value.Kind, row []value.Value) (RID, error)
- internal/storage: func (h *Heap) Get(cols []value.Kind, rid RID) ([]value.Value, error)
- internal/storage: func (h *Heap) Scan(cols []value.Kind) *HeapCursor
- internal/storage: type HeapCursor struct { /* unexported fields */ }
- internal/storage: func (c *HeapCursor) Next() (RID, []value.Value, bool, error)
- internal/storage: func (c *HeapCursor) Close()
- internal/storage: const MaxRowSize = <untyped int constant chosen by the implementer: the largest EncodeRow output Insert accepts>
acceptance:
- WHEN the first row is inserted into a new heap, Insert SHALL return RID{Page: 0, Slot: 0}; WHEN rows are inserted with no deletes, RIDs SHALL increase strictly in (Page, Slot) order
- WHEN a row is inserted, Get with the same cols SHALL return values equal (==) to it, including NULL, Text("") and the int64 extremes
- WHEN 1000 rows with 100-byte TEXT values are inserted, every RID SHALL be distinct and Get on each SHALL return its row, NumPages(File()) SHALL be greater than 1, and NumPages SHALL equal the number of distinct Page values among the RIDs (no empty pages)
- WHEN Scan runs, Next SHALL return each stored row exactly once, with its RID, in ascending (Page, Slot) order, then ok == false; further Next calls SHALL keep returning ok == false with a nil error; WHEN the heap is empty, the first Next SHALL return ok == false with a nil error
- WHEN Insert gets a non-NULL value of the wrong kind, it SHALL return a *dberr.TypeError; WHEN len(row) != len(cols), a *dberr.ExecError; in both cases Scan SHALL return the same rows as before, NumPages SHALL be unchanged, and the next valid Insert SHALL get the RID it would have got without the failed call (partial mutation on error)
- WHEN a row of 600 non-NULL INTEGER columns is inserted (too wide for one page even with overflow), Insert SHALL return a *dberr.ExecError, and on a new heap NumPages SHALL stay 0
- WHEN MaxRowSize is checked, MaxCellSize-16 <= MaxRowSize <= MaxCellSize SHALL hold (room for Step 12's forwarding framing; decided 2026-12-05); WHEN a row built from INTEGER and BOOLEAN columns encodes to exactly MaxRowSize bytes, Insert SHALL succeed and Get SHALL return it; WHEN it encodes to MaxRowSize-1 bytes, Insert SHALL succeed; WHEN it encodes to MaxRowSize+1 bytes, Insert SHALL return a *dberr.ExecError and the heap SHALL be unchanged
- WHEN Get names a page >= NumPages or a slot >= that page's slot count, it SHALL return a *dberr.ExecError
- WHEN rows are inserted with cols [INTEGER, TEXT], AddColumn("t", {c BOOLEAN}) runs on the catalog, and Get and Scan use the new schema's kinds, the old rows SHALL read [a, b, NULL] at their original RIDs (D-18)
- WHEN rows are inserted after that ALTER with three values, Get and Scan SHALL return all three values, and a scan over the mixed old and new rows SHALL return old rows padded and new rows complete, in RID order
- WHEN old rows are read with the pre-ALTER kinds [INTEGER, TEXT] after the ALTER, Get SHALL still return their two values (the row was not rewritten); WHEN a post-ALTER three-column row is read with the two-column kinds, Get and the cursor's Next SHALL return a *dberr.ExecError (no truncation)
- WHEN FlushFile has run and a row is then inserted, IsDirty(File(), rid.Page) SHALL be true
- WHEN any heap call returns (success or error), and after every Next and after Close, the pool's Pinned SHALL be 0
- WHEN two heaps share one pool, inserting into one SHALL NOT change the other's Scan, and both SHALL start at RID{0, 0}
- WHEN 8 goroutines Get and Scan one heap concurrently with no writer, the race detector SHALL report nothing and every result SHALL equal the stored rows
acceptance command: go test -race -count=1 ./internal/storage
out of scope:
- Delete and slot reuse (Step 11)
- Update and forwarding (Step 12)
- TEXT values larger than a page (Step 13); tests SHALL NOT assert that a large TEXT row fails
- Changing the heap while a scan is open (Phase 4: D-09 collects RIDs before applying)
- Wiring heaps to catalog tables, DROP TABLE and the engine lock (Phase 4)
- Row counts (Phase 5, D-11/D-40)
fix budget: 3
models: default

## Step 11: Heap delete with tombstones and slot reuse
status: done
depends: 10
decisions: D-17, D-16, D-15, D-46
mode: single
goal: Delete rows by RID so that every other row keeps its RID and later inserts reuse the freed slot.
files: internal/storage/heap.go, internal/storage/heap_delete.go
interface:
- internal/storage: func (h *Heap) Delete(rid RID) error
acceptance:
- WHEN a row is deleted, Get on its RID SHALL return a *dberr.ExecError and Scan SHALL omit it
- WHEN 300 rows spanning several pages are inserted and every other one is deleted, every surviving row SHALL return its original values from Get at its original RID, and Scan SHALL return exactly the survivors with those RIDs (RID stability under deletes)
- WHEN Delete names an already-deleted RID, a page >= NumPages or a slot >= the page's slot count, it SHALL return a *dberr.ExecError and Scan SHALL be unchanged
- WHEN a one-page heap holds A, B, C and B is deleted, the next Insert SHALL return B's old RID, NumPages SHALL be unchanged, and Scan SHALL return A, the new row and C in that RID order
- WHEN the heap has 3 full pages and one row on page 0 is deleted, an Insert of a same-size row SHALL land on page 0 in the freed slot and NumPages SHALL be unchanged (lowest page with room, decided 2026-12-05)
- WHEN every row of a full page is deleted, inserting the same number of same-size rows SHALL NOT allocate a page
- WHEN a freed slot is reused, Get on the old RID SHALL return the new row (removing index entries first is the caller's job, D-17)
- WHEN FlushFile has run and a row is deleted, IsDirty SHALL be true for its page
- WHEN a seeded random sequence of at least 2000 inserts and deletes runs against the heap and a map[RID][]value.Value model, Get on every live RID SHALL match the model, Get on every deleted RID that hasn't been reused SHALL return a *dberr.ExecError, and Scan SHALL return exactly the model's entries in ascending RID order
- WHEN any Delete returns, success or error, Pinned SHALL be 0
acceptance command: go test -race -count=1 ./internal/storage
out of scope:
- Deleting a forwarded row, and update (Step 12)
- Freeing overflow pages (Step 14)
- Removing index entries before slot reuse (Phase 6, applied in Phase 4's D-09 apply loop)
- Reserving and releasing slots for statement atomicity (Phase 4, D-09)
fix budget: 3
models: default

## Step 12: Heap update in place, with a forwarding slot when the row outgrows its page
status: done
depends: 11
decisions: D-16, D-20, D-17, D-21, D-46
mode: single
goal: Update a row by RID so that the RID stays valid even when the new row image no longer fits on its home page.
notes: decided 2026-12-05: any per-cell framing a forwarded row or forwarding stub needs SHALL fit in MaxCellSize - MaxRowSize bytes (Step 10), so every row Insert accepts can still be forwarded. Decided 2026-12-05 (cell format): ordinary rows stay exactly EncodeRow's bytes; a forwarding stub and a forwarded row's data cell start with a stored column count of 0 (which Step 7 makes impossible for a real row and DecodeRow rejects), then a tag byte (stub or moved row) and a 6-byte RID: the target for a stub, the home back-pointer for a moved row. Decided 2026-12-05: a forwarded row that shrinks moves back home when it fits there; otherwise it stays on its data page if it fits; otherwise it moves to a new data slot and the stub is repointed (chains never exceed length 1). Locate is exported so forwarding is observable. Decided 2026-12-06 (routine, by Claude): a page keeps enough free space to turn each row smaller than a forwarding stub into a stub, so on pages holding such rows a growing row may be forwarded a few bytes before SlottedPage.Update's own limit; the exact home boundary is pinned only for pages whose rows all encode to at least 16 bytes. Rows stay unpadded.
files: internal/storage/heap.go, internal/storage/heap_update.go
interface:
- internal/storage: func (h *Heap) Update(cols []value.Kind, rid RID, row []value.Value) error
- internal/storage: func (h *Heap) Locate(rid RID) (RID, error)
acceptance:
- WHEN Update gives a row a new image of the same size, a smaller size, or a larger size that fits on its home page, Get(rid) SHALL return the new values, Locate(rid) SHALL return rid, NumPages SHALL be unchanged, and every other row SHALL keep its RID and values
- WHEN Update is given a row equal to the stored one, Get, Locate(rid) and NumPages SHALL be unchanged
- WHEN a row is not forwarded, Locate SHALL return its own RID; WHEN Locate names a deleted RID, a page >= NumPages, a slot >= that page's slot count, or the slot that holds a forwarded row's data (Locate(home) of some other row), it SHALL return a *dberr.ExecError
- WHEN an unforwarded row encodes to at least 16 bytes, the cell in its slot (read with Fetch, LoadSlottedPage and SlottedPage.Get) SHALL equal EncodeRow's output for that row
- WHEN the home page is packed until the next Insert lands on another page, every row on it encodes to at least 16 bytes, and one of them is updated to exactly the largest size that SlottedPage.Update accepts for its slot on a copy of the home page's bytes, the row SHALL stay home (Locate(rid) == rid); WHEN it is updated to one byte more, it SHALL be forwarded (Locate(rid).Page != rid.Page) and Get(rid) SHALL return the new values
- WHEN a row on a packed page is updated to a row of exactly MaxRowSize bytes (INTEGER and BOOLEAN columns), Update SHALL succeed, the row SHALL be forwarded, and Get(rid) SHALL return it (the framing fits, per the Step 10 note)
- WHEN Update gets a row of MaxRowSize+1 bytes, it SHALL return a *dberr.ExecError and nothing SHALL change (see the partial-mutation line)
- WHEN a one-column TEXT row holding NULL (3 bytes encoded) sits on a page packed until the next Insert lands elsewhere, and it is updated to Text of 200 bytes, Update SHALL succeed, Get(rid) SHALL return the new value, and every other row on that page SHALL keep its RID and values (the stub fits even where the old cell was smaller than a stub)
- WHEN a page packed until the next Insert lands elsewhere holds many rows that each encode to fewer than 9 bytes (e.g. one-column TEXT NULL rows) among larger rows, every one of those small rows SHALL be updatable to Text of 200 bytes in turn, each Update SHALL succeed and forward the row, and every row SHALL keep its RID and values (a page always keeps room to replace each of its sub-stub rows with a stub; decided 2026-12-06)
- WHEN a row is forwarded and some earlier page has a deleted slot with room, the row's data SHALL go where Insert would put a row of that size (Step 11's rule: lowest page with a deleted slot and room, else the last slotted page, else a new page), and NumPages SHALL be unchanged; WHEN no page has room, NumPages SHALL grow by exactly 1 and Locate(rid).Page SHALL be the new page
- WHEN Scan runs over a heap with forwarded rows, each forwarded row SHALL be returned exactly once, at its home RID, never at the RID of the slot holding its data, and rows SHALL come in ascending home-RID order
- WHEN Get, Update or Delete names the RID of a slot holding a forwarded row's data, it SHALL return a *dberr.ExecError, and Get(home) SHALL still return the row unchanged
- WHEN a forwarded row grows again past what its current data page can hold, and it doesn't fit at home either, it SHALL move to a new data slot with a forwarding chain of length 1: Locate(home) SHALL return the new slot, the previous data slot SHALL read as deleted (SlottedPage.Get returns a *dberr.ExecError), and Get(home) SHALL return the newest values
- WHEN a forwarded row is updated to a size that fits on its home page (the stub's space counting), it SHALL return home: Locate(rid) == rid, the old data slot SHALL read as deleted, and Get(rid) SHALL return the new values (the home RID keeps working after the row shrinks again)
- WHEN a forwarded row is updated to a size that doesn't fit at home but fits on its current data page, Locate(rid) SHALL be unchanged and Get(rid) SHALL return the new values
- WHEN a forwarded row is deleted, Get(home) SHALL return a *dberr.ExecError, Scan SHALL omit it, and both the home slot and the data slot SHALL read as deleted (deleting a forwarded row frees both slots)
- WHEN the raw cell bytes of a forwarding stub (the home slot) or of a forwarded row's data slot are passed to DecodeRow with the row's cols, DecodeRow SHALL return a *dberr.ExecError (a stub or moved cell is never decoded as an ordinary row)
- WHEN Update gets a non-NULL value of the wrong kind (*dberr.TypeError), len(row) != len(cols) (*dberr.ExecError), a row of MaxRowSize+1 bytes (*dberr.ExecError), a deleted RID, a page >= NumPages or a slot >= the slot count (*dberr.ExecError), then for both forwarded and unforwarded targets: Get and Locate of every row, Scan, and NumPages SHALL be unchanged, and the next valid Insert SHALL get the RID it would have got without the failed call (partial mutation on error)
- WHEN rows inserted with cols [INTEGER, TEXT] are updated after AddColumn(c BOOLEAN) with three values and the new kinds, Get with the new kinds SHALL return all three values at the same RID, and Get with the old kinds SHALL return a *dberr.ExecError
- WHEN FlushFile has run and a row is updated in place, IsDirty SHALL be true for its page; WHEN the update forwards it, IsDirty SHALL be true for both the home page and the data page
- WHEN any Update, Locate, Get, Delete, Next or Close returns, success or error, Pinned SHALL be 0
- WHEN a seeded random sequence of at least 3000 inserts, updates (encoded sizes from 3 bytes to MaxRowSize, TEXT values at most 256 bytes) and deletes, including failing calls, runs against a map[RID][]value.Value model: Get on every live RID SHALL match the model; Scan SHALL return exactly the model's entries in ascending RID order; and the number of live slots across all pages (counted with LoadSlottedPage and SlottedPage.Get) SHALL equal the live rows plus the forwarded rows (those with Locate(r) != r), so no data slot is orphaned and no stub is leaked
- WHEN 8 goroutines Get, Locate and Scan a heap that has forwarded rows, with no writer, the race detector SHALL report nothing and every result SHALL equal the stored rows
acceptance command: go test -race -count=1 ./internal/storage
out of scope:
- TEXT values over 256 bytes and overflow pages (Step 13). Step 12 tests SHALL keep every TEXT value at most 256 bytes, so that Step 13's spilling doesn't change their outcome
- Freeing or reusing pages (Step 14)
- Splitting Insert/Update/Delete into reserve and apply for D-09 (Steps 16-17). Implementers should still compute placement before writing anything, so that the no-change-on-error lines hold
- WAL records for forwarding (Phase 7, D-28)
- Updating index entries; indexes point at home RIDs, so forwarding never touches them (Phase 6, applied in Phase 4's D-09 loop)
- Changing the heap while a scan is open, and the Halloween problem (Phase 4, D-09)
- UPDATE SQL and its rows-matched count (Phase 4)
fix budget: 5
models: default

## Step 13: Overflow pages for large TEXT values
status: done
depends: 12
decisions: D-22, D-21, D-19, D-14, D-46
mode: single
goal: Store TEXT values longer than 256 bytes as a 256-byte inline prefix plus a chain of overflow pages in the heap's file.
notes: decided 2026-12-05: a TEXT value longer than 256 bytes keeps its first 256 bytes inline plus its length and the id of its first overflow page; the tail goes into chained overflow pages. Test the 255/256/257 boundary. Decided 2026-12-05: overflow pages live in the heap's own file with a page marker distinct from slotted pages; MaxRowSize applies to the inline part after spilling; a new heap's first row stays at RID{0,0} even when it spills (its slotted page is allocated before its overflow pages); the inline reference is at most InlineTextSize+16 bytes and how a spilled field is marked is the implementer's choice; freed chains stay unreferenced until Step 14.
supersedes: decided 2026-12-06 (routine, by Claude): this step changes the outcome of one earlier test. In internal/storage/heap_delete_test.go, TestHeapInsertReusesDeletedSlotOnOnePage subtest "larger than B" inserts a 300-byte TEXT and asserts NumPages == 1; under this step that value spills, so the test-writer SHALL change that one assertion to NumPages == 2 (1 slotted page + 1 overflow page) and keep the rest of the test, including the 300-byte length and the slot-reuse checks. No other existing test may be changed.
files: internal/storage/heap.go, internal/storage/heap_update.go, internal/storage/overflow.go
interface:
- internal/storage: const InlineTextSize = 256
- internal/storage: const OverflowDataSize = <untyped int constant chosen by the implementer: the tail bytes one overflow page holds>
acceptance:
- WHEN the constants are checked, InlineTextSize SHALL be 256 and PageSize-64 <= OverflowDataSize <= PageSize-32 SHALL hold (32 bytes of header kept for the D-24 magic/version/CRC and the D-28 pageLSN, as on slotted pages)
- WHEN a single row (INTEGER, TEXT) is inserted into a new heap, NumPages SHALL be 1 for a TEXT of length 255 or 256; 2 for 257, for 256+OverflowDataSize-1 and for 256+OverflowDataSize; 3 for 256+OverflowDataSize+1; and 1+ceil((L-256)/OverflowDataSize) for L = 256+3*OverflowDataSize and L = 1 MiB. In every case Insert SHALL return RID{0, 0}
- WHEN TEXT values of length 0, 1, 255, 256, 257, 256+OverflowDataSize-1, 256+OverflowDataSize, 256+OverflowDataSize+1 and 1 MiB are inserted, Get and Scan SHALL return them byte for byte. This includes content containing every byte value 0x00-0xFF, and a multi-byte UTF-8 rune that straddles byte 256 and the first overflow page boundary
- WHEN a row has two TEXT values over 256 bytes, a short TEXT and a NULL, NumPages on a new heap SHALL be 1 plus the sum of each long value's page count, and Get SHALL return every column in its position
- WHEN a page id does not appear in any row's RID or Locate result, LoadSlottedPage on that page's data SHALL return a *dberr.ExecError (overflow pages are never taken for slotted pages)
- WHEN Scan runs over a heap with overflow pages, it SHALL return each row exactly once in ascending home-RID order, and nothing from overflow pages
- WHEN small rows are inserted after a spilled row, they SHALL go on the existing slotted page while it has room: NumPages SHALL grow only by the overflow pages the spilled values need
- WHEN a row's inline part still exceeds MaxRowSize after spilling (16 TEXT columns of 1000 bytes each), Insert SHALL return a *dberr.ExecError, NumPages SHALL be unchanged, and the next valid Insert SHALL get the RID it would have got without the failed call; WHEN the row has 10 such columns, Insert SHALL succeed and Get SHALL return it
- WHEN a row with a TEXT over 256 bytes also has a value of the wrong kind (*dberr.TypeError) or the wrong length (*dberr.ExecError), Insert and Update SHALL fail, NumPages SHALL be unchanged, and an updated row SHALL still return its old value (no overflow pages are written for a failed call)
- WHEN a row is updated from a short TEXT to one over 256 bytes, from over 256 to at most 256, and from one long value to another of a different length, Get(rid) SHALL return the new value and the RID SHALL be unchanged. WHEN the home page is packed, the Step 12 forwarding rules (Locate, Scan once at home, Delete frees both slots) SHALL hold for rows with spilled values
- WHEN a row with a spilled value is deleted, Get SHALL return a *dberr.ExecError, Scan SHALL omit it, and every other row's spilled values SHALL read back unchanged
- WHEN Get, Locate, Delete or Update names RID{Page: p, Slot: 0} where p is an overflow page's id, it SHALL return a *dberr.ExecError, NumPages SHALL be unchanged, and every row SHALL read back the same (tail bytes are never read as a row; decided 2026-12-06)
- WHEN Update gets a row whose inline part exceeds MaxRowSize after spilling (16 TEXT columns of 1000 bytes each), it SHALL return a *dberr.ExecError, NumPages SHALL be unchanged, and the row SHALL still return its old value (decided 2026-12-06)
- WHEN a row with a spilled value is read after AddColumn with the new kinds, Get SHALL return the long value intact followed by NULL
- WHEN any heap call returns, success or error, and after every Next and after Close, Pinned SHALL be 0
- WHEN a seeded random sequence of at least 2000 inserts, updates and deletes with TEXT lengths from 0 to 256+3*OverflowDataSize runs against a model, Get on every live RID and Scan SHALL match the model
- WHEN 8 goroutines Get and Scan rows with spilled values, with no writer, the race detector SHALL report nothing and every result SHALL equal the stored rows
acceptance command: go test -race -count=1 ./internal/storage
out of scope:
- Reusing overflow pages freed by Delete or Update. They stay unreferenced in Step 13; tests SHALL NOT assert NumPages after deleting or updating a spilled row (Step 14)
- Changing EncodeRow/DecodeRow's Step 7 behaviour; spilling happens in the heap, and Step 7's tests must still pass
- Spilling INTEGER/BOOLEAN-only rows wider than MaxRowSize; they stay an ExecError (Step 10)
- WAL records listing overflow page allocations (Phase 7, D-28)
- Page CRCs (Phase 7, D-24)
fix budget: 4
models: default

## Step 14: Reusing pages freed from overflow chains
status: done
depends: 13
decisions: D-22, D-17, D-46
mode: single
goal: Return the overflow pages a Delete or Update releases to an in-memory free-page list that later page allocations draw from.
notes: decided 2026-12-05: overflow pages freed by DELETE/UPDATE go on an in-memory free-page list that is derived state, rebuilt at startup (D-40), rather than leaking until Phase 8; rebuilding is Step 15. Decided 2026-12-05: every freed page is stamped with a "free page" marker in its bytes (written only after no live row references it), so the list can be rebuilt from page markers alone; any heap page allocation, overflow or slotted, takes the lowest free page id first.
files: internal/storage/heap.go, internal/storage/heap_update.go, internal/storage/heap_delete.go, internal/storage/overflow.go
interface:
- (no new exported API; the behaviour of Insert, Update and Delete changes)
acceptance:
- WHEN a row whose TEXT used k overflow pages is deleted, an Insert of a row needing k-1 or k overflow pages SHALL leave NumPages unchanged, and one needing k+1 SHALL grow NumPages by exactly 1
- WHEN a row's TEXT is updated from over 256 bytes (k overflow pages) to at most 256 bytes, a later Insert needing k overflow pages SHALL leave NumPages unchanged
- WHEN a row's spilled TEXT is updated 100 times to different values of the same length, NumPages after the 100th update SHALL equal NumPages after the first, and Get SHALL return the last value
- WHEN a forwarded row with a spilled value needing k overflow pages is deleted, and then two rows each needing k overflow pages are inserted, NumPages SHALL grow by exactly k (each freed page is reused once, never twice), and both rows SHALL read back exactly
- WHEN free pages exist and Insert needs a new slotted page, it SHALL use the lowest free page id instead of allocating, so NumPages is unchanged and the new row's RID.Page is that id; the other free pages SHALL still serve later overflow chains
- WHEN a page has been freed and not reused, LoadSlottedPage on its data SHALL return a *dberr.ExecError, and Scan SHALL return no row from it
- WHEN an Insert or Update fails (wrong kind, wrong length, inline part over MaxRowSize, bad RID), the free pages SHALL NOT be consumed: a following valid Insert needing all of them SHALL leave NumPages unchanged
- WHEN a row's chain is freed, the pages SHALL be freed at the Delete or Update that drops the value, not later when the home slot is reused
- WHEN a seeded random sequence of at least 2000 inserts, updates and deletes with TEXT lengths up to 256+3*OverflowDataSize runs against a model, Get and Scan SHALL match the model after every 100 operations (catches two live values sharing a page)
- WHEN, after that random sequence, every row is deleted, and S is the number of pages that load as slotted pages and F = NumPages - S, then inserting spilled rows needing exactly F overflow pages in total SHALL leave NumPages unchanged, and one more overflow page SHALL grow it by exactly 1 (no page leaked)
- WHEN FlushFile has run and a Delete frees a chain or an Insert reuses a free page, IsDirty SHALL be true for every freed or reused page
- WHEN any heap call returns, success or error, Pinned SHALL be 0
acceptance command: go test -race -count=1 ./internal/storage
out of scope:
- Rebuilding the free-page list from an existing file (Step 15)
- Returning pages to the pool or shrinking the file (none planned; pages are reused, never dropped)
- Freeing emptied slotted pages; they keep their slots for D-17 reuse
- Which free page an overflow chain takes; tests SHALL NOT depend on it, and only the slotted-page case above is ordered
- WAL logging of frees (Phase 7, D-28)
fix budget: 4
models: default

## Step 15: Opening a heap from an existing file rebuilds its derived state
status: done
depends: 14
decisions: D-40, D-22, D-17, D-46
mode: single
goal: Open an existing heap file and rebuild its free-page list from the pages alone.
notes: decided 2026-12-05: the free-page list is rebuilt by reading page markers (Step 14), not by following row references, so OpenHeap needs no column kinds.
files: internal/storage/heap_open.go
interface:
- internal/storage: func OpenHeap(p *Pool, f FileID) (*Heap, error)
acceptance:
- WHEN OpenHeap names an unknown or dropped file, it SHALL return a *dberr.ExecError
- WHEN OpenHeap opens a file with 0 pages, the heap SHALL be empty and the first Insert SHALL return RID{0, 0}
- WHEN OpenHeap opens the file of a heap that has had inserts, deletes, forwarding updates and spilled values, Get, Locate and Scan SHALL return the same results as on the original heap
- WHEN two heaps are built by the same operation sequence, one is reopened with OpenHeap(p, h.File()), and both then run the same further operations (including inserts that need free pages and new slotted pages), they SHALL return the same RIDs and errors, and their files SHALL have the same NumPages (the free-page list is rebuilt exactly)
- WHEN a file has a page that is neither a slotted, an overflow nor a free page (e.g. a page from pool.Allocate that was never initialised), OpenHeap SHALL return a *dberr.ExecError and NumPages SHALL be unchanged
- WHEN OpenHeap returns, success or error, Pinned SHALL be 0
acceptance command: go test -race -count=1 ./internal/storage
out of scope:
- Reading from disk and startup ordering with WAL replay (Phase 7, D-28)
- Rebuilding indexes (Phase 6) and row counts (Phase 5, D-11)
- Wiring heaps to catalog tables (Phase 4)
- Using the original Heap and the reopened one together on the same file (undefined)
fix budget: 3
models: default

## Step 16: Heap change planning: reserve slots and pages for a change without making it visible, release them on abort
status: done
depends: 15
decisions: D-09, D-15, D-16, D-17, D-22, D-28, D-46
mode: single
goal: Let a batch compute where each planned insert will go, meaning its final RID and the pages it will take, without changing any page, and drop every reservation on Abort.
notes: decided 2026-12-05: Phase 2 adds the D-09 reserve/apply split here rather than leaving it to Phase 4, so the executor gets a heap that can compute final RIDs, forwarding targets and overflow page ids before COMMIT. Decided 2026-12-06 (plan shape): a Batch, from Heap.Begin, holds the planning state of one statement on one heap and owns its reservations; each plan returns a Change value. Decided 2026-12-06 (Change): Change is opaque. RID() is the row's home RID: the new row's RID for an insert, the rid argument for an update or delete (Step 17). Data() is where the row's data will be once the change is made: RID() unless the change forwards the row, and RID() for every insert and every delete. Pages() lists the pages the change takes, from the free-page list or from beyond the end of the file, in allocation order: a new slotted page comes first (Step 13), and which free page each overflow page takes stays unpinned (Step 14). It returns a fresh slice. Kind() is ChangeInsert, ChangeUpdate or ChangeDelete. Decided 2026-12-06 (visibility): planning writes nothing (D-09: "no page has changed"). No page bytes change, no page is allocated and NumPages is unchanged. A page beyond the end of the file gets a virtual id (NumPages, NumPages+1, … in plan order), and free pages are taken lowest first (Step 14). Get, Locate and Scan see the heap as it was before Begin. Decided 2026-12-06 (sequential planning): each planned change is placed exactly where the same direct call would place it if every earlier change in the batch had already been made directly. For inserts alone, that means later planned inserts see the space and slots earlier planned inserts reserved. Decided 2026-12-06: a heap has at most one open batch, so Begin on a heap with an open batch returns a *dberr.ExecError. Insert, Update and Delete called while a batch is open return a *dberr.ExecError and change nothing. Decided 2026-12-06: a plan that fails reserves nothing and leaves the batch open; the caller aborts (D-09 step 2). Decided 2026-12-06: Abort is idempotent, so `defer b.Abort()` is safe; plans on an aborted batch return a *dberr.ExecError. The batch keeps only ids and sizes, never row images (D-09, D-32). The row bytes travel in the Change, which the executor writes to its log. ChangeUpdate and ChangeDelete are declared here so the closed set is defined once; Step 17 plans them.
files: internal/storage/batch.go, internal/storage/heap.go, internal/storage/heap_update.go, internal/storage/heap_delete.go, internal/storage/overflow.go
interface:
- internal/storage: type ChangeKind int
- internal/storage: const ( ChangeInsert ChangeKind = iota; ChangeUpdate; ChangeDelete )
- internal/storage: type Change struct { /* unexported fields */ }
- internal/storage: func (c Change) Kind() ChangeKind
- internal/storage: func (c Change) RID() RID
- internal/storage: func (c Change) Data() RID
- internal/storage: func (c Change) Pages() []PageID
- internal/storage: type Batch struct { /* unexported fields */ }
- internal/storage: func (h *Heap) Begin() (*Batch, error)
- internal/storage: func (b *Batch) PlanInsert(cols []value.Kind, row []value.Value) (Change, error)
- internal/storage: func (b *Batch) Abort()
acceptance:
- WHEN Begin is called on a new heap and three one-INTEGER rows are planned with PlanInsert, the Changes SHALL have Kind() == ChangeInsert, RID() {0,0}, {0,1} and {0,2}, Data() == RID(), and Pages() equal to [0], then len 0, then len 0; NumPages SHALL stay 0
- WHEN the first row planned on a new heap has one TEXT value needing k overflow pages (k = 1 for length 257, k = 2 for 256+OverflowDataSize+1), RID() SHALL be {0,0} and Pages() SHALL have 1+k distinct ids: first 0, then the ids 1..k in some order
- WHEN heaps A and B are built by the same calls (inserts, deletes, updates, spilled values, freed chains), and A then plans a sequence of inserts in one batch while B makes the same Insert calls directly, then each PlanInsert SHALL fail exactly when B's Insert fails, with the same error type. Each successful Change SHALL have RID() equal to the RID B's Insert returned, and the ids in its Pages() that are >= B's NumPages before the call SHALL be exactly the ids from that value up to, but not including, B's NumPages after the call
- WHEN that sequence crosses a capacity limit, the previous line SHALL still hold. The cases: planned rows that fill page 0 until the next one lands on page 1 (RID().Page == 1, and Pages() == [1] when page 1 is new); rows that encode to MaxRowSize-1 and MaxRowSize bytes; a deleted slot on an earlier page reused by one planned insert, and the next planned insert of the same size not getting that slot again; and TEXT values of length 255, 256, 257, 256+OverflowDataSize and 256+OverflowDataSize+1
- WHEN the heap has free pages (from deleting a spilled row) and a planned insert needs a new slotted page, its RID().Page and Pages()[0] SHALL be the lowest free page id. WHEN F pages are free and planned inserts need F overflow pages in total, every id in their Pages() SHALL be < NumPages and no id SHALL appear in two Changes; the next page any planned insert needs SHALL be NumPages, and the one after that NumPages+1
- WHEN a batch on a heap with no free pages plans inserts that need new pages, the ids >= NumPages across all Changes' Pages(), in plan order, SHALL be NumPages, NumPages+1, … with no gap and no repeat, and NumPages SHALL stay unchanged
- WHEN inserts have been planned and the batch is still open, the bytes of every page (read with Fetch) SHALL equal their bytes before Begin. After a FlushFile run before Begin, IsDirty SHALL stay false for every page. Get and Locate on every RID, and Scan, SHALL return what they returned before Begin, and Get and Locate on a planned insert's RID() SHALL return a *dberr.ExecError
- WHEN PlanInsert gets a non-NULL value of the wrong kind, it SHALL return a *dberr.TypeError. WHEN it gets the wrong number of values, a row of MaxRowSize+1 bytes, or a row whose inline part still exceeds MaxRowSize after spilling (16 TEXT columns of 1000 bytes), it SHALL return a *dberr.ExecError. In every case the batch SHALL stay open, and the next PlanInsert SHALL return the same Change it would have returned without the failed call (the RID, and the same Pages())
- WHEN Begin is called on a heap whose batch is open, it SHALL return a *dberr.ExecError, and the open batch's next PlanInsert SHALL be unaffected
- WHEN Insert, Update or Delete is called on a heap whose batch is open, it SHALL return a *dberr.ExecError, no page bytes and no NumPages SHALL change, and the batch's next PlanInsert SHALL be unaffected
- WHEN a batch is aborted, every page's bytes and NumPages SHALL be as they were before Begin. Every later Insert, Update and Delete SHALL return the same results as on a twin that never began the batch, and a new batch planning the same inserts SHALL get Changes with the same Kind, RID, Data and Pages
- WHEN PlanInsert is called on an aborted batch, it SHALL return a *dberr.ExecError; WHEN Abort is called a second time, nothing SHALL change; WHEN Begin is called after Abort, it SHALL succeed
- WHEN Begin and Abort run with nothing planned on a 0-page heap, NumPages SHALL stay 0, and the first Insert afterwards SHALL return RID{0, 0} with NumPages 1
- WHEN the caller changes the slice Pages() returned, a later Pages() call on the same Change SHALL return the original ids
- WHEN any Begin, PlanInsert or Abort returns, success or error, and after every Get, Locate, Next or Close while a batch is open, Pinned SHALL be 0
- WHEN a seeded random run of at least 2000 operations alternates batches of 1–50 planned inserts with runs of direct Inserts, Updates and Deletes (TEXT lengths 0 to 256+3*OverflowDataSize, including failing calls), all made on heap A and twin B, then for each batch: A begins, plans the inserts and checks each Change against B's direct Inserts by the rules above; A aborts and makes the same Inserts directly. After every batch, A and B SHALL agree on every Get, Locate, Scan and NumPages
acceptance command: go test -race -count=1 ./internal/storage
out of scope:
- PlanUpdate and PlanDelete (Step 17)
- Commit and Apply (Step 18); the Change's byte encoding (Step 19)
- The WAL, LSNs, CRCs and COMMIT records (Phase 7, D-28); the executor's in-memory log (Phase 4)
- Using a batch after OpenHeap reopens its file, or after DropFile (undefined; reservations are never persisted)
- Concurrent writers (D-41: one writer per statement); no race test with an open batch is required
- Which free page an overflow chain takes; tests SHALL compare overflow page ids only as sets and counts (Step 14)
fix budget: 3
models: default

## Step 17: Heap change planning for updates and deletes, seeing earlier planned changes
status: done
depends: 16
decisions: D-09, D-15, D-16, D-17, D-22, D-28, D-46
mode: single
goal: Let a batch plan updates and deletes by RID, placing every planned change as if the batch's earlier changes had already been made.
notes: decided 2026-12-06 (sequential planning, now in full): each planned change is placed exactly where the same direct call would place it if every earlier change in the batch had been made directly. A planned delete's slots, the bytes a planned update frees on a page (a shrink, or a forward that leaves a stub), a forwarded row's old data slot, and the overflow pages a planned update or delete drops are all usable by later changes in the same batch. Within a batch this reuses only data slots and overflow pages, which are never indexed. A home slot is reused only by an insert after a delete, which no D-03 statement mixes, and the D-09 apply order removes index entries first anyway (D-17). An update that keeps a spilled value unchanged keeps its chain, as in Step 13, and the chain is not in Pages(). Decided 2026-12-06 (one change per RID): PlanUpdate and PlanDelete accept only rows that existed before Begin, and each RID is the target of at most one change per batch. A RID that is the RID() of an earlier Change in the batch (an update, a delete, or an insert, including one that reused a slot a planned delete freed) returns a *dberr.ExecError. D-09 collects target RIDs once. A second change to the same row would need the first one's row image, which D-09 forbids buffering. This rule also lets the executor Get the old row before applying each change, for index upkeep. For a delete, Data() == RID() and Pages() is empty. Step 16's rules on visibility, failed plans, Abort and blocked direct calls apply unchanged.
files: internal/storage/batch.go, internal/storage/heap.go, internal/storage/heap_update.go, internal/storage/heap_delete.go, internal/storage/overflow.go
interface:
- internal/storage: func (b *Batch) PlanUpdate(cols []value.Kind, rid RID, row []value.Value) (Change, error)
- internal/storage: func (b *Batch) PlanDelete(rid RID) (Change, error)
acceptance:
- WHEN PlanUpdate or PlanDelete succeeds, the Change SHALL have Kind() ChangeUpdate or ChangeDelete and RID() == rid; a delete's Change SHALL have Data() == rid and Pages() of len 0
- WHEN heaps A and B are built by the same calls, and A then plans a mixed sequence of inserts, updates and deletes in one batch while B makes the same calls directly, then each plan SHALL fail exactly when B's call fails, with the same error type. For each successful Change: an insert's RID() SHALL equal the RID B's Insert returned; for an insert or update, Data() SHALL equal B.Locate(RID()) right after B's call; and the ids in Pages() that are >= B's NumPages before the call SHALL be exactly the ids from that value up to, but not including, B's NumPages after the call
- WHEN that mixed sequence crosses a capacity limit, the previous line SHALL still hold. The cases: an update to exactly the largest size that stays home, on a page where earlier planned inserts reserved part of the space, and to one byte more (it forwards); an update to MaxRowSize bytes on a packed page (it forwards); a forwarded row updated so that it returns home, stays on its data page, or moves to a new data slot; a one-column TEXT NULL row (smaller than a stub) on a packed page updated to 200 bytes; spilled values of length 256, 257, 256+OverflowDataSize and 256+OverflowDataSize+1; and an update that keeps an unchanged spilled value
- WHEN a batch on a one-page heap plans PlanDelete of the row in slot s and then PlanInsert of a row of the same size, the insert's RID() SHALL be {0, s} and its Pages() SHALL be empty
- WHEN a batch plans PlanDelete of a row whose value used k overflow pages and then PlanInsert of a row needing k overflow pages, all k ids in the insert's Pages() SHALL be < NumPages; WHEN the row needs k+1, exactly one id SHALL be >= NumPages, and it SHALL equal NumPages
- WHEN a batch plans an update that moves a forwarded row back home, and then an update that forwards another row, the second row's Data() SHALL equal B.Locate for the same direct calls, including when that is the first row's old data slot
- WHEN a batch plans an update that drops a spilled value of k pages (replacing it with a value of at most 256 bytes) and then an insert needing k overflow pages, the insert's Pages() SHALL all be < NumPages
- WHEN Scan runs and, for each row it returns, PlanUpdate grows that row enough to forward it, the scan SHALL return every original row exactly once, at its RID with its original values, and then end
- WHEN updates and deletes have been planned and the batch is still open, the bytes of every page, NumPages, and every Get, Locate and Scan result SHALL be as before Begin, and IsDirty SHALL stay false for every page after a FlushFile run before Begin
- WHEN PlanUpdate gets a non-NULL value of the wrong kind (*dberr.TypeError), the wrong number of values, a row of MaxRowSize+1 bytes, or an inline part over MaxRowSize after spilling (*dberr.ExecError); or when PlanUpdate or PlanDelete names a deleted RID, a page >= NumPages, a slot >= the page's slot count, a forwarded row's data slot, or RID{p, 0} for an overflow or free page p (*dberr.ExecError), the batch SHALL stay open and the next plan SHALL return the same Change it would have returned without the failed call
- WHEN PlanUpdate or PlanDelete names a RID that is the RID() of an earlier Change in the same batch (an update, a delete, an insert, or an insert that reused a slot freed by an earlier planned delete), it SHALL return a *dberr.ExecError and reserve nothing; a plan naming a different existing row SHALL still succeed
- WHEN PlanUpdate or PlanDelete names the old data slot of a forwarded row whose planned update moved it home, or a slot freed by an earlier planned delete, it SHALL return a *dberr.ExecError
- WHEN PlanUpdate or PlanDelete is called on an aborted batch, it SHALL return a *dberr.ExecError. WHEN a batch of updates and deletes is aborted, every page's bytes and NumPages SHALL be as before Begin, and later direct calls SHALL return the same results as on a twin that never began the batch
- WHEN rows inserted with cols [INTEGER, TEXT] are planned for update after AddColumn(c BOOLEAN), with three values and the new kinds, the plan SHALL succeed with the same Data() as B's direct Update; WHEN the new kinds are used with only two values, it SHALL return a *dberr.ExecError
- WHEN any PlanUpdate or PlanDelete returns, success or error, Pinned SHALL be 0
- WHEN a seeded random sequence of at least 3000 inserts, updates and deletes runs in batches of 1–50 calls (TEXT lengths 0 to 256+3*OverflowDataSize, including failing calls; updates and deletes name only rows that existed before their batch, each at most once), then for each batch: heap A begins, plans the calls and checks each Change against twin B's direct calls by the rules above; A aborts and makes the same calls directly. After every batch, A and B SHALL agree on every Get, Locate, Scan and NumPages
acceptance command: go test -race -count=1 ./internal/storage
out of scope:
- Commit and Apply (Step 18); the byte encoding (Step 19)
- Index maintenance and reading the old row before applying (Phase 4/6)
- Two changes to one row in a batch (rejected above; never needed by D-09)
- Which free page an overflow chain takes; tests SHALL compare overflow page ids only as sets and counts (Step 14)
- The WAL and pageLSN (Phase 7, D-28)
fix budget: 5
models: default

## Step 18: Applying a planned change at its reserved slots and pages, so the WAL can replay it
status: done
depends: 17
decisions: D-09, D-28, D-16, D-17, D-22, D-40, D-46
mode: single
goal: Make each committed Change at exactly its planned slots and pages, using only what the Change carries, so that a heap which never planned it can replay it.
notes: decided 2026-12-06 (lifecycle): Commit ends planning. It drops the batch's reservations, and the heap then expects n Applies, where n is the number of successful plans. A heap "has a batch" while a batch is open (begun, not committed, not aborted) or committed with Applies still pending (fewer than n have succeeded). While it has a batch, Begin, Insert, Update and Delete return a *dberr.ExecError. An Apply while a batch is open returns a *dberr.ExecError. An Apply while a committed batch has Applies pending counts toward n. **Replay mode** is an Apply call when the heap has no batch: none open, and none committed with Applies still pending. Get, Locate and Scan see each change as soon as it is applied. Decided 2026-12-06: Apply is a Heap method that uses only the Change and the pages. Each page it writes gets content computed from the Change alone, never from reservations and never by reading another page to decide what to write. So Apply is one code path for statements and for replay (D-09), and Phase 7 can gate each page by its pageLSN (D-28). Decided 2026-12-06 (idempotence before pageLSN): in replay mode, applying the Change that was just applied again leaves the heap unchanged ("set" semantics). Decided 2026-12-06: Apply checks every page it needs before writing any, and on error nothing changes. An out-of-order Apply that can be detected (it needs a page id > NumPages, or inserts at a slot > the page's slot count) returns a *dberr.ExecError; other orders are undefined until Phase 7. Apply keeps the in-memory free-page list in step: pages it takes leave the list, and pages it frees join it (D-40), so later allocations match a heap that made the calls directly. A Change carries what a D-28 record needs: the kind, the home RID, the inline cell, the data slot when the row is forwarded, the slot to clear when its data moves or returns home, each new chain's page ids and tail bytes, the ids of the pages it frees, and the pages it allocates. Decided 2026-12-06 (direct calls stay): Insert, Update and Delete keep their behaviour exactly, and no existing test changes. Implementing each as a one-change batch (Begin, plan, Commit, Apply) is recommended but is the implementer's choice. Abort after Commit does nothing (Step 16: Abort is idempotent).
files: internal/storage/apply.go, internal/storage/batch.go, internal/storage/heap.go, internal/storage/heap_update.go, internal/storage/heap_delete.go, internal/storage/overflow.go
interface:
- internal/storage: func (b *Batch) Commit() error
- internal/storage: func (h *Heap) Apply(c Change) error
acceptance:
- WHEN a batch has been planned and committed, the bytes of every page, NumPages, and every Get, Locate and Scan result SHALL be unchanged until the first Apply
- WHEN heap A applies its committed Changes in plan order while twin B makes the same calls directly, then after A's i-th Apply every Get, Locate and Scan result and NumPages SHALL equal B's after its i-th call, for i from 1 to the last. For each insert or update, Get(c.RID()) SHALL return the planned row and Locate(c.RID()) SHALL equal c.Data(); after a delete, Get(c.RID()) SHALL return a *dberr.ExecError
- WHEN a batch has been fully applied, NumPages SHALL equal its value before Begin plus the number of ids >= that value across all the batch's Changes' Pages()
- WHEN heap C was built by the same calls as A before the batch, never began a batch, and is given A's Change values through Apply alone, in plan order (replay mode), then after each Apply C SHALL agree with A on every Get, Locate, Scan and NumPages. The same SHALL hold when C was reopened with OpenHeap before the first Apply
- WHEN A and C have applied the same batch, the same further direct Inserts, Updates and Deletes on A and C, including inserts that need free pages and new slotted pages, SHALL return the same RIDs and errors, and NumPages SHALL stay equal (the free-page list is kept in step)
- WHEN, in replay mode, the Change that was just applied is applied again, Apply SHALL return nil, every Get, Locate, Scan and NumPages result SHALL be unchanged, and later direct calls SHALL return the same RIDs and NumPages as on a twin that applied it once. This holds for an insert, an in-place update, a forwarding update with a new chain, an update returning home, and a delete of a forwarded spilled row
- WHEN a Change needs a new page whose id is > NumPages (because the earlier Change that allocates page NumPages hasn't been applied), or inserts at a slot > its page's slot count, Apply SHALL return a *dberr.ExecError, every page's bytes and NumPages SHALL be unchanged, and applying the missing Change first and then this one SHALL succeed
- WHEN a Change puts a cell into a deleted slot or the next new slot of a page that lacks room for it (because the earlier Change that frees that room, a delete or a shrinking update, hasn't been applied), Apply SHALL return a *dberr.ExecError, every page's bytes and NumPages SHALL be unchanged, and applying the missing Change first and then this one SHALL succeed (decided 2026-12-06: a detectable out-of-order Apply never writes a cell that doesn't fit)
- WHEN a Change deletes or clears a slot that doesn't exist yet (slot >= its page's slot count, because the Change that creates it hasn't been applied), for example a Delete applied before its row's Insert, or an update that returns a row home applied before the forwarding update that created its data slot, Apply SHALL return a *dberr.ExecError, every page's bytes and NumPages SHALL be unchanged, the Apply SHALL NOT count toward the n Applies a committed batch expects, and applying the missing Change first and then this one SHALL succeed (decided 2026-12-06: every out-of-order Apply that refers to a page or slot that doesn't exist yet, or puts a cell where there is no room, is detectable and writes nothing)
- WHEN Apply is called while a batch is open (begun, not committed or aborted), it SHALL return a *dberr.ExecError, nothing SHALL change, and the batch SHALL stay usable
- WHEN Commit is called on a batch that is already committed or aborted, it SHALL return a *dberr.ExecError; WHEN Abort is called after Commit, nothing SHALL change and the batch's Changes SHALL still apply
- WHEN a batch with n successful plans is committed, Begin, Insert, Update and Delete SHALL return a *dberr.ExecError and change nothing until the n-th Apply has succeeded, and SHALL work after it. WHEN n is 0 (nothing planned, or only failed plans), they SHALL work immediately after Commit
- WHEN an Apply fails while a committed batch has Applies pending, it SHALL NOT count toward n
- WHEN FlushFile runs after Commit and a Change is then applied, IsDirty SHALL be true for RID().Page, for Data().Page, for the page of any slot the change clears, for every page in Pages(), and for every page it frees
- WHEN any Insert, Update or Delete runs, success or error, its result and the heap afterwards (Get, Locate, Scan, NumPages, and the RIDs of later Inserts) SHALL equal those of a twin that does Begin, the matching plan, Commit and Apply. Every earlier storage test SHALL pass unchanged
- WHEN any Commit or Apply returns, success or error, Pinned SHALL be 0
- WHEN a seeded random sequence of at least 3000 inserts, updates and deletes runs in batches of 1–50 calls (TEXT lengths 0 to 256+3*OverflowDataSize, with failing plans, and about one batch in ten aborted instead of committed), and the committed batches are applied on A, made directly on B, and replayed on C from A's Change values in replay mode (with C reopened with OpenHeap every few batches), then after every batch A, B and C SHALL agree on every Get, Locate, Scan and NumPages
- WHEN, after that random sequence, every row of A is deleted through a batch, and S is the number of pages that load as slotted pages and F = NumPages - S, inserting spilled rows needing exactly F overflow pages in total SHALL leave NumPages unchanged, and one more overflow page SHALL grow it by exactly 1 (no page is leaked or shared)
acceptance command: go test -race -count=1 ./internal/storage
out of scope:
- Encoding a Change as bytes (Step 19)
- The WAL itself: record framing, LSN, CRC, COMMIT records, fsync and truncation (Phase 7, D-28/D-29); the in-memory log (Phase 4)
- pageLSN gating, and replay onto pages that hold a later state than the Change expects (Phase 7). Tests SHALL NOT apply a Change after a later one, except the three missing-predecessor lines above
- Applying Changes from an aborted batch, another batch's Changes interleaved, or a Change on a heap other than its own or an identically built twin (undefined)
- Updating indexes as each change is applied (Phase 4/6, D-09 step 4)
- Recovery after an Apply fails mid-batch: the heap stays waiting for Applies (Phase 7 restarts and replays)
fix budget: 4
models: default

## Step 19: Encoding a Change as bytes for the log
status: done
depends: 18
decisions: D-09, D-28, D-22, D-21, D-46
mode: single
goal: Turn a Change into self-contained bytes, and back, so that the log can store it and a heap can replay it.
notes: decided 2026-12-06: the encoding is defined now, so that Phase 4's in-memory log stores the same bytes Track A will write (D-09: "the same code path"). It carries everything Step 18 lists for a Change, including the full tail bytes of every new overflow chain (D-28: "including any forwarding or overflow pages"). A kept chain is referenced, not copied. It carries no table, LSN or CRC, because Phase 7's WAL record wraps those. Little-endian throughout (D-21). The layout is the implementer's choice. Decoding validates lengths and the kind, and never trusts a length beyond the data. Replay mode is as defined in Step 18: an Apply call when the heap has no batch, none open and none committed with Applies still pending.
files: internal/storage/change.go
interface:
- internal/storage: func (c Change) Encode() []byte
- internal/storage: func DecodeChange(data []byte) (Change, error)
acceptance:
- WHEN a Change of each kind (an insert, an insert spilling a value onto a new slotted page, an in-place update, a forwarding update with a new chain, an update that returns home, an update keeping an unchanged spilled value, and deletes of plain and forwarded spilled rows) is encoded and decoded, the result SHALL have the same Kind(), RID(), Data() and Pages()
- WHEN heap A applies DecodeChange(c.Encode()) in place of each committed c, and heap C, built by the same calls, applies the same decoded Changes in replay mode, every Get, Locate, Scan and NumPages result on both SHALL equal those of a twin that applied the original Changes
- WHEN a decoded Change is encoded again, the bytes SHALL equal the original encoding; WHEN Encode is called twice on one Change, it SHALL return identical bytes
- WHEN the caller changes the bytes Encode returned, the Change SHALL be unaffected: a second Encode SHALL return the original bytes, and applying the Change SHALL give the planned result. WHEN the caller changes the input of DecodeChange after decoding, the decoded Change SHALL be unaffected
- WHEN an insert of a row with a 1 MiB TEXT value is encoded, decoded and applied in replay mode on a twin, Get SHALL return the value byte for byte, and len(Encode()) SHALL be at least the value's length minus InlineTextSize (the tail travels in the bytes)
- WHEN DecodeChange gets nil, any proper prefix of a valid encoding (every length from 0 to len-1, for an insert, a forwarding update with a new chain, and a delete of a forwarded spilled row), or a valid encoding plus one trailing byte, it SHALL return a *dberr.ExecError and SHALL NOT panic
- WHEN the byte(s) that hold a valid encoding's kind are set to a value that isn't ChangeInsert, ChangeUpdate or ChangeDelete, DecodeChange SHALL return a *dberr.ExecError
- WHEN DecodeChange gets 10000 seeded random byte strings of lengths 0–512, it SHALL return either a Change or a *dberr.ExecError, and SHALL NOT panic
- WHEN Encode or DecodeChange returns, Pinned SHALL be unchanged
- WHEN a seeded random sequence of at least 2000 inserts, updates and deletes runs in batches of 1–50 calls (TEXT lengths 0 to 256+3*OverflowDataSize, including failing and aborted batches), and heap C replays each committed batch in replay mode from DecodeChange(c.Encode()) (reopened with OpenHeap every few batches), then after every batch C SHALL agree with A (which applied the original Changes) on every Get, Locate, Scan and NumPages
acceptance command: go test -race -count=1 ./internal/storage
out of scope:
- WAL record framing, LSN, CRC and the table id (Phase 7, D-28); the in-memory log (Phase 4)
- Detecting corruption inside a well-formed encoding (the D-28 record CRC covers it in Phase 7)
- Compatibility between encoding versions (none planned before Phase 7)
fix budget: 3
models: default

## Step 20: Tokenizer with positions
status: done
depends: none
decisions: D-44, D-46, D-03, D-06
mode: single
goal: Split SQL text into tokens that each carry their kind, their exact source text and their 1-based line:column.
notes: decided 2026-12-06: positions are 1-based code points with `\n`-only line breaks and EOF just past the end; reserved words are the GRAMMAR §2 keywords plus 23 §5 words. (Positions) Line and Col are 1-based and point at a token's first character. A line ends at each `\n` only. Col counts characters (Unicode code points), and a tab, a `\r` and each invalid UTF-8 byte count as one. So `\r\n` is one line break, and a lone `\r` is a one-column space. Positions are relative to the text passed in. The EOF token sits just past the last character. (Text) Every token's Text is its exact source text. The tokenizer doesn't fold case, decode strings or check integer range; the parser does (Steps 21–22). For an unterminated string, Text runs from the quote to the end of input. (Illegal input) Bad input becomes KindIllegal tokens instead of an error, so that the parser can report it and carry on at the next `;` (GRAMMAR §4: the script continues). A `-` not followed by a digit or another `-` is illegal. A digit run followed by a letter (`5abc`) lexes as Int then Ident, and the parser rejects it. (Reserved words, GRAMMAR §1, case-insensitive) Every keyword in GRAMMAR §2: ADD ALTER AND ASC BETWEEN BIGINT BOOLEAN BTREE BY COLUMN CREATE DELETE DESC DROP EXISTS FALSE FROM HASH IF INDEX INSERT INTEGER INTO IS JOIN NOT NULL ON OR ORDER SELECT SET TABLE TEXT TRUE UPDATE USING VALUES VARCHAR WHERE. Also these GRAMMAR §5 words, so that none of them can be taken for an alias or a name: AS BEGIN CHECK COMMIT CROSS DEFAULT DISTINCT FULL GROUP HAVING IN INNER KEY LEFT LIKE LIMIT NATURAL OFFSET OUTER PRIMARY RIGHT ROLLBACK UNIQUE. `plan` and `exit` are not reserved.
files: internal/tokenizer/tokenizer.go
interface:
- internal/tokenizer: type Kind int
- internal/tokenizer: const ( KindEOF Kind = iota; KindIllegal; KindKeyword; KindIdent; KindInt; KindString; KindSymbol )
- internal/tokenizer: type Token struct { Kind Kind; Text string; Line int; Col int }
- internal/tokenizer: func Tokenize(input string) []Token
acceptance:
- WHEN `SELECT name FROM users WHERE age>=30;` is tokenized, Tokenize SHALL return (Kind, Text, Line:Col) Keyword "SELECT" 1:1, Ident "name" 1:8, Keyword "FROM" 1:13, Ident "users" 1:18, Keyword "WHERE" 1:24, Ident "age" 1:30, Symbol ">=" 1:33, Int "30" 1:35, Symbol ";" 1:37, EOF "" 1:38
- WHEN a word is one of the reserved words in the notes, in any letter case (`select`, `Select`, `nUlL`), it SHALL be one KindKeyword token with Text as written; WHEN a word matches [A-Za-z_][A-Za-z0-9_]* and isn't reserved (`users`, `City_ID`, `_x`, `x1`, `plan`, `exit`, `int`, `bool`), it SHALL be one KindIdent token with Text as written (no folding at this layer)
- WHEN the input holds `=`, `<>`, `<`, `<=`, `>`, `>=`, `(`, `)`, `,`, `.`, `*` or `;`, each SHALL be one KindSymbol token. `<>`, `<=` and `>=` SHALL be one token only when their two characters are adjacent: `< >` and `< =` give two tokens. Adjacent symbols SHALL split by longest match from the left: `=<` → `=` `<`; `<>=` → `<>` `=`; `==` → `=` `=`; `><` → `>` `<`
- WHEN the input holds `5`, `007`, `-5`, `-0`, `-9223372036854775808`, `9223372036854775808` or `99999999999999999999999`, each SHALL be one KindInt token with Text as written (range checks are Step 22's). `a-5` SHALL give Ident "a", Int "-5"; `age=-30` SHALL give Ident, Symbol "=", Int "-30"; `5abc` SHALL give Int "5", Ident "abc"; `5.5` SHALL give Int, Symbol ".", Int
- WHEN `--` appears outside a string (`--5`, `---`, `-- x`), it SHALL start a comment and produce no token. WHEN a `-` is followed by anything other than a digit or `-` (`- 5`, `-a`, a `-` at the end of input), it SHALL be one KindIllegal token "-" at its position, and tokenizing SHALL continue: `- 5` → Illegal "-" 1:1, Int "5" 1:3, EOF
- WHEN the input holds `'abc'`, `''`, `'L''Aquila'`, `''''`, `'é'`, or a string holding `;`, `--` and a newline, each SHALL be one KindString token whose Text is the literal as written, quotes included. A `;` or `--` inside a string SHALL produce no Symbol token and start no comment, and the token after a multi-line string SHALL have the right Line and Col
- WHEN a string is unterminated (`'abc`, `'a''`, `x = 'it''s; y`), Tokenize SHALL return the tokens before it, then one KindIllegal token at the opening quote whose Text runs to the end of input, then EOF. Nothing after the quote, including `;`, SHALL become a token
- WHEN the input holds any of ! + / " @ # $ % ^ & | ~ ? : [ ] { } \ and the backquote, a non-ASCII character outside a string (`é`), a NUL byte or a lone 0xFF byte, each SHALL be one KindIllegal token whose Text is that one character (or byte), and tokenizing SHALL continue. `a != 1` → Ident, Illegal "!", Symbol "=", Int; `/* x */` → Illegal "/", Symbol "*", Ident "x", Symbol "*", Illegal "/"
- WHEN the input is "", " \t\r\n", "-- only a comment", "-- a\n-- ; 'x\n" or a comment holding non-ASCII text ("-- § —"), Tokenize SHALL return exactly one token, EOF. Spaces, tabs, `\r` and `\n` SHALL separate tokens and produce none; a comment SHALL run to the next `\n` or the end of input
- WHEN positions are checked (rule in the notes), then: in `'é' !` the `!` SHALL be at 1:5; in "\tx" x at 1:2; in "a\r\nb" b at 2:1; in "a\rb" b at 1:3; in "'a\nb' c" c at 2:4
- WHEN any input is tokenized, the last token SHALL be KindEOF with Text "", and no other token SHALL be KindEOF. Its position SHALL be just past the last character: "" → 1:1, "a" → 1:2, "a\n" → 2:1, "a\r\n" → 2:1, "ab -- c" → 1:8, "'x\ny" → 2:2
- WHEN Tokenize gets 10000 seeded random strings (length 0–200, mixing SQL words, the symbols above, quotes, `-`, newlines, tabs, non-ASCII and random bytes), it SHALL NOT panic. Every non-EOF token's Text SHALL be non-empty and equal the input's text starting at its Line:Col. Tokens SHALL come in increasing position order, with only whitespace and comments between them
acceptance command: go test ./internal/tokenizer
out of scope:
- Case folding, string decoding and integer range checks (Steps 21–22, in the parser)
- Splitting statements and ParseErrors (Step 21)
- Recognising `.plan` / `.exit` (Step 28; here `.plan` is Symbol "." then Ident "plan")
fix budget: 3
models: default

## Step 21: Script splitting into per-statement results, with DROP TABLE
status: done
depends: 1, 20
decisions: D-44, D-46, D-06, D-07, D-03
mode: single
goal: Turn a script into one parse result per statement, with DROP TABLE [IF EXISTS] as the first statement form.
notes: decided 2026-12-06: positions are script-relative, AST nodes are position-free values in internal/ast, an empty statement is a ParseError, an unterminated statement is reported at its first token, and recovery resumes after the next `;`. (Positions) Positions are relative to src (script-relative), not to the statement. In script mode the CLI passes the whole file, so errors report script lines; the interactive REPL passes one buffer at a time, so its positions are relative to that buffer (Phase 4). The REPL can tell a buffer is complete when Tokenize's last non-EOF token is Symbol `;`; an unterminated string never is. (AST) Nodes live in their own package, internal/ast, so the Phase 4 analyzer doesn't import the parser. They are values with unexported marker methods (sealed, D-07), carry no positions (only ParseError has line:col, D-46), hold literals as value.Value (D-05), and hold names folded to lowercase (GRAMMAR §1). ParseScript is pure: it never stops at `.exit;` (the CLI does, in Phase 4). (Recovery) After an error at token k, parsing resumes after the first `;` token at or after k. A `;` inside a string or comment is not a token, so it never counts. (Unterminated) If the input ends before a statement's `;`, and no earlier error occurred in that statement, its Result is a ParseError at the statement's first token, whose Msg contains "unterminated". (Empty statement) A `;` with nothing but whitespace or comments since the previous `;` (or the start) is a ParseError at that `;`, because GRAMMAR §2's script = { statement ";" } has no empty statement. (Count) So len(results) == the number of Symbol ";" tokens from Tokenize, plus 1 if any non-EOF token follows the last one. (Messages) For an unexpected keyword, identifier, number, symbol or illegal character, Msg contains its text as written; A character that is not printable (unicode.IsPrint is false, e.g. NUL) or a byte that is not valid UTF-8 may appear escaped in Msg, the way Go's %q writes it (decided 2026-12-06). for an unterminated string or statement, Msg contains "unterminated"; any other wording is pinned by Phase 4 golden files.
files: internal/ast/ast.go, internal/parser/parser.go
interface:
- internal/ast: type Statement interface { stmtNode() }
- internal/ast: type DropTable struct { Name string; IfExists bool }
- internal/parser: type Result struct { Stmt ast.Statement; Err error }
- internal/parser: func ParseScript(src string) []Result
acceptance:
- WHEN ParseScript gets `DROP TABLE users;`, it SHALL return one Result with Stmt == ast.DropTable{Name: "users"} and Err nil; WHEN it gets `drop table if exists Users;`, Stmt SHALL == ast.DropTable{Name: "users", IfExists: true}
- WHEN src is "", only whitespace, or only comments (including "-- DROP TABLE a;\n"), ParseScript SHALL return a slice of len 0
- WHEN src holds several statements, ParseScript SHALL return one Result per statement in source order. A statement SHALL be able to span lines ("DROP\nTABLE\n  t\n;"), a `;` inside a comment SHALL NOT end it ("DROP TABLE -- ;\n t;" → one DropTable t), and whitespace and comments after the last `;` SHALL add no Result
- WHEN a Result fails, Stmt SHALL be nil and errors.As SHALL find a *dberr.ParseError in Err; WHEN it succeeds, Err SHALL be nil
- WHEN a DROP statement breaks GRAMMAR §2 or §5, the ParseError SHALL be at the offending token: `DROP TABLE;` 1:11, `DROP TABLE a b;` 1:14, `DROP TABLE IF a;` 1:15, `DROP TABLE IF EXISTS;` 1:21, `DROP TABLE a, b;` 1:13, `DROP TABLE select;` 1:12 (reserved word), `DROP TABLE 'a';` 1:12, `DROP INDEX i;` 1:6, `DROP t;` 1:6. WHEN a statement starts with a word that begins no statement (`SELET * FROM users;`, `FOO;`, `5;`), the error SHALL be at 1:1, and Msg SHALL contain the token as written ("SELET")
- WHEN a statement fails, the following statements SHALL still be parsed: `DROP TABLE; DROP TABLE b;` → [ParseError 1:11, DropTable b]; `DROP TABLE a b c; DROP TABLE d;` → [ParseError 1:14, DropTable d]
- WHEN a statement holds an illegal token, the ParseError SHALL be at it: `DROP TABLE a!; DROP TABLE b;` → [ParseError 1:13, DropTable b]. WHEN a string is unterminated, `DROP TABLE 'a; DROP TABLE b;` SHALL give exactly one Result, a ParseError at 1:12 whose Msg contains "unterminated"
- WHEN the input ends before a statement's `;` with no earlier error in it, the Result SHALL be a ParseError at the statement's first token, whose Msg contains "unterminated": `DROP TABLE a; DROP TABLE b` → [DropTable a, ParseError 1:15]; `DROP TABLE` → 1:1; "\n\n  DROP TABLE a -- none\n" → 3:3. WHEN an earlier error occurred in it, that error SHALL be the only Result for it: `DROP TABLE a b` → one ParseError at 1:14
- WHEN a statement is empty, the Result SHALL be a ParseError at its `;`: `;` → 1:1; `DROP TABLE a;;` → [DropTable a, ParseError 1:14]; "DROP TABLE a; -- c\n ;" → [DropTable a, ParseError 2:2]
- WHEN an error is on a later line, its position SHALL be script-relative: "DROP TABLE a;\n\n\tDROP TABLE b c;" → [DropTable a, ParseError 3:15]
- WHEN ParseScript gets 10000 seeded random strings built from DROP/TABLE/IF/EXISTS, other reserved words, identifiers, `;`, quotes, `--` comments, newlines and random bytes, it SHALL NOT panic. Each Result SHALL have exactly one of Stmt and Err non-nil, and len(results) SHALL equal the count rule in the notes
acceptance command: go test ./internal/parser
out of scope:
- Every other statement form (Steps 23–28). Tests SHALL NOT assert any outcome for statements starting with SELECT, INSERT, UPDATE, DELETE, CREATE, ALTER or `.`, because later steps change it; fuzz tests may contain them but assert only the invariants
- Message wording beyond the notes (Phase 4 golden files)
- DROP TABLE IF EXISTS semantics, execution and stopping at `.exit;` (Phase 4)
fix budget: 3
models: default

## Step 22: Expressions by Pratt parsing
status: done
depends: 21
decisions: D-06, D-07, D-03, D-05, D-46
mode: single
goal: Parse WHERE/ON expressions into sealed AST expression nodes with GRAMMAR §2 precedence, using binding powers.
notes: ParseExpr parses the whole of src as one expression: nothing may follow it, not even `;`. Its positions are relative to src, and an expression cut short by the end of input is a ParseError at the EOF position (Step 20). Inside ParseScript, Step 21's unterminated-statement rule applies instead. Comparisons, IS [NOT] NULL and BETWEEN are non-associative (GRAMMAR §2 predicate), and AND/OR are left-associative. There is no Paren node, because parentheses only shape the tree. Literal values are built with value.Int/Text/Bool/Null, with no stray fields. ast.Expr is sealed (D-07).
files: internal/ast/expr.go, internal/parser/expr.go
interface:
- internal/ast: type Expr interface { exprNode() }
- internal/ast: type ColumnRef struct { Table string; Column string }
- internal/ast: type Literal struct { Value value.Value }
- internal/ast: type CmpOp int
- internal/ast: const ( OpEq CmpOp = iota; OpNe; OpLt; OpLe; OpGt; OpGe )
- internal/ast: type Compare struct { Op CmpOp; Left Expr; Right Expr }
- internal/ast: type And struct { Left Expr; Right Expr }
- internal/ast: type Or struct { Left Expr; Right Expr }
- internal/ast: type IsNull struct { Expr Expr; Not bool }
- internal/ast: type Between struct { Expr Expr; Low Expr; High Expr }
- internal/parser: func ParseExpr(src string) (ast.Expr, error)
acceptance:
- WHEN ParseExpr gets `age`, it SHALL return ColumnRef{Column: "age"}; `U.City_ID` and `u . city_id` SHALL give ColumnRef{Table: "u", Column: "city_id"}. `5`, `-5`, `'x'`, `TRUE`, `false` and `NULL` SHALL give a Literal whose Value == value.Int(5), Int(-5), Text("x"), Bool(true), Bool(false) and Null()
- WHEN an integer literal is 9223372036854775807 or -9223372036854775808, it SHALL give Int(math.MaxInt64) or Int(math.MinInt64); WHEN it is 9223372036854775808, -9223372036854775809 or 99999999999999999999, ParseExpr SHALL return a *dberr.ParseError at 1:1 (the literal's first character, including `-`); `007` SHALL give Int(7) and `-0` Int(0)
- WHEN a string literal is decoded, `'L''Aquila'` SHALL give Text("L'Aquila"), `''` Text("") and `''''` Text("'"); a string holding `;`, `--`, a newline, `é` and a 0xFF byte SHALL give exactly the bytes between its quotes
- WHEN ParseExpr gets `a = 1`, `a <> 1`, `a < 1`, `a <= 1`, `a > 1` or `a >= 1`, it SHALL return Compare with OpEq, OpNe, OpLt, OpLe, OpGt or OpGe, Left ColumnRef a and Right Literal 1. Any operand SHALL be allowed on either side (`1 = a`, `NULL = NULL`, `a = b`, `'x' < u.name`), and no whitespace is needed: `age=-30` → Compare{OpEq, age, Int(-30)}
- WHEN ParseExpr gets `a IS NULL`, it SHALL return IsNull{Expr: a, Not: false}; `a is not null` SHALL give Not: true, and `NULL IS NULL` SHALL give IsNull{Literal Null, false}
- WHEN ParseExpr gets `a BETWEEN 1 AND 2`, it SHALL return Between{a, 1, 2}; `a BETWEEN -5 AND b.c` and `a BETWEEN (1) AND (2)` SHALL parse; `a BETWEEN 1 AND 2 AND b = 3` SHALL give And{Between{a,1,2}, Compare(b = 3)}
- WHEN precedence applies (GRAMMAR §2), then: `a = 40 OR a = 30 AND b = 10` SHALL give Or{a=40, And{a=30, b=10}}; `(a = 40 OR a = 30) AND b = 10` SHALL give And{Or{a=40, a=30}, b=10}; `a OR b AND c OR d` SHALL give Or{Or{a, And{b, c}}, d}; `a AND b AND c` SHALL give And{And{a,b},c}; `a OR b OR c` SHALL give Or{Or{a,b},c}; `x IS NULL AND y BETWEEN 1 AND 2 OR z` SHALL give Or{And{IsNull x, Between y}, z}
- WHEN an expression has parentheses, `((a))` SHALL give ColumnRef a; `(a) = (1)` SHALL give Compare(a, 1); `(a = 1) = TRUE` SHALL give Compare{OpEq, Compare(a = 1), TRUE}
- WHEN a comparison, IS or BETWEEN follows a complete predicate, ParseExpr SHALL return a ParseError at the second operator: `a = b = c` 1:7, `a < b < c` 1:7, `a IS NULL IS NULL` 1:11, `a = b IS NULL` 1:7, `a IS NULL = TRUE` 1:11, `a BETWEEN 1 AND 2 BETWEEN 3 AND 4` 1:19, `a BETWEEN 1 AND 2 = 3` 1:19
- WHEN src holds a construct GRAMMAR §1/§5 rejects, ParseExpr SHALL return a ParseError at it: `NOT a` 1:1, `a NOT BETWEEN 1 AND 2` 1:3, `a IS NOT 5` 1:10, `a != 1` 1:3, `a + 1` 1:3, `a - 1` 1:3, `a = -b` 1:5, `a LIKE 'x'` 1:3, `a IN (1)` 1:3, `a.b.c` 1:4, `a.*` 1:3, `*` 1:1, `count(a)` 1:6, `a BETWEEN 1 OR 2` 1:13, `a = 1;` 1:6, `a = 1 b` 1:7, `a = select` 1:5, `"a" = 1` 1:1
- WHEN src ends early, the ParseError SHALL be at the EOF position: "" 1:1, "   " 1:4, "-- c" 1:5, `a =` 1:4, `a AND` 1:6, `(a = 1` 1:7, `a BETWEEN 1` 1:12, `a BETWEEN 1 AND` 1:16, `a IS` 1:5, `a IS NOT` 1:9. `()` SHALL fail at 1:2 and `a = 1)` at 1:6, and `'abc` SHALL fail at 1:1 with Msg containing "unterminated"
- WHEN ParseExpr gets `a = 1` inside 1000 nested pairs of parentheses, it SHALL return Compare(a = 1); WHEN it gets 10000 comparisons joined by OR, it SHALL return a left-deep Or chain, without panicking
acceptance command: go test ./internal/parser
out of scope:
- Statements that contain expressions (Steps 23, 25)
- Type checking (`a = 'x'`, a non-BOOLEAN WHERE) and evaluation (Phase 4)
fix budget: 3
models: default

## Step 23: SELECT with joins, WHERE and ORDER BY
status: done
depends: 22
decisions: D-03, D-06, D-07, D-46
mode: single
goal: Parse every SELECT form in GRAMMAR §2 into an ast.Select.
notes: Absent clauses give Columns/Joins/OrderBy of len 0 (tests SHALL NOT distinguish nil from empty) and Where == nil. Star is true only for `SELECT *`. An alias is any non-reserved identifier, never AS. Reserving the join words (Step 20) is what stops `FROM a LEFT JOIN b` from silently parsing as alias "left" with an inner join. Inside ParseScript, an expression cut short by the end of input follows Step 21's unterminated rule.
files: internal/ast/select.go, internal/parser/select.go, internal/parser/parser.go
interface:
- internal/ast: type Select struct { Star bool; Columns []ColumnRef; From TableRef; Joins []Join; Where Expr; OrderBy []OrderItem }
- internal/ast: type TableRef struct { Name string; Alias string }
- internal/ast: type Join struct { Table TableRef; On Expr }
- internal/ast: type OrderItem struct { Column ColumnRef; Desc bool }
acceptance:
- WHEN ParseScript gets `SELECT * FROM users;`, Stmt SHALL be Select{Star: true, From: TableRef{Name: "users"}}, with Columns, Joins and OrderBy of len 0 and Where nil
- WHEN the select list names columns, `SELECT age, name FROM users;` SHALL give Star false and Columns [age, name] in order; `SELECT U.Name, c.NAME FROM Users U;` SHALL give Columns [{u, name}, {c, name}] and From {users, u}
- WHEN a SELECT has WHERE, Where SHALL equal ParseExpr of the same expression text. This SHALL hold for each WHERE in battery lines 71–102 and 159
- WHEN a SELECT has joins, `SELECT u.name, c.name FROM users u JOIN cities c ON u.city_id = c.id;` SHALL give From {users, u} and Joins [{Table {cities, c}, On Compare(u.city_id = c.id)}]; battery lines 139–142 SHALL give two Joins in source order plus Where; battery lines 119–120 SHALL give TableRefs with Alias ""
- WHEN a SELECT has ORDER BY, `ORDER BY id` SHALL give [{id, false}]; `ORDER BY a ASC, u.b DESC, c` SHALL give [{a, false}, {{u, b}, true}, {c, false}]; battery line 102 SHALL give both Where and OrderBy
- WHEN clauses come out of order, the ParseError SHALL be at the misplaced keyword: `SELECT * FROM t ORDER BY a WHERE a = 1;` at WHERE, and `SELECT * FROM t WHERE a = 1 JOIN u ON x = y;` at JOIN
- WHEN a FROM or JOIN table is followed by LEFT, RIGHT, FULL, CROSS, NATURAL, INNER or OUTER, with or without an alias (`FROM users LEFT JOIN cities ON …`, `FROM users u INNER JOIN cities c ON …`), or by AS (`FROM users AS u`, `JOIN cities AS c ON …`), ParseScript SHALL return a ParseError at that keyword, never an alias
- WHEN the select list breaks GRAMMAR §5, the ParseError SHALL be at the offending token: `SELECT FROM t;` (FROM), `SELECT 1 FROM t;` (1), `SELECT 'x' FROM t;`, `SELECT NULL FROM t;`, `SELECT t.* FROM t;` (*), `SELECT *, a FROM t;` (,), `SELECT a, * FROM t;` (*), `SELECT a, FROM t;` (FROM), `SELECT (a) FROM t;` ((), `SELECT a AS b FROM t;` (AS), `SELECT a b FROM t;` (b), `SELECT count(*) FROM t;` ((), `SELECT DISTINCT a FROM t;` (DISTINCT), `SELECT a = 1 FROM t;` (=)
- WHEN FROM or JOIN is malformed, the ParseError SHALL be at the offending token: `SELECT * FROM a, b;` (,), `SELECT *;` (;), `SELECT * FROM;` (;), `SELECT * FROM (SELECT * FROM t);` ((), `… JOIN cities;` (;), `… JOIN cities ON;` (;), `… JOIN cities c USING (id);` (USING), `SELECT * FROM users u v;` (v), `SELECT * FROM select;` (select)
- WHEN WHERE or ORDER BY is malformed or followed by an out-of-scope clause, the ParseError SHALL be at the offending token: `WHERE;`, `ORDER BY;`, `ORDER a`, `ORDER BY a,;`, `ORDER BY 1;`, `ORDER BY a NULLS FIRST;` (NULLS), `ORDER BY a DESC DESC;`, `GROUP BY a`, `HAVING a = 1`, `LIMIT 5`, `OFFSET 1`, `WHERE a IN (SELECT …)` (IN), `WHERE EXISTS (…)` (EXISTS)
- WHEN a SELECT fails on a later line, or ends without `;`, the error rules SHALL hold: "SELECT u.name FROM users u\nLEFT JOIN cities c ON u.city_id = c.id;" → ParseError 2:1; `SELECT * FROM t WHERE a =` with no `;` → ParseError 1:1 whose Msg contains "unterminated"; `SELECT * FROM t WHERE a != 1; DROP TABLE t;` → [ParseError 1:25, DropTable t]
- WHEN each SELECT in battery lines 69–142 is parsed, it SHALL succeed, and line 126 SHALL give Columns [name], From {users, u}, Joins [{{orders, o}, Compare(u.id = o.user_id)}] and Where Compare(u.age > 30)
acceptance command: go test ./internal/parser
out of scope:
- `.plan <select>` (Step 28)
- Name resolution, ambiguity, alias scoping and star expansion (Phase 4/5 binder)
- Type checks on WHERE/ON (Phase 4)
fix budget: 3
models: default

## Step 24: INSERT with literal rows
status: done
depends: 22
decisions: D-03, D-05, D-06, D-07, D-46
mode: single
goal: Parse INSERT … VALUES, with or without a column list, into an ast.Insert whose rows hold literal values.
notes: Row values are value.Value built from literals only (GRAMMAR §2 row, §5), with no stray fields. Column counts, duplicate columns and value types are not checked here; they are BindErrors or TypeErrors in Phase 4. Columns has len 0 when there is no column list.
files: internal/ast/insert.go, internal/parser/insert.go, internal/parser/parser.go
interface:
- internal/ast: type Insert struct { Table string; Columns []string; Rows [][]value.Value }
acceptance:
- WHEN ParseScript gets `INSERT INTO users VALUES (1,'Ada',30,10),(2,'Ben',NULL,10);`, Stmt SHALL be Insert{Table: "users", Rows: [[Int(1), Text("Ada"), Int(30), Int(10)], [Int(2), Text("Ben"), Null(), Int(10)]]}, with Columns of len 0
- WHEN INSERT has a column list, `INSERT INTO Users (ID, Name) VALUES (5,'Eve');` SHALL give Table "users", Columns ["id", "name"] and Rows [[Int(5), Text("Eve")]]
- WHEN a row holds TRUE, false, NULL, -5, 9223372036854775807, -9223372036854775808, 'L''Aquila' and '', they SHALL give Bool(true), Bool(false), Null(), Int(-5), Int(MaxInt64), Int(MinInt64), Text("L'Aquila") and Text(""). WHEN a row holds 9223372036854775808, ParseScript SHALL return a ParseError at that literal, and the next statement SHALL still parse
- WHEN counts or names don't match, the statement SHALL still parse: `INSERT INTO t (a, a) VALUES (1), (1, 2, 3);` SHALL give Columns ["a", "a"] and rows of len 1 and 3; battery lines 219 and 220 SHALL parse with no error
- WHEN a value isn't a literal, the ParseError SHALL be at the offending token: `VALUES (a)`, `VALUES (u.a)`, `VALUES ((1))` (the inner `(`), `VALUES (1 = 1)` (=), `VALUES (- 1)` (-), `VALUES (1 + 2)` (+), `VALUES (DEFAULT)` (DEFAULT)
- WHEN the INSERT shape is wrong, the ParseError SHALL be at the offending token: `VALUES ();` ()), `INSERT INTO t () VALUES (1);` ()), `INSERT INTO t VALUES;` (;), `VALUES (1),;` (;), `VALUES (1,);` ()), `VALUES (1) (2);` (second (), `VALUES 1;` (1), `VALUES (1;` (;), `INSERT INTO t (a,) VALUES (1);` ()), `INSERT INTO t (a b) VALUES (1);` (b)
- WHEN the INSERT uses a form outside the grammar, the ParseError SHALL be at the offending token: `INSERT INTO t SELECT * FROM u;` (SELECT), `INSERT t VALUES (1);` (t), `INSERT INTO t DEFAULT VALUES;` (DEFAULT), `INSERT INTO t (t.a) VALUES (1);` (.), `INSERT INTO select VALUES (1);` (select), `INSERT INTO t VALUES (1) RETURNING a;` (RETURNING)
- WHEN an INSERT has 1000 rows of 3 values, Rows SHALL hold the 1000 rows in source order; WHEN a row has 1000 values, it SHALL parse with all of them in order
- WHEN strings hold `;` and `--` across lines ("INSERT INTO t VALUES ('a;b',\n'c -- d');"), ParseScript SHALL return one Insert with Rows [[Text("a;b"), Text("c -- d")]]
- WHEN a string in a row is unterminated, `INSERT INTO t VALUES ('x); DROP TABLE t;` SHALL give exactly one Result, a ParseError at the quote whose Msg contains "unterminated"
- WHEN each INSERT in battery lines 42–44, 54, 57, 58, 175, 180, 182, 195 and 197 is parsed, it SHALL succeed
acceptance command: go test ./internal/parser
out of scope:
- Checking value counts, duplicate columns and types (Phase 4 binder; GRAMMAR §4)
- UPDATE and DELETE (Step 25)
fix budget: 3
models: default

## Step 25: UPDATE and DELETE
status: done
depends: 22
decisions: D-03, D-05, D-06, D-07, D-46
mode: single
goal: Parse UPDATE … SET … [WHERE] and DELETE FROM … [WHERE] into ast.Update and ast.Delete.
notes: (Shape) SET values are value.Value built from literals only (GRAMMAR §2 assignment, §5), with no stray fields. Set holds the assignments in source order, names folded to lowercase. Where is nil without WHERE; otherwise it equals ParseExpr of the same text. Duplicate SET columns, unknown tables or columns and value types are not checked here (Phase 4): `SET a = 1, a = 2` parses to both assignments in order. (Unterminated) Inside ParseScript, a statement cut short by the end of input follows Step 21's unterminated rule. (Messages) As in Step 21's notes: Msg contains the offending token's text as written; a non-printable character or bytes that are not valid UTF-8 may appear escaped as Go's %q writes them; an unterminated string or statement gives Msg containing "unterminated"; an out-of-range integer gives Msg containing the literal as written; other wording is pinned by Phase 4 golden files. Every ParseError listed below has Msg containing the token at its position.
files: internal/ast/update.go, internal/ast/delete.go, internal/parser/update.go, internal/parser/delete.go, internal/parser/parser.go
interface:
- internal/ast: type Update struct { Table string; Set []Assignment; Where Expr }
- internal/ast: type Assignment struct { Column string; Value value.Value }
- internal/ast: type Delete struct { Table string; Where Expr }
acceptance:
- WHEN ParseScript gets `UPDATE users SET age = 23 WHERE id = 4;`, Stmt SHALL be Update{Table: "users", Set: [{age, Int(23)}], Where: Compare{OpEq, ColumnRef{Column: "id"}, Literal Int(4)}}; WHEN it gets `UPDATE Orders SET Total = 0;`, Stmt SHALL be Update{Table: "orders", Set: [{total, Int(0)}], Where: nil}
- WHEN SET has several assignments, `UPDATE users SET name = 'Zed', age = 31 WHERE id = 1000;` SHALL give Set [{name, Text("Zed")}, {age, Int(31)}]; `UPDATE t SET a = 1, a = 2;` SHALL give Set [{a, Int(1)}, {a, Int(2)}]; a SET of 1000 assignments SHALL give all 1000 in source order
- WHEN SET values are literals of every kind, `UPDATE t SET a = TRUE, b = false, c = NULL, d = -5, e = 'L''Aquila', f = '', g = 9223372036854775807, h = -9223372036854775808;` SHALL give values == Bool(true), Bool(false), Null(), Int(-5), Text("L'Aquila"), Text(""), Int(MaxInt64), Int(MinInt64); `UPDATE users SET age=30 WHERE id=1000;` SHALL give Set [{age, Int(30)}] and Where Compare(id = 1000); `UPDATE t SET a=-30;` SHALL give Int(-30). WHEN a value overflows, `UPDATE t SET a = 9223372036854775808; DROP TABLE t;` SHALL give [ParseError 1:18 with Msg containing "9223372036854775808", DropTable t]
- WHEN ParseScript gets `DELETE FROM users WHERE id = 4;`, Stmt SHALL be Delete{Table: "users", Where: Compare(id = 4)}; WHEN it gets `delete from Users;`, Stmt SHALL be Delete{Table: "users", Where: nil}
- WHEN e is any of `id = 4`, `a BETWEEN 1 AND 2 OR b IS NOT NULL`, `(a = 1 OR b = 2) AND c <> 'x'`, `flag`, `NULL = NULL`, `u.a >= -5` or `a IS NULL AND b BETWEEN (1) AND c`, the Where of `UPDATE t SET a = 1 WHERE e;` and of `DELETE FROM t WHERE e;` SHALL each equal ParseExpr(e)
- WHEN a SET value isn't a literal, the ParseError SHALL be at it: `UPDATE t SET a = b;` 1:18, `UPDATE t SET a = (1);` 1:18, `UPDATE t SET a = 1 + 2;` 1:20 (+), `UPDATE t SET a = - 1;` 1:18 (-), `UPDATE t SET a = DEFAULT;` 1:18, `UPDATE t SET a = u.b;` 1:18, `UPDATE t SET a = a + 1;` 1:18
- WHEN an assignment is malformed, the ParseError SHALL be at the offending token: `UPDATE t SET a == 1;` 1:17, `UPDATE t SET a <> 1;` 1:16, `UPDATE t SET a 1;` 1:16, `UPDATE t SET t.a = 1;` 1:15 (.), `UPDATE t SET (a, b) = (1, 2);` 1:14, `UPDATE t SET select = 1;` 1:14, `UPDATE t SET;` 1:13, `UPDATE t SET a = 1,;` 1:20, `UPDATE t SET a = 1 b = 2;` 1:20
- WHEN the UPDATE head or tail breaks GRAMMAR §2/§5, the ParseError SHALL be at the offending token: `UPDATE t;` 1:9, `UPDATE t u SET a = 1;` 1:10, `UPDATE SET a = 1;` 1:8, `UPDATE select SET a = 1;` 1:8, `UPDATE t SET a = 1 WHERE;` 1:25, `UPDATE t SET a = 1 FROM u;` 1:20, `UPDATE t SET a = 1 RETURNING a;` 1:20, `UPDATE t SET a = 1 WHERE a = 1 ORDER BY a;` 1:32, `UPDATE t SET a = 1 WHERE a = 1 LIMIT 1;` 1:32, `UPDATE t SET a = 1 WHERE a != 1;` 1:28, `UPDATE t SET a = 1 WHERE NOT a = 1;` 1:26
- WHEN a DELETE breaks GRAMMAR §2/§5, the ParseError SHALL be at the offending token: `DELETE;` 1:7, `DELETE users;` 1:8, `DELETE * FROM t;` 1:8, `DELETE FROM;` 1:12, `DELETE FROM t u;` 1:15, `DELETE FROM t, u;` 1:14, `DELETE FROM t.x;` 1:14, `DELETE FROM select;` 1:13, `DELETE FROM t WHERE;` 1:20, `DELETE FROM t USING u;` 1:15, `DELETE FROM t ORDER BY a;` 1:15, `DELETE FROM t LIMIT 1;` 1:15, `DELETE FROM t WHERE a = 1 RETURNING a;` 1:27, `DELETE FROM t WHERE a = ;` 1:25
- WHEN statements fail, end early or span lines, Step 21's rules SHALL hold: `UPDATE t SET a = b; DELETE FROM t;` → [ParseError 1:18, Delete{t, nil}]; "UPDATE t\nSET a = 1\nWHERE b = ;" → ParseError 3:11; `UPDATE t SET a = 1` and `DELETE FROM t WHERE a =` → ParseError 1:1 with Msg containing "unterminated"; `DROP TABLE a; DELETE FROM t` → [DropTable a, ParseError 1:15 "unterminated"]; `DELETE FROM t u` → one ParseError 1:15 with Msg containing "u" (an earlier error wins); `UPDATE t SET a = 'x; DELETE FROM t;` → exactly one Result, ParseError 1:18 with Msg containing "unterminated"
- WHEN battery lines 176–179, 181, 183, 184, 187, 213 and 226 are parsed, each SHALL succeed; line 184 SHALL give Update{users, [{name, Text("Zed")}, {age, Int(31)}], Compare(id = 1000)}; line 183 Update{orders, [{total, Int(0)}], nil}; line 213 Update{users, [{age, Text("x")}], Compare(id = 1)}; line 226 Delete{users, nil}
acceptance command: go test ./internal/parser
out of scope:
- What a duplicate SET column means: a BindError in Phase 4, as in PostgreSQL (decided 2026-12-07 by the user). This step parses both assignments in order
- Type checks on SET values and WHERE, unknown tables and columns (Phase 4)
- Row counts, atomicity and execution (Phase 4)
- CREATE and ALTER (Steps 26–27) and meta-commands (Step 28): tests SHALL NOT assert any outcome for statements starting with CREATE, ALTER or `.`
fix budget: 3
models: default

## Step 26: Column definitions in CREATE TABLE and ALTER TABLE ADD COLUMN
status: done
depends: 21, 22
decisions: D-03, D-04, D-06, D-07, D-46
mode: single
goal: Parse the statements that declare columns into ast.CreateTable and ast.AddColumn, which share one ColumnDef form.
notes: decided 2026-12-06: GRAMMAR §4 wins over §2's type production. The type position accepts INTEGER, BIGINT, TEXT, VARCHAR, BOOLEAN or any non-reserved identifier; any other keyword is a ParseError. ColumnDef.Type holds the type name folded to lowercase, as written ("bigint" stays "bigint"); the Phase 4 binder maps aliases and raises the TypeError through value.ParseType. `"(" digits ")"` is allowed only right after VARCHAR (whitespace between them is fine), and the length is dropped, so Type is "varchar". decided 2026-12-07 (VARCHAR length): the length is a KindInt token that doesn't start with `-` and whose value lies in 0..9223372036854775807; leading zeros are fine (`VARCHAR(0)`, `VARCHAR(007)` parse); `-1` and `-0` are a ParseError at that token; an overflowing length is a ParseError at the number whose Msg contains its digits, like an out-of-range literal (GRAMMAR §1). Anything else inside the parentheses is a ParseError at that token. Duplicate column names parse (Phase 4's ExecError). (Messages) As in Step 25's notes. Every ParseError listed below has Msg containing the token at its position.
files: internal/ast/table.go, internal/parser/create.go, internal/parser/alter.go, internal/parser/parser.go
interface:
- internal/ast: type ColumnDef struct { Name string; Type string }
- internal/ast: type CreateTable struct { Name string; Columns []ColumnDef }
- internal/ast: type AddColumn struct { Table string; Column ColumnDef }
acceptance:
- WHEN ParseScript gets battery line 39, Stmt SHALL be CreateTable{Name: "users", Columns: [{id, integer}, {name, text}, {age, integer}, {city_id, integer}]}; WHEN it gets `CREATE TABLE T (A BIGINT, B VarChar(255), C boolean, D Text);`, Stmt SHALL be CreateTable{t, [{a, bigint}, {b, varchar}, {c, boolean}, {d, text}]}
- WHEN a type is a non-reserved identifier, `CREATE TABLE t (a FOO, b Int, c date, int INT);` SHALL give [{a, foo}, {b, int}, {c, date}, {int, int}]; battery lines 211 and 212 SHALL parse to [{a, integer}, {a, text}] and [{a, foo}]; a CREATE TABLE with 1000 columns SHALL give all 1000 in order
- WHEN VARCHAR has a valid length, `VARCHAR(0)`, `VARCHAR(007)`, `VARCHAR (10)`, `varchar( 10 )` and `VARCHAR(9223372036854775807)` SHALL each give Type "varchar"
- WHEN the VARCHAR length is invalid, the ParseError SHALL be at the offending token: in `CREATE TABLE t (a VARCHAR(X));`, X = `-1` 1:27, `-0` 1:27, `9223372036854775808` 1:27 (Msg contains the digits), empty `()` 1:27, `a` 1:27, `'5'` 1:27, `5, 2` 1:28; `CREATE TABLE t (a VARCHAR(5);` 1:29; `CREATE TABLE t (a VARCHAR(5)(5));` 1:29
- WHEN a length follows any other type, the ParseError SHALL be at its `(`: `CREATE TABLE t (a INTEGER(5));` 1:26, `(a BIGINT(5))` 1:25, `(a TEXT(5))` 1:23, `(a FOO(5))` 1:22
- WHEN the type position holds anything but a type keyword or an identifier, or a type has more than one word, the ParseError SHALL be at the offending token: `CREATE TABLE t (a NULL);` 1:19, `(a SELECT)` 1:19, `(a 'x')` 1:19, `(a t.b)` 1:20, `(a DOUBLE PRECISION)` 1:26, `(a INTEGER[])` 1:26
- WHEN a column has a constraint (GRAMMAR §5), `CREATE TABLE t (a INTEGER X);` SHALL give a ParseError at 1:27 for X = `PRIMARY KEY`, `NOT NULL`, `NULL`, `UNIQUE`, `DEFAULT 0`, `CHECK (a > 0)` and `REFERENCES u(id)`; `CREATE TABLE t (a INTEGER, PRIMARY KEY (a));` SHALL fail at 1:28
- WHEN CREATE TABLE is malformed, the ParseError SHALL be at the offending token: `CREATE TABLE t ();` 1:17, `CREATE TABLE t;` 1:15, `CREATE TABLE t (a);` 1:18, `CREATE TABLE t (a, b INTEGER);` 1:18, `CREATE TABLE t (a INTEGER,);` 1:27, `CREATE TABLE t (a INTEGER b TEXT);` 1:27, `CREATE TABLE t (a INTEGER) x;` 1:28, `CREATE TABLE t (a INTEGER;` 1:26, `CREATE TABLE t a INTEGER;` 1:16, `CREATE TABLE t.u (a INTEGER);` 1:15, `CREATE TABLE 't' (a INTEGER);` 1:14, `CREATE TABLE select (a INTEGER);` 1:14, `CREATE TABLE t (text TEXT);` 1:17 (reserved column name), `CREATE TABLE IF NOT EXISTS t (a INTEGER);` 1:14, `CREATE TABLE t AS SELECT * FROM u;` 1:16, `CREATE t (a INTEGER);` 1:8, `CREATE TEMP TABLE t (a INTEGER);` 1:8, `CREATE VIEW v;` 1:8, `CREATE;` 1:7
- WHEN ParseScript gets battery line 55, Stmt SHALL be AddColumn{Table: "t", Column: {c, boolean}}; `alter table T add column C VarChar(10);` SHALL give AddColumn{t, {c, varchar}} and `ALTER TABLE t ADD COLUMN c FOO;` AddColumn{t, {c, foo}}. WHEN any column_def text that parses in CREATE TABLE above is used in `ALTER TABLE t ADD COLUMN <def>;`, Column SHALL equal the ColumnDef CREATE TABLE gives for it; WHEN it fails there, the ALTER SHALL fail too
- WHEN ALTER TABLE breaks GRAMMAR §2/§5, the ParseError SHALL be at the offending token: `ALTER TABLE t ADD c INTEGER;` 1:19, `ALTER TABLE t DROP COLUMN c;` 1:15, `ALTER TABLE t RENAME TO u;` 1:15, `ALTER TABLE t ALTER COLUMN c TYPE TEXT;` 1:15, `ALTER TABLE t ADD COLUMN c;` 1:27, `ALTER TABLE t ADD COLUMN;` 1:25, `ALTER TABLE t ADD COLUMN c INTEGER NOT NULL;` 1:36, `ALTER TABLE t ADD COLUMN c INTEGER DEFAULT 0;` 1:36, `ALTER TABLE t ADD COLUMN c INTEGER x;` 1:36, `ALTER TABLE t ADD COLUMN c INTEGER, ADD COLUMN d TEXT;` 1:35, `ALTER TABLE t ADD COLUMN c INTEGER(5);` 1:35, `ALTER TABLE t ADD COLUMN c VARCHAR(-1);` 1:36, `ALTER TABLE t ADD COLUMN IF NOT EXISTS c INTEGER;` 1:26, `ALTER TABLE t ADD COLUMN select INTEGER;` 1:26, `ALTER TABLE t;` 1:14, `ALTER TABLE;` 1:12, `ALTER t ADD COLUMN c INTEGER;` 1:7, `ALTER INDEX i RENAME TO j;` 1:7
- WHEN statements fail, end early or span lines, Step 21's rules SHALL hold: `CREATE TABLE t (a INTEGER` and `ALTER TABLE t ADD COLUMN c VARCHAR(5` → ParseError 1:1 with Msg containing "unterminated"; `CREATE TABLE t (a FOO(5)); CREATE TABLE u (b TEXT);` → [ParseError 1:22, CreateTable{u, [{b, text}]}]; "CREATE TABLE t (\n  a INTEGER,\n  b TEXT NOT NULL\n);" → ParseError 3:10
acceptance command: go test ./internal/parser
out of scope:
- CREATE INDEX (Step 27) and meta-commands (Step 28): tests SHALL NOT assert any outcome for statements starting `CREATE INDEX` or `.`
- Type-name lookup and its TypeError, duplicate columns as an ExecError, and running CREATE/ALTER (Phase 4, via value.ParseType and the catalog)
fix budget: 3
models: default

## Step 27: CREATE INDEX … USING HASH | BTREE
status: done
depends: 26
decisions: D-03, D-06, D-07, D-33, D-39, D-46
mode: single
goal: Parse CREATE INDEX name ON table(column) USING HASH|BTREE into an ast.CreateIndex.
notes: Names are folded to lowercase and not checked: an index, table and column may share a name, and whether an index already exists is Phase 6's question. USING is required and comes after the column list; exactly one column (D-39); HASH and BTREE match in any case. (Messages) As in Step 25's notes. Every ParseError listed below has Msg containing the token at its position.
files: internal/ast/index.go, internal/parser/index.go, internal/parser/create.go
interface:
- internal/ast: type IndexMethod int
- internal/ast: const ( IndexHash IndexMethod = iota; IndexBTree )
- internal/ast: type CreateIndex struct { Name string; Table string; Column string; Method IndexMethod }
acceptance:
- WHEN ParseScript gets battery line 153, Stmt SHALL be CreateIndex{Name: "idx_users_id", Table: "users", Column: "id", Method: IndexHash}; line 154 SHALL give {idx_users_age, users, age, IndexBTree}; `CREATE INDEX idx_t_id ON t(id) USING HASH;` (battery §10) SHALL give {idx_t_id, t, id, IndexHash}; IndexHash SHALL be 0 and IndexBTree 1
- WHEN case, spacing and lines vary, `create index I ON Users ( Age ) using btree;` SHALL give {i, users, age, IndexBTree} and "CREATE INDEX i\nON t (a)\nUSING\nHash;" {i, t, a, IndexHash}; WHEN names repeat, `CREATE INDEX t ON t(t) USING BTREE;` SHALL give {t, t, t, IndexBTree}
- WHEN USING is missing or wrong, the ParseError SHALL be at the offending token (each with prefix `CREATE INDEX i ON t(a) `): `CREATE INDEX i ON t(a);` 1:23, `… USING;` 1:29, `… USING GIST;` 1:30, `… USING 'hash';` 1:30, `… USING HASH BTREE;` 1:35, `… USING HASH, BTREE;` 1:34, `… USING HASH x;` 1:35
- WHEN the column list is not exactly one identifier, the ParseError SHALL be at the offending token: `CREATE INDEX i ON t(a, b) USING BTREE;` 1:22, `CREATE INDEX i ON t() USING HASH;` 1:21, `CREATE INDEX i ON t(t.a) USING HASH;` 1:22, `CREATE INDEX i ON t((a)) USING HASH;` 1:21, `CREATE INDEX i ON t(a DESC) USING BTREE;` 1:23, `CREATE INDEX i ON t(a USING HASH;` 1:23, `CREATE INDEX i ON t(select) USING HASH;` 1:21, `CREATE INDEX i ON t USING HASH (a);` 1:21, `CREATE INDEX i ON t a USING HASH;` 1:21
- WHEN the head is malformed, the ParseError SHALL be at the offending token: `CREATE INDEX;` 1:13, `CREATE INDEX ON t(a) USING HASH;` 1:14, `CREATE INDEX i t(a) USING HASH;` 1:16, `CREATE INDEX i ON (a) USING HASH;` 1:19, `CREATE INDEX i ON select(a) USING HASH;` 1:19, `CREATE INDEX hash ON t(a) USING HASH;` 1:14, `CREATE INDEX i.j ON t(a) USING HASH;` 1:15, `CREATE INDEX IF NOT EXISTS i ON t(a) USING HASH;` 1:14, `CREATE UNIQUE INDEX i ON t(a) USING HASH;` 1:8
- WHEN DROP INDEX appears, it SHALL still fail as in Step 21: `DROP INDEX i; CREATE INDEX i ON t(a) USING HASH;` → [ParseError 1:6, CreateIndex{i, t, a, IndexHash}]; WHEN CREATE TABLE and CREATE INDEX are mixed, `CREATE TABLE t (a INTEGER); CREATE INDEX i ON t(a) USING HASH;` SHALL give [CreateTable, CreateIndex]
- WHEN the input ends early, `CREATE INDEX i ON t(a) USING HASH` and `CREATE INDEX i ON t(a` SHALL give a ParseError at 1:1 whose Msg contains "unterminated"
acceptance command: go test ./internal/parser
out of scope:
- Index name conflicts ("index already exists" ExecError), unknown tables or columns, and building indexes (Phase 6)
- DROP INDEX (GRAMMAR §5: always a ParseError, covered by Step 21)
- Meta-commands (Step 28): tests SHALL NOT assert any outcome for statements starting with `.`
fix budget: 3
models: default

## Step 28: Meta-commands .plan and .exit, with the whole battery and the GRAMMAR §5 list
status: done
depends: 25, 26, 27
decisions: D-03, D-06, D-07, D-44, D-46
mode: single
goal: Parse the meta-commands, the last GRAMMAR §2 form, so that the whole battery and the §5 list parse as specified.
notes: decided 2026-12-07: the battery, §5 and fuzz checks once planned as Step 29 are part of this step, because a tests-only step fails the orchestrator's tests-must-fail-first check; this step's tests fail until `.plan` parses. Code outside meta-commands changes only if one of those tests exposes a bug in Steps 21–27. decided 2026-12-06: the dot and the word must be adjacent and match in any case; `. plan` is a ParseError. (Name) A meta-command's name is the `.` plus the token right after it, when that token is an identifier or keyword starting on the same line at the next column; otherwise the name is just `.`. decided 2026-12-07 (bad names): a name other than `.plan` or `.exit` (any case) is a ParseError at the dot whose Msg contains the name as written (`.foo`, `.planx`), or `.` when no word is adjacent (`. plan`, `.;`). As in Step 21, this error comes before the unterminated check, so `.foo` at the end of input reports the name. (Plan) After `.plan` comes exactly GRAMMAR §2's select, including its `;`, so Plan.Select equals what ParseScript gives for the same SELECT text. (Exit) `.exit` must be followed directly by `;`. ParseScript is pure: it keeps parsing after `.exit;` (stopping is the CLI's job, Phase 4). A meta-command is an ordinary statement: it may start mid-line after another `;` and may span lines. decided 2026-12-07 (§5 types): §5's "types other than those in §2" is read through the 2026-12-06 decision (§4 wins over §2): `a FOO` parses, and only type syntax that isn't an identifier or VARCHAR(digits) is a ParseError. decided 2026-12-07 (§5 escapes): §5's "escape sequences other than ''" is read through §1: a backslash is an ordinary string character, so `'a\nb'` is 4 bytes, `'it\'s'` fails at the token after the string closes, and `E'x'` fails at the string. (Messages) As in Step 25's notes. Every ParseError listed below has Msg containing the token at its position.
files: internal/ast/meta.go, internal/parser/meta.go, internal/parser/parser.go; other internal/parser/*.go or internal/ast/*.go files only if a battery, §5 or fuzz test exposes a bug in Steps 21–27
interface:
- internal/ast: type Plan struct { Select Select }
- internal/ast: type Exit struct{}
acceptance:
- WHEN ParseScript gets `.plan SELECT * FROM users WHERE id = 1000;`, Stmt SHALL be Plan{Select: S}, where S is the Stmt ParseScript returns for `SELECT * FROM users WHERE id = 1000;`; the same SHALL hold for `.PLAN select * from users;`, `.Plan SELECT a FROM t;`, ".plan\nSELECT * FROM t;", `  .plan SELECT * FROM t;` and battery lines 162–165 and 166–167 (the last gives Columns [{u, name}, {o, total}], From {orders, o}, Joins [{{users, u}, Compare(o.user_id = u.id)}])
- WHEN ParseScript gets `.exit;`, `.EXIT;`, `.Exit ;`, ".exit\n;" or ".exit; -- bye", it SHALL return exactly one Result, Stmt == ast.Exit{}; `DROP TABLE a; .exit; DROP TABLE b;` SHALL give [DropTable a, Exit{}, DropTable b]; "-- .exit;\n" SHALL give no Result, and `INSERT INTO t VALUES ('.exit;');` exactly one Insert
- WHEN the name is unknown, the ParseError SHALL be at the dot, 1:1, with Msg containing the name as written: `.foo;` (".foo"), `.planx SELECT * FROM t;` (".planx"), `.exit2;` (".exit2"), `.quit;` (".quit"), `.Plans;` (".Plans"), `.select;` (".select"), and `.foo` with no `;` (".foo")
- WHEN no word is adjacent to the dot, `. plan SELECT * FROM t;`, `. exit;`, ".\nexit;", ".\tplan SELECT * FROM t;", `.;`, `.5;`, `..plan;` and `.'exit';` SHALL each give a ParseError at 1:1 whose Msg contains "."
- WHEN something other than a SELECT follows `.plan`, or anything but `;` follows `.exit`, the ParseError SHALL be at the offending token: `.plan;` 1:6, `.plan DROP TABLE t;` 1:7, `.plan INSERT INTO t VALUES (1);` 1:7, `.plan .plan SELECT * FROM t;` 1:7, `.plan .exit;` 1:7, `.plan (SELECT * FROM t);` 1:7, `.plan SELECT * FROM t WHERE a != 1;` 1:31, `.plan SELECT * FROM t LEFT JOIN u ON a = b;` 1:23, `.exit x;` 1:7, `.exit SELECT * FROM t;` 1:7, `.exit .exit;` 1:7, `.exit();` 1:6
- WHEN the input ends early or meta-commands alternate with statements, Step 21's rules SHALL hold: `.exit`, `.plan`, `.plan SELECT * FROM t` and `.plan SELECT * FROM t WHERE a =` → ParseError 1:1 with Msg containing "unterminated"; `DROP TABLE a; .exit` → [DropTable a, ParseError 1:15 "unterminated"]; `.plan SELECT * FROM t WHERE a = 'x; .exit;` → exactly one Result, ParseError 1:33 with Msg containing "unterminated"; `.plan SELECT * FROM t; .exit; SELECT * FROM t;` → [Plan, Exit{}, Select]; `.foo; .exit;` → [ParseError 1:1, Exit{}]; `.plan DROP TABLE t; .exit;` → [ParseError 1:7, Exit{}]
- WHEN ParseScript gets the whole of acceptance/battery.sql, it SHALL return 94 Results, the k-th for the k-th `;`-terminated statement in file order. The only failing Result SHALL be line 218's: a ParseError at 218:1 whose Msg contains "SELET". The Stmt types by starting line SHALL be: CreateTable 39–41, 53, 194, 207, 208, 211, 212; Insert 42–44, 54, 57, 58, 175, 180, 182, 195, 197, 219, 220; AddColumn 55; DropTable 60, 61, 209, 210; CreateIndex 153, 154; Plan 162–166; Update 176, 178, 181, 183, 184, 213; Delete 177, 179, 187, 226; Select at every other statement (56, 59, 69–71, 74–78, 81–86, 89–92, 95, 96, 99–102, 112, 115, 119, 122, 126, 131, 135, 139, 156–160, 185, 186, 188, 196, 198, 214–217, 227). WHEN every "\n" in battery.sql is replaced by "\r\n", the Results SHALL equal (reflect.DeepEqual) those for the original, with the error still at 218:1
- WHEN a §5 join, operator, clause or select-list form is parsed, the ParseError SHALL be at the offending token: `SELECT * FROM a W JOIN b ON a.x = b.x;` 1:17 for W = INNER, LEFT, RIGHT, FULL, OUTER, CROSS, NATURAL; `SELECT * FROM a AS x;` 1:17; `SELECT * FROM a JOIN b AS y ON a.x = y.x;` 1:24; `SELECT a AS b FROM t;` 1:10; `SELECT * FROM a, b;` 1:16; `SELECT * FROM t WHERE NOT a = 1;` 1:23; with prefix `SELECT * FROM t WHERE `: `a NOT BETWEEN 1 AND 2;` 1:25, `a LIKE 'x';` 1:25, `a IN (1, 2);` 1:25, `a != 1;` 1:25, `a = b + 1;` 1:29, `a = b - 1;` 1:29, `a = b * 2;` 1:29, `a = b / 2;` 1:29, `a = b-1;` 1:28 (Msg "-1"), `a IN (SELECT b FROM u);` 1:25, `a = (SELECT b FROM u);` 1:28, `EXISTS (SELECT b FROM u);` 1:23; `SELECT count(*) FROM t;` 1:13; `SELECT * FROM t GROUP BY a;`, `… HAVING a = 1;`, `… LIMIT 5;`, `… OFFSET 1;` 1:17; `SELECT * FROM t ORDER BY a LIMIT 1;` 1:28; `SELECT DISTINCT a FROM t;` 1:8; `SELECT * FROM (SELECT * FROM t);` 1:15; `INSERT INTO t SELECT * FROM u;` 1:15; `SELECT 1 FROM t;` 1:8; `SELECT 'x' FROM t;` 1:8; `SELECT a = 1 FROM t;` 1:10; `SELECT t.* FROM t;` 1:10; `SELECT 1;` 1:8; `SELECT a;` 1:9
- WHEN a §5 DML, DDL, transaction or lexical form is parsed, the ParseError SHALL be at the offending token: `UPDATE t SET a = a + 1;` 1:18; `UPDATE t SET a = (1);` 1:18; `INSERT INTO t VALUES (1 + 2);` 1:25; `INSERT INTO t VALUES (a);` 1:23; `CREATE TABLE t (a INTEGER X);` 1:27 for X = PRIMARY KEY, NOT NULL, UNIQUE, DEFAULT 0, CHECK (a > 0); `CREATE TABLE t (a INTEGER, PRIMARY KEY (a));` 1:28; `ALTER TABLE t ADD COLUMN c INTEGER NOT NULL;` 1:36; `DROP INDEX i;` 1:6; `CREATE INDEX i ON t(a, b) USING BTREE;` 1:22; `CREATE INDEX i ON t(a);` 1:23; `ALTER TABLE t DROP COLUMN c;` 1:15; `ALTER TABLE t RENAME TO u;` 1:15; `BEGIN;`, `COMMIT;`, `ROLLBACK;`, `BEGIN TRANSACTION;`, `START TRANSACTION;` 1:1; `CREATE TABLE t (a DOUBLE PRECISION);` 1:26; `CREATE TABLE t (a NUMERIC(10, 2));` 1:26; `CREATE TABLE t (a INTEGER(5));` 1:26; `SELECT "a" FROM t;` 1:8; `CREATE TABLE "t" (a INTEGER);` 1:14; `SELECT * /* c */ FROM t;` 1:10; `SELECT * FROM t WHERE a = 'it\'s';` exactly one Result, 1:32 (Msg "s"); `SELECT * FROM t WHERE a = E'x';` 1:28. Meanwhile `CREATE TABLE t (a FOO);` SHALL parse to [{a, foo}], and `INSERT INTO t VALUES ('a\nb');` (a backslash and an n as written) SHALL give Text of the 4 bytes a, \, n, b
- WHEN 2000 seeded statements are generated from GRAMMAR §2 together with the AST each should give, ParseScript over each one, and over all of them joined into one script, SHALL return Err nil and a Stmt equal (reflect.DeepEqual, nil and empty slices treated alike) to the generator's AST. The generator SHALL cover every statement form including both meta-commands; identifiers from a fixed list of non-reserved names in random letter case; literals of every kind, including the int64 extremes and strings holding `''`, `;` and `--`; types from the five keywords, VARCHAR(n) and non-reserved identifiers; WHERE/ON expressions up to depth 3 with optional parentheses; and random spaces, tabs, newlines and `--` comments between tokens, except inside a literal and between `.` and its meta-command word
- WHEN 10000 seeded random scripts are built from the words, symbols and literals of every GRAMMAR §2 form plus `.plan`, `.exit`, `. plan`, §5 words, quotes, `--`, newlines and random bytes, ParseScript SHALL NOT panic; len(results) SHALL follow Step 21's count rule; each Result SHALL have exactly one of Stmt and Err non-nil; and each Err SHALL hold a *dberr.ParseError whose Line:Col is the position of a non-EOF token of that statement (from its first token through its `;`)
acceptance command: go test ./internal/parser
out of scope:
- Running `.plan` and showing the plan (Phases 4–6, D-12); stopping the CLI at `.exit;` or EOF (Phase 4)
- Other meta-commands (none in GRAMMAR §2)
- The BindError, TypeError and ExecError results of battery section 8, and executing the battery (Phase 4 onwards)
- Message wording beyond the notes (Phase 4 golden files)
fix budget: 4
models: default

## Phase 4 conventions

Phase 4 (analyzer + executor, Steps 29–40). Every Phase 4 step follows this
section; step notes point here as "the Phase 4 conventions". Decided by the
user 2026-12-07: the output format, the `.plan` format, rows held in memory
in `Result`, and multiset comparison of unordered results (below).

- **Package layout.** `internal/wal` holds the in-memory log, built so
  that Phase 7 can add a file-backed constructor without changing callers.
  `internal/engine` holds the binder, the planner, the Volcano operators and
  the DML/DDL paths as unexported code, tested through `Execute`.
  `internal/cli` holds output formatting and the script/REPL loop.
  `cmd/lusql/main.go` stays thin.
- **Result order (D-45).** Without ORDER BY, row order is unspecified.
  SeqScan returns rows in ascending home-RID order, which is *not* write
  order once DELETE has freed slots (D-17), and Phase 6 index scans change
  it again. Tests SHALL NOT rely on scan order. They compare the rows of a
  query without ORDER BY as a multiset (the same rows with the same number
  of occurrences, counted, never sorted). For a query with ORDER BY they
  compare the rows in the order returned, and where rows tie on every ORDER
  BY key, they check only that the tied rows occupy those positions. Golden
  files contain only queries that return at most one row, or that use
  ORDER BY with no ties among the printed rows.
- **Errors (D-46).** Every non-nil `Result.Err` is exactly one of the
  four `dberr` kinds, and `Err.Error()` starts with that kind's prefix
  (`parse error at `, `bind error: `, `type error: `, `exec error: `),
  never with added context. Storage errors such as `plan insert: exec error: …`
  must be unwrapped. Names in messages are quoted as Go's `%q` writes them.
  Identifiers and type names are always printable ASCII (Step 20), and no
  message contains a literal value, so Step 21's escaping rule only shows up
  in ParseErrors. ParseError messages are what the parser gives today (the
  closed set `unexpected "<token>"`, `unterminated string`,
  `unterminated statement`, `empty statement`, `integer <digits> out of range`,
  `unknown meta-command "<name>"`). Phase 4 pins these messages:

  | Kind | Msg (after the prefix) | Where |
  |---|---|---|
  | ExecError | `table "t" already exists` | CREATE TABLE (catalog, existing text) |
  | ExecError | `column "a" specified more than once in table "t"` | CREATE TABLE (catalog, existing text) |
  | ExecError | `column "c" of table "t" already exists` | ALTER (catalog, existing text) |
  | ExecError | `CREATE INDEX is not supported yet` | Phase 4 only; Phase 6 supersedes |
  | ExecError | `joins are not supported yet` | Phase 4 only; Phase 5 supersedes |
  | ExecError | text not pinned; golden files never contain it | row too large (storage) |
  | BindError | `table "nope" does not exist` | any statement (catalog, existing text) |
  | BindError | `column "nope" does not exist` / `column "u.nope" does not exist` | any column reference |
  | BindError | `unknown table or alias "x"` | a qualifier that isn't the FROM table's alias, or its name when it has no alias |
  | BindError | `column "a" specified more than once` | INSERT column list, UPDATE SET |
  | BindError | `INSERT row 2 has 3 values, expected 4` | INSERT (rows numbered from 1) |
  | TypeError | `unknown type "foo"` | CREATE/ALTER (value.ParseType, existing text) |
  | TypeError | `column "age" is INTEGER but the value is TEXT` | INSERT, UPDATE |
  | TypeError | `cannot compare INTEGER with TEXT` | comparison, BETWEEN (left type first) |
  | TypeError | `argument of WHERE must be BOOLEAN, not INTEGER` | WHERE (also `of AND`, `of OR`) |

- **Error order.** When a statement has several errors, the first in
  source order is reported. CREATE TABLE and ALTER resolve their type names
  first, then consult the catalog. INSERT checks the table, then the column
  list left to right, then the rows in order (within a row, the count before
  the values, and the values left to right). SELECT checks the JOIN test
  first (Phase 4 only), then FROM, the select list, WHERE, and ORDER BY.
  Expressions are checked depth-first, left to right.


- **Output format (decided by the user 2026-12-07; Step 39).** Each
  statement prints its own lines, with no blank lines between statements.
  A SELECT prints an aligned table: a header row, a separator of dashes
  joined by `-+-`, then the rows. Cells are joined by ` | ` and all
  left-aligned; a column's width is the longest of its header and values,
  counted in runes; no line ends in spaces. NULL prints as `NULL`, booleans
  as `true`/`false`, TEXT exactly as stored. After the rows comes
  `(N rows)`, or `(1 row)` for one. DDL prints `CREATE TABLE`,
  `DROP TABLE` or `ALTER TABLE`; DML prints `INSERT n`, `UPDATE n` or
  `DELETE n`; an error prints one line, `err.Error()`; `.exit;` prints
  nothing. Golden scripts are `internal/cli/testdata/*.sql` with `.out`
  files written by hand by the test-writer from the spec (no `-update`
  flag), compared byte for byte and never sorted.
- **`.plan` format (decided by the user 2026-12-07; Step 38).** One node
  per line, each child indented two spaces more than its parent. Phase 4
  nodes: `Project u.name, u.age`, `Sort u.age ASC, u.name DESC`,
  `Filter <expr>`, `SeqScan users [alias]`. Columns are always qualified by
  the alias, or by the table name when there is none. Expressions print in
  SQL form: literals as SQL literals; parentheses only around an OR that is
  an operand of AND, and around any comparison, IS, BETWEEN, AND or OR that
  is an operand of a comparison, IS or BETWEEN. Phase 5 adds join nodes and
  Phase 6 index-scan nodes without changing these.
- **Results (decided by the user 2026-12-07).** `Execute` returns
  `[]Result` with every row held in memory (Step 30's interface). A big
  SELECT's memory use is Phase 7's question (D-32).

## Step 29: In-memory statement log
status: done
depends: 19
decisions: D-09, D-28, D-46
mode: single
goal: Provide the statement log that D-09 writes each planned change to, commits, reads back for applying and then truncates, in memory with the API Phase 7's WAL will keep.
notes: A Record is one planned change: the heap file it belongs to and its bytes (storage.Change.Encode, Step 19). A Phase 7 D-28 record wraps these with an LSN and a CRC; Phase 4 has neither. The log has three states. It is **idle** when it holds no records. It is **open** once records have been appended and not yet committed. It is **committed** after Commit, until Truncate. Append is allowed when idle or open and makes the log open. Commit is allowed when idle or open: committing nothing is fine, because an UPDATE can match no rows. Discard is allowed when idle or open; it drops the uncommitted records and makes the log idle (D-09 step 2). Committed() is allowed only when committed, because only committed records are ever read back (D-28: replay stops at the last COMMIT). Truncate is allowed when committed or idle and makes the log idle (D-28: the log only ever holds the statement in flight). Every other call returns a *dberr.ExecError and changes nothing. A Cursor reads the committed records in Append order. It is invalidated by the next Truncate, so a stale cursor can never read a later statement's records. The log copies Data on Append and on each Next. It isn't safe for concurrent use, because the engine's write lock (D-41) serialises its users.
files: internal/wal/log.go
interface:
- internal/wal: type Record struct { File storage.FileID; Data []byte }
- internal/wal: type Log struct { /* unexported fields */ }
- internal/wal: func NewMem() *Log
- internal/wal: func (l *Log) Append(r Record) error
- internal/wal: func (l *Log) Commit() error
- internal/wal: func (l *Log) Discard() error
- internal/wal: func (l *Log) Committed() (*Cursor, error)
- internal/wal: func (l *Log) Truncate() error
- internal/wal: type Cursor struct { /* unexported fields */ }
- internal/wal: func (c *Cursor) Next() (Record, bool, error)
acceptance:
- WHEN records r1…rn are appended to a NewMem log and Commit is called, a cursor from Committed() SHALL return records with the same File and Data as r1…rn, in that order, and then ok == false with a nil error on that Next and on every later one
- WHEN Commit is called on an idle log (nothing appended), it SHALL return nil, and the cursor from Committed() SHALL return ok == false at once
- WHEN Discard is called on an open log, it SHALL return nil, and Committed() SHALL then return a *dberr.ExecError. WHEN record r' is then appended and committed, the cursor SHALL return only r'. Discard on an idle log SHALL return nil and change nothing
- WHEN Truncate is called on a committed log, it SHALL return nil, and Committed() SHALL then return a *dberr.ExecError. The next Append/Commit cycle SHALL show only its own records. Truncate on an idle log SHALL return nil
- WHEN the log is committed, Append, Commit and Discard SHALL each return a *dberr.ExecError, and a new cursor SHALL still return exactly the committed records (committed records are never dropped before Truncate)
- WHEN Committed() is called on an idle or open log, it SHALL return a *dberr.ExecError. WHEN Truncate is called on an open log, it SHALL return a *dberr.ExecError, and after Commit the cursor SHALL return the records appended before it
- WHEN Append gets a Record whose Data is nil or empty, it SHALL return a *dberr.ExecError and append nothing: the log stays idle if it was idle, and a later Commit's cursor SHALL NOT return it
- WHEN the caller changes a Data slice after Append, or the Data a Next returned, a later cursor over the same committed records SHALL still return the original bytes
- WHEN two cursors are taken from one committed log, each SHALL return every record independently. WHEN Truncate has run, Next on a cursor taken before it SHALL return a *dberr.ExecError, even after a later cycle has committed new records
- WHEN 10000 records, one with 1 MiB of Data, are appended and committed, the cursor SHALL return all of them byte for byte in order. WHEN Data is storage.Change.Encode() of planned inserts, updates and deletes (Steps 16–19), storage.DecodeChange of each returned Data SHALL give a Change with the same Kind, RID, Data and Pages
acceptance command: go test -count=1 ./internal/wal
out of scope:
- LSNs, CRCs, a file, fsync and replay at startup (Phase 7, D-28/D-29). Phase 7 adds a constructor rather than changing these methods
- Using the log from the engine (Step 31)
- Concurrent use (the engine lock serialises it, D-41)
fix budget: 3
models: default

## Step 30: Engine with Execute, and DDL through it
status: done
depends: 5, 6, 28, 29
decisions: D-43, D-13, D-41, D-42, D-04, D-07, D-44, D-46
mode: single
goal: Give the engine its single Execute entry point, running each statement of a script in order, with CREATE TABLE, DROP TABLE [IF EXISTS] and ALTER TABLE ADD COLUMN working through it.
notes: Execute parses the whole script (parser.ParseScript), then binds and runs one statement at a time against the catalog as earlier statements left it. Nothing is cached (D-13). It returns one Result per parse Result, in order, and an error doesn't stop the later statements (GRAMMAR §4). A statement that failed to parse gives Tag TagNone and its ParseError, unchanged. Tag is the statement's kind whenever it parsed, even if it then failed. At ast.Exit, Execute appends a Result with Tag TagExit and stops: later statements aren't run and give no Result (GRAMMAR §2: `.exit;` ends the session). Each statement takes the engine-wide lock (D-41): a read lock for SELECT and `.plan`, a write lock for everything else. The lock is per statement, not per script. Table is a read-only window on the catalog for tests (D-43) and takes the read lock. Every type switch over ast.Statement ends in D-07's panic default. Type names go through value.ParseType, so BIGINT and VARCHAR map to INTEGER and TEXT (D-04). Each table gets its own storage.Heap in one in-memory pool. DROP TABLE drops the table's heap file, and CREATE TABLE gives the new table a new, empty heap. (Errors) As in PLAN.md's Phase 4 conventions: each Err is one of the four dberr kinds, its Error() starts with the kind's prefix, and messages are the ones in PLAN.md's Phase 4 conventions table. CREATE TABLE and ALTER resolve every type name, left to right, before they consult the catalog. For CREATE INDEX, Phase 4 returns an ExecError. INSERT, SELECT, UPDATE, DELETE and `.plan` are Steps 31–38: the implementer may return any error for them for now. (Result) Columns, Rows and Plan are len 0, and Count is 0, for every statement in this step.
files: internal/engine/engine.go, internal/engine/ddl.go
interface:
- internal/engine: type Engine struct { /* unexported fields */ }
- internal/engine: func New() *Engine
- internal/engine: func (e *Engine) Execute(sql string) []Result
- internal/engine: func (e *Engine) Table(name string) (catalog.Table, error)
- internal/engine: type Tag int
- internal/engine: const ( TagNone Tag = iota; TagCreateTable; TagDropTable; TagAlterTable; TagCreateIndex; TagInsert; TagUpdate; TagDelete; TagSelect; TagPlan; TagExit )
- internal/engine: type Result struct { Tag Tag; Columns []string; Rows [][]value.Value; Count int; Plan []string; Err error }
acceptance:
- WHEN Execute gets battery line 39, it SHALL return one Result with Tag TagCreateTable and Err nil, and Table("users") SHALL return the columns id, name, age and city_id with kinds INTEGER, TEXT, INTEGER and INTEGER. WHEN it gets `CREATE TABLE T (A BIGINT, B VARCHAR(10), C boolean, D Text);`, Table("t") SHALL return a INTEGER, b TEXT, c BOOLEAN and d TEXT
- WHEN CREATE TABLE names an existing table, in any case, Err SHALL be a *dberr.ExecError with Error() `exec error: table "t" already exists`, and the schema SHALL be unchanged. WHEN two columns share a name (battery line 211), the Error() SHALL be `exec error: column "a" specified more than once in table "t"`, and Table("t") SHALL then return a *dberr.BindError
- WHEN a type name is unknown (battery line 212), Err SHALL be a *dberr.TypeError with Error() `type error: unknown type "foo"`, and no table SHALL be created. Type names are resolved before the catalog is consulted, so `CREATE TABLE users (a FOO);` with users existing, and `CREATE TABLE t (a INTEGER, a FOO);`, SHALL each give that TypeError
- WHEN DROP TABLE names an existing table, Tag SHALL be TagDropTable, Err nil, and Table SHALL then return a *dberr.BindError; a later CREATE TABLE of the same name with other columns SHALL succeed with the new columns. WHEN it names a missing table (battery line 210), Err SHALL be `bind error: table "nope" does not exist`. WHEN `DROP TABLE IF EXISTS` names a missing table, Err SHALL be nil with Tag TagDropTable; WHEN it names an existing one, the table SHALL be dropped
- WHEN ALTER TABLE ADD COLUMN succeeds, Tag SHALL be TagAlterTable, and Table SHALL list the new column last with its kind (`VARCHAR(5)` → TEXT). A missing table SHALL give `bind error: table "nope" does not exist`, an existing column in any case `exec error: column "a" of table "t" already exists`, and an unknown type `type error: unknown type "foo"`. Types come first, so `ALTER TABLE nope ADD COLUMN c FOO;` SHALL give the TypeError. In each error case the schema SHALL be unchanged
- WHEN a script holds several statements, Execute SHALL return one Result per statement in source order, and a failing statement SHALL NOT stop later ones. A statement that fails to parse SHALL give Tag TagNone and a *dberr.ParseError at its script-relative position with the parser's Msg (SELET on line 3 → Error() `parse error at 3:1: unexpected "SELET"`). WHEN sql is "", only whitespace, or only comments, Execute SHALL return a slice of len 0
- WHEN one Execute call runs `CREATE TABLE t (a INTEGER); ALTER TABLE t ADD COLUMN b TEXT; DROP TABLE t; CREATE TABLE t (c BOOLEAN);`, all four Results SHALL have Err nil, and Table("t") SHALL return only c BOOLEAN (each statement binds against the catalog as earlier statements left it, D-13)
- WHEN a script holds `.exit;`, its Result SHALL have Tag TagExit and Err nil and SHALL be the last Result. Statements before it SHALL have run. Statements after it, including ones that don't parse, SHALL give no Result and have no effect: `.exit; CREATE TABLE z (a INTEGER);` leaves Table("z") a *dberr.BindError
- WHEN Execute gets battery line 153, or a CREATE INDEX on a missing table, the Result SHALL have Tag TagCreateIndex and Err `exec error: CREATE INDEX is not supported yet`, and every table's schema SHALL be unchanged
- WHEN any Result in this step has a non-nil Err, errors.As SHALL find exactly one of *dberr.ParseError, *dberr.BindError, *dberr.TypeError and *dberr.ExecError, and Err.Error() SHALL start with that kind's prefix. Every Result in this step SHALL have Columns, Rows and Plan of len 0 and Count 0, and TagNone SHALL be the zero Tag
- WHEN Table is called, the name SHALL match in any case, a missing table SHALL give a *dberr.BindError, and changing the returned Columns SHALL NOT change the engine's schema. WHEN two Engines come from New, a CREATE TABLE in one SHALL NOT be visible in the other
- WHEN 8 goroutines on one Engine each run 50 Execute calls that create, alter and drop tables only they use, while calling Table on them, the race detector SHALL report nothing, and each goroutine's tables SHALL end with the schema its own statements imply
acceptance command: go test -race -count=1 ./internal/engine
out of scope:
- INSERT, SELECT, UPDATE, DELETE and `.plan` (Steps 31–38): tests SHALL NOT assert any outcome for them
- Building indexes and index-name conflicts (Phase 6, which supersedes the CREATE INDEX line)
- Output text, prompts and stopping the CLI (Steps 39–40)
- Persisting the catalog (Phase 7, D-30)
fix budget: 3
models: default

## Step 31: INSERT through the D-09 log, read back with SELECT *
status: done
depends: 30
decisions: D-09, D-42, D-41, D-08, D-13, D-15, D-18, D-04, D-45, D-46
mode: single
goal: Insert rows atomically by planning them in a heap batch, logging each change, committing and applying from the log, so that SELECT * FROM t returns them.
notes: (D-09 path, shared later by UPDATE and DELETE) heap.Begin. For each row, the batch's PlanInsert, then log.Append(wal.Record{File: heap.File(), Data: change.Encode()}) at once (D-09 step 1). On any error: batch.Abort and log.Discard, so no page changes (step 2). Otherwise: log.Commit, batch.Commit (step 3), then read each record back from log.Committed(), storage.DecodeChange it and heap.Apply it (step 4), then log.Truncate. Rows are applied from the log's records, never from values held in memory, so Phase 7 changes only the log's constructor. All of it runs under the write lock. (Binding) Without a column list (test len(Insert.Columns) == 0; the parser gives nil), each row gives one value per column in declared order. With a list, the listed columns get the values in list order and every other column gets NULL. Row numbers in messages count from 1. Error order is as in PLAN.md's Phase 4 conventions: table, then column list, then rows in order (count before values, values left to right). Messages are those in PLAN.md's Phase 4 conventions table. (SELECT *) This step needs only `SELECT * FROM <table>;` with no alias, WHERE, ORDER BY or JOIN. It is a Volcano SeqScan (Open/Next/Close, D-08) over the heap with the catalog's current kinds, so rows written before an ALTER read with NULL padding (D-18). Result.Columns holds the column names in declared order, Rows the rows, and Count len(Rows). Tag is TagInsert with Count = rows inserted, and TagSelect. (Order) PLAN.md's Phase 4 result-order rule applies: SELECT * rows are compared as a multiset, never sorted (D-45). (Too large) A row whose inline part exceeds storage.MaxRowSize fails PlanInsert with an ExecError. Its Error() must still start with `exec error: `, and its text is not pinned.
files: internal/engine/engine.go, internal/engine/insert.go, internal/engine/apply.go, internal/engine/scan.go
interface:
- (no new exported API; Execute handles INSERT and SELECT *)
acceptance:
- WHEN battery lines 39 and 42 run, the INSERT SHALL give Tag TagInsert, Count 4 and Err nil. `SELECT * FROM users;` SHALL then give Tag TagSelect, Columns [id, name, age, city_id], Count 4, and exactly the four rows as a multiset, with Ben's age and Zoe's city_id == value.Null()
- WHEN a table has no rows (new, or after its only INSERT failed), SELECT * SHALL give its Columns, Rows of len 0, Count 0 and Err nil
- WHEN values are inserted and read back with SELECT *, each SHALL == its literal's value: Int(math.MinInt64), Int(math.MaxInt64), Int(0), Text(""), Text("L'Aquila"), Bool(true), Bool(false), and Null() in an INTEGER, a TEXT and a BOOLEAN column; TEXT of 255, 256, 257 and 100000 bytes; and a TEXT holding every byte 0x01–0xFF (with the quote doubled). Text("") and Null() SHALL stay distinct
- WHEN INSERT has a column list, each value SHALL go to the column named at its position, and every unlisted column SHALL read NULL: `INSERT INTO users (name, ID) VALUES ('Eve', 5);` gives [5, 'Eve', NULL, NULL] (battery line 182 gives [5, 'Eve', NULL, NULL] too). A list naming every column in reverse order SHALL store the row in declared order
- WHEN a row has the wrong number of values (without a list, other than the table's column count; with a list, other than the list's length), Err SHALL be a *dberr.BindError with Error() `bind error: INSERT row <k> has <n> values, expected <m>` (battery line 219: `… row 1 has 2 values, expected 4`), and no row of the statement SHALL be stored, including the rows before it
- WHEN the table doesn't exist, Err SHALL be `bind error: table "nope" does not exist`. WHEN a listed column doesn't exist, it SHALL be `bind error: column "nope" does not exist`. WHEN a column is listed twice in any case (`(id, ID)`), it SHALL be `bind error: column "id" specified more than once`. In each case nothing SHALL be stored
- WHEN a non-NULL value's kind differs from its column's kind, Err SHALL be a *dberr.TypeError with Error() `type error: column "<col>" is <COLUMN KIND> but the value is <VALUE KIND>` (battery line 220: `column "id" is INTEGER but the value is TEXT`; also Int into BOOLEAN and Bool into TEXT). NULL SHALL be accepted in every column. Nothing SHALL be stored even when only the last row is wrong
- WHEN a statement has several errors, the first in source order SHALL be reported: `INSERT INTO nope (a, a) VALUES ('x');` → the table; `INSERT INTO t (a, nope, a) VALUES (1);` → unknown column "nope"; `INSERT INTO t VALUES (1, 'x'), ('y');` on t(a INTEGER, b INTEGER) → row 1's TypeError for b; `INSERT INTO t VALUES (1), ('x', 'y', 'z');` → row 1's count error
- WHEN rows 1…k-1 of a multi-row INSERT are valid (k ≥ 2) and row k's storage.EncodeRow length is MaxRowSize+1 (TEXT values of at most 256 bytes each, so nothing spills), Err SHALL be a *dberr.ExecError whose Error() starts with `exec error: `, SELECT * SHALL return exactly the rows from before the statement, and the next valid INSERT SHALL succeed. Rows of exactly MaxRowSize and MaxRowSize-1 bytes SHALL be stored and read back (D-09: partial mutation on error)
- WHEN rows inserted into t(a INTEGER, b TEXT) are followed by `ALTER TABLE t ADD COLUMN c BOOLEAN;`, SELECT * SHALL give Columns [a, b, c] and the old rows [a, b, NULL]. A 2-value INSERT without a list SHALL then give `bind error: INSERT row 1 has 2 values, expected 3`, `INSERT INTO t (a, b) …` SHALL store c as NULL, and a 3-value row SHALL be stored whole (D-18)
- WHEN `DROP TABLE t; CREATE TABLE t (x TEXT);` follows inserts into t, SELECT * SHALL give Columns [x] and 0 rows. Between the DROP and the CREATE, INSERT and SELECT * on t SHALL give `bind error: table "t" does not exist`. WHEN a CREATE TABLE failed (unknown type), INSERT into that name SHALL give the same BindError (no catalog/data desync)
- WHEN one Execute call runs `CREATE TABLE t (a INTEGER); INSERT INTO t VALUES (1); INSERT INTO t VALUES ('x'); INSERT INTO t VALUES (2);`, the third SHALL fail and SELECT * SHALL return [1] and [2] (autocommit, D-42; D-13). WHEN 4 goroutines each run 25 INSERTs of 10 rows (100-byte TEXT, so the table spans several pages) while 4 goroutines run SELECT * repeatedly, every SELECT's Count SHALL be a multiple of 10, the final Count SHALL be 1000 with each inserted id exactly once, and the race detector SHALL report nothing (D-41)
acceptance command: go test -race -count=1 ./internal/engine
out of scope:
- SELECT column lists, aliases and qualified names (Step 32), ORDER BY (Step 33), WHERE (Steps 34–35) and JOIN (Phase 5). Tests SHALL use only `SELECT * FROM <table>;`
- UPDATE and DELETE (Steps 36–37)
- Index maintenance during apply (Phase 6, D-09 step 4)
- A failing Apply after COMMIT (in memory it cannot fail. Phase 7 restarts and replays, Step 18's out of scope)
- Output text (Step 39)
fix budget: 4
models: default

## Step 32: SELECT column lists and single-table name resolution
status: done
depends: 31
decisions: D-08, D-13, D-03, D-46
mode: single
goal: Bind a single-table SELECT's column list, with table names, aliases and qualified columns, and project each row to it.
notes: (Scope) The FROM table is known by its alias if it has one, otherwise by its name (GRAMMAR §3: once a table has an alias, only the alias qualifies its columns). A qualified column whose qualifier isn't that name gives `unknown table or alias "<qualifier>"`. An unqualified or correctly qualified column the table lacks gives `column "<name>" does not exist` or `column "<qualifier>.<name>" does not exist`, as written but folded to lowercase. Result.Columns holds the bare column names in select-list order. A column may appear more than once, and `*` expands to every column in declared order. (Joins) In Phase 4, a SELECT with any JOIN gives `exec error: joins are not supported yet` before anything is bound. Phase 5 supersedes this. (Order) The bind order is the JOIN check, then FROM, then the select list left to right. PLAN.md's Phase 4 result-order rule applies, so tests compare rows as a multiset. Messages are those in PLAN.md's Phase 4 conventions table.
files: internal/engine/bind.go, internal/engine/select.go, internal/engine/scan.go
interface:
- (no new exported API)
acceptance:
- WHEN `SELECT age, name FROM users;` runs on the battery fixture (lines 39 and 42), Columns SHALL be [age, name], and Rows SHALL be the multiset of each user's [age, name], with Ben's age NULL
- WHEN a column is selected more than once or out of declared order, `SELECT name, id, name FROM users;` SHALL give Columns [name, id, name] and each row's values in that order
- WHEN columns are qualified, `SELECT users.name FROM users;`, `SELECT u.name, U.AGE FROM Users u;` and `SELECT u.name FROM users U;` SHALL succeed with Columns [name], [name, age] and [name]; WHEN `SELECT * FROM users u;` runs, Columns SHALL be all four columns
- WHEN a table has an alias and a column is qualified by the table's name, `SELECT users.name FROM users u;` SHALL give a *dberr.BindError with Error() `bind error: unknown table or alias "users"`; `SELECT x.name FROM users;` SHALL give `bind error: unknown table or alias "x"`
- WHEN a column doesn't exist, battery line 216 SHALL give `bind error: column "nope" does not exist`, and `SELECT u.NOPE FROM users u;` SHALL give `bind error: column "u.nope" does not exist`
- WHEN the table doesn't exist, battery line 217 and `SELECT nope FROM nope;` SHALL give `bind error: table "nope" does not exist`. WHEN several select-list items are wrong, the leftmost SHALL be reported: `SELECT x.a, nope FROM users;` → the qualifier "x"; `SELECT nope, x.a FROM users;` → column "nope"
- WHEN a column, table and alias share names, `CREATE TABLE t (t INTEGER); INSERT INTO t VALUES (7); SELECT t, t.t FROM t;` SHALL give Columns [t, t] and the row [7, 7]; `SELECT cities.name FROM users cities;` SHALL return the users' names
- WHEN a SELECT has any JOIN (battery lines 112–142 and 215), Tag SHALL be TagSelect and Err SHALL be `exec error: joins are not supported yet`, even when its names are unknown (`SELECT nope FROM nope JOIN x ON a = b;`)
- WHEN `ALTER TABLE t ADD COLUMN c BOOLEAN;` runs, `SELECT c FROM t;` SHALL succeed afterwards, with NULL for old rows, where it gave `bind error: column "c" does not exist` before. WHEN t is dropped and created again with other columns, the same SELECT text SHALL bind to the new schema (D-13)
- WHEN a table holds 1000 rows across several pages, including TEXT of 100000 bytes, `SELECT b FROM t;` SHALL return 1000 rows with each value whole, and `SELECT a FROM t;` on an empty table SHALL return Columns [a] and 0 rows
acceptance command: go test -race -count=1 ./internal/engine
out of scope:
- ORDER BY (Step 33) and WHERE (Steps 34–35): tests SHALL NOT assert outcomes for SELECTs that have them
- Joins, ambiguity and multi-table scope (Phase 5, which supersedes the JOIN line)
- `.plan` (Step 38)
fix budget: 3
models: default

## Step 33: ORDER BY
status: done
depends: 32
decisions: D-08, D-05, D-45, D-46
mode: single
goal: Sort a single-table SELECT's rows by its ORDER BY keys, with PostgreSQL's NULL placement, as a Volcano Sort operator below the projection.
notes: (Semantics, GRAMMAR §3) value.Compare is the only ordering (D-05): integers numerically, TEXT byte by byte, FALSE before TRUE. ASC is the default and puts NULLs last; DESC reverses it, so NULLs come first. Later keys order rows only within ties of every earlier key. Rows that tie on every key may come in any order, so tests check only the positions tied rows occupy. Sort sits below the projection, so ORDER BY may name a column that isn't in the select list. ORDER BY columns bind like select-list columns (Step 32's rules and messages), after the select list. Sorting happens in memory in Phase 4. A spilled TEXT value compares by its whole value, not its inline prefix. Without WHERE until Step 34.
files: internal/engine/sort.go, internal/engine/bind.go, internal/engine/select.go
interface:
- (no new exported API)
acceptance:
- WHEN `SELECT * FROM users ORDER BY id;` runs on the battery fixture, Rows SHALL be ids 1, 2, 3, 1000 in that order; `ORDER BY id DESC` SHALL give 1000, 3, 2, 1
- WHEN an INTEGER column holds math.MinInt64, -1, 0, 1 and math.MaxInt64 in a shuffled order, ORDER BY SHALL return them ascending. A TEXT column holding '', 'B', 'a', 'ab' and 'é' SHALL come in that order, and a BOOLEAN column FALSE then TRUE
- WHEN the key column holds NULLs, `SELECT name FROM users ORDER BY age;` SHALL return Ada and Zoe in positions 1–2 (either order), then Cy, then Ben (NULLs last in ASC); `ORDER BY age DESC` SHALL return Ben first, then Cy, then Ada and Zoe
- WHEN ORDER BY has several keys, `ORDER BY age, name DESC` SHALL order by age and break ties by name descending: Zoe, Ada, Cy, Ben. A three-key ORDER BY over rows that tie on the first two keys SHALL order them by the third
- WHEN ORDER BY names a column that isn't in the select list, `SELECT name FROM users ORDER BY id;` SHALL return Columns [name] and the names Ada, Ben, Cy, Zoe in that order
- WHEN ORDER BY columns are qualified, `SELECT * FROM users u ORDER BY u.age;` SHALL succeed; `… FROM users u ORDER BY users.age;` SHALL give `bind error: unknown table or alias "users"`; `ORDER BY nope` SHALL give `bind error: column "nope" does not exist`; WHEN both the select list and ORDER BY are wrong, the select-list error SHALL be reported
- WHEN two spilled TEXT values share their first 256 bytes and differ after them, ORDER BY SHALL order them by the full value. WHEN ORDER BY names a column added by ALTER, the old rows (NULL) SHALL come last in ASC and first in DESC
- WHEN the same column is a key twice, `ORDER BY a, a DESC` SHALL order by a ascending, because the second key never breaks a tie. ORDER BY on an empty table SHALL return 0 rows, and on a one-row table that row
- WHEN 1000 rows with duplicate and NULL keys are inserted in a seeded random order across several pages, `ORDER BY k, id` (id unique) SHALL return them in exactly ascending (k, id) order, with the NULL-key rows last and Count 1000
acceptance command: go test -race -count=1 ./internal/engine
out of scope:
- WHERE (Steps 34–35): tests SHALL NOT assert outcomes for SELECTs with WHERE
- Sorting within a memory bound (D-32: Phase 7 decides whether a big sort must spill)
- `.plan` output of Sort (Step 38)
fix budget: 3
models: default

## Step 34: WHERE evaluation with three-valued logic
goal: Filter a single-table SELECT's rows by a well-typed WHERE: comparisons on each type, AND/OR truth tables over TRUE/FALSE/UNKNOWN (observed through `(x) IS NULL` and `(x) = FALSE`), IS [NOT] NULL, inclusive BETWEEN with its NULL behaviour, a BOOLEAN column or literal on its own, `WHERE NULL` (0 rows), and value equality on spilled TEXT (equal prefixes, different tails); battery lines 71–102 return exact sets. Mistyped expressions are Step 35's.

## Step 35: Type checks before execution
goal: Reject mistyped expressions with the pinned TypeErrors before any row is read, even on empty tables and in branches that never run (comparisons, BETWEEN, non-BOOLEAN WHERE/AND/OR operands); NULL is compatible with every type, a comparison yields BOOLEAN, and the first error in source order wins (BindError vs TypeError, left to right). value.Compare's `cannot compare kind 1 with kind 2` must never reach a user.

## Step 36: UPDATE through the D-09 log
goal: Update rows atomically through Step 31's D-09 path, with SET binding (the duplicate SET column BindError, GRAMMAR §4 row from 97281e7; unknown columns; type checks), a rows-matched count (even when values don't change; 0 when nothing matches), UNKNOWN WHERE rows untouched, a Halloween line (an UPDATE that forwards every row of a multi-page table while still matching its WHERE counts each row once), a partial-mutation line (the k-th matched row exceeding MaxRowSize changes nothing), SET on ALTER-padded rows, spilled values, and readers seeing all of an UPDATE or none.

## Step 37: DELETE through the D-09 log
goal: Delete rows atomically through Step 31's D-09 path: a rows-matched count, DELETE without WHERE keeping the table, UNKNOWN WHERE rows kept, deleted slots reused by a later INSERT with exact survivors, spilled and forwarded rows, and readers seeing all or none; no DELETE error can occur after binding, so partial mutation is covered by the error lines (nothing deleted).

## Step 38: `.plan` for single-table SELECTs, and the Phase 4 battery checkpoint
goal: Bind a `.plan` SELECT without executing it and return Plan lines in the Phase 4 conventions' `.plan` format (Project/Sort/Filter/SeqScan, with the pinned expression printing); also the whole battery on a fresh engine, with each statement's error kind as Phase 4 defines it (joins and CREATE INDEX give ExecErrors, section 8 its GRAMMAR §4 kinds) and DML counts, and 10000 seeded random scripts that never panic and give only the four error kinds.

## Step 39: Output format and the first golden files
goal: `internal/cli: func Format(r engine.Result) string` gives the output format in the Phase 4 conventions (aligned table, count and tag lines, error lines, plan lines), checked by the first golden files in `internal/cli/testdata`.

## Step 40: The CLI: script mode, REPL and `.exit;`/EOF
goal: `internal/cli: func Run(e *engine.Engine, in io.Reader, out io.Writer, interactive bool) error` plus a thin `cmd/lusql/main.go`: `lusql [file]` runs script mode for a file or piped stdin and the REPL on a terminal (prompts `lusql> ` and `   ...> `, buffering until the last token is `;`); errors go to stdout; exit code 0 except for I/O failures; `.exit;` and EOF both end normally, and EOF with an incomplete buffer reports `unterminated statement`; with a Phase 4 battery golden file (sections 1–3 and 6–9, ORDER BY added where a query returns several rows).
