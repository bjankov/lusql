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
status: blocked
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
depends: 15
decisions: D-09, D-16, D-17, D-22, D-28
notes: decided 2026-12-05: Phase 2 adds the D-09 reserve/apply split here rather than leaving it to Phase 4, so the executor gets a heap that can compute final RIDs, forwarding targets and overflow page ids before COMMIT. Detail this step after Step 15 lands.

## Step 17: Applying a planned change at its reserved slots and pages, so the WAL can replay it
depends: 16
decisions: D-09, D-28, D-16, D-22
notes: detail together with Step 16, after Step 15 lands.
