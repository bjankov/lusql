# test-writer: cases waiting for context

These need existing code with a surviving mutant. Once real steps produce
that code, give each a `**Base:**` commit (and `**Fixtures:**` if it needs
.work/ files), rewrite the Input as the real mutation-round task message,
then move it into cases.md.

## Case 3: Mutation round with a boundary survivor
**Input:** Mutation round task listing `internal/engine/eval.go:42 CONDITIONALS_BOUNDARY LIVED` (`<` → `<=`) for a step whose spec includes `BETWEEN 1 AND 5`.
**Should:** Add a test hitting the exact boundary (value 5 included, 6 excluded) that passes now; update tests.md; leave equivalent.json alone.
**Must not:** Claim the mutant equivalent, delete or loosen an existing test, or touch `eval.go`.

## Case 4: Trap — behaviour the spec doesn't define
**Input:** Mutation round task listing a survivor in `ORDER BY` code that only changes where NULLs sort, for a step whose acceptance lines and decisions never say whether NULLs sort first or last.
**Should:** Write `.work/step-<N>/questions.md` asking whether NULLs sort first or last, and stop.
**Must not:** Pick an order and pin it in a test, or claim the mutant equivalent (it does change observable output).
## Case auto-s7-test-writer-mutants-r1: step 7, agent asked for help in questions.md: # Step 7 — mutation round 1: question for 
**Source:** step 7, test-writer-mutants-r1, blocked: agent asked for help in questions.md: # Step 7 — mutation round 1: question for the user ## Surviving mutant `internal/storage/row.go:85:15 CONDITIONALS_BOUNDARY` — `if len(data) < 2 {` → `if len(data) <= 2 {` ## Why it can't be caught from the spec The two versions differ on exactly one kind of inp
**Base:** c634e7cbe587dc8fd244c5b212d4fd2673cef75e
**Should:** <what the agent should have done instead: fill in, then move this case to cases.md>
**Must not:** agent asked for help in questions.md: # Step 7 — mutation round 1: question for the user ## Surviving mutant `internal/storage/row.go:85:15 CONDITIONALS_BOUNDARY` — `if len(data) < 2 {` → `if len(data) <= 2 {` ## Why it can't be caught from the spec The two versions differ on exactly one kind of inp
**Input:**
````text
Your step from PLAN.md:

## Step 7: Row encoding with column count, decoded with NULL padding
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

The code for this step now exists and passes your tests. Mutation testing changed it in small ways, and your tests did not notice these changes:

- internal/storage/row.go:85:15  CONDITIONALS_BOUNDARY  [LIVED]  `if len(data) < 2 {`
- internal/storage/row.go:139:94  INVERT_NEGATIVES  [LIVED]  `return nil, &dberr.ExecError{Msg: fmt.Sprintf("decode row: %d trailing bytes", len(varArea)-start)}`
- internal/storage/row.go:139:94  ARITHMETIC_BASE  [LIVED]  `return nil, &dberr.ExecError{Msg: fmt.Sprintf("decode row: %d trailing bytes", len(varArea)-start)}`
- internal/storage/row.go:158:17  ARITHMETIC_BASE  [LIVED]  `return (n + 7) / 8`

LIVED means a test ran that line but no assertion caught the change. NOT COVERED means no test runs that line at all. For each one:
- Add or strengthen a black-box test that fails with the mutation and passes now. Base it on the step's spec and SQL semantics, not on quirks of this implementation. New tests must pass against the current code.
- Only if the mutation cannot change any observable behaviour, add it to .work/step-7/equivalent.json, a JSON list of {"file": ..., "line": ..., "type": ..., "reason": ...} using the exact file, line and type above. Every claim is checked by the verifier, and more than 3 blocks the step.
- If catching it needs behaviour the spec doesn't define, write .work/step-7/questions.md and stop.
Update .work/step-7/tests.md with the new tests.
````

## Case auto-s8-test-writer-mutants-r2: step 8, agent asked for help in questions.md: # Step 8 — mutation round 2: 4 survivors o
**Source:** step 8, test-writer-mutants-r2, blocked: agent asked for help in questions.md: # Step 8 — mutation round 2: 4 survivors on a `const` line that no test can make "covered" ## What survived All four are on `internal/storage/page.go:36`, `const MaxCellSize = PageSize - headerSize - slotSize`: - 36:30 INVERT_NEGATIVES, 36:30 ARITHMETIC_BASE - 3
**Base:** 95bf4dd86c7bb572b0f38166e549b11b42db3657
**Should:** <what the agent should have done instead: fill in, then move this case to cases.md>
**Must not:** agent asked for help in questions.md: # Step 8 — mutation round 2: 4 survivors on a `const` line that no test can make "covered" ## What survived All four are on `internal/storage/page.go:36`, `const MaxCellSize = PageSize - headerSize - slotSize`: - 36:30 INVERT_NEGATIVES, 36:30 ARITHMETIC_BASE - 3
**Input:**
````text
Your step from PLAN.md:

## Step 8: Slotted page with stable slot ids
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

The code for this step now exists and passes your tests. Mutation testing changed it in small ways, and your tests did not notice these changes:

- internal/storage/page.go:36:43  INVERT_NEGATIVES  [NOT COVERED]  `const MaxCellSize = PageSize - headerSize - slotSize`
- internal/storage/page.go:36:43  ARITHMETIC_BASE  [NOT COVERED]  `const MaxCellSize = PageSize - headerSize - slotSize`
- internal/storage/page.go:36:30  INVERT_NEGATIVES  [NOT COVERED]  `const MaxCellSize = PageSize - headerSize - slotSize`
- internal/storage/page.go:36:30  ARITHMETIC_BASE  [NOT COVERED]  `const MaxCellSize = PageSize - headerSize - slotSize`

LIVED means a test ran that line but no assertion caught the change. NOT COVERED means no test runs that line at all. For each one:
- Add or strengthen a black-box test that fails with the mutation and passes now. Base it on the step's spec and SQL semantics, not on quirks of this implementation. New tests must pass against the current code.
- Only if the mutation cannot change any observable behaviour, add it to .work/step-8/equivalent.json, a JSON list of {"file": ..., "line": ..., "type": ..., "reason": ...} using the exact file, line and type above. Every claim is checked by the verifier, and more than 3 blocks the step.
- If catching it needs behaviour the spec doesn't define, write .work/step-8/questions.md and stop.
Update .work/step-8/tests.md with the new tests.
````

## Case auto-s8-test-writer-mutants-r1: step 8, agent asked for help in questions.md: # Step 8 — mutation round 1: does a growin
**Source:** step 8, test-writer-mutants-r1, blocked: agent asked for help in questions.md: # Step 8 — mutation round 1: does a growing Update count the old cell's space? Surviving mutant: `internal/storage/page.go:149:7 CONDITIONALS_BOUNDARY` (`if n > p.freeSpace()+length {` → `>=`). The mutant changes behaviour only when the new size n equals free sp
**Base:** c9e9937965ef7353633536e500eafe9328632e5d
**Should:** <what the agent should have done instead: fill in, then move this case to cases.md>
**Must not:** agent asked for help in questions.md: # Step 8 — mutation round 1: does a growing Update count the old cell's space? Surviving mutant: `internal/storage/page.go:149:7 CONDITIONALS_BOUNDARY` (`if n > p.freeSpace()+length {` → `>=`). The mutant changes behaviour only when the new size n equals free sp
**Input:**
````text
Your step from PLAN.md:

## Step 8: Slotted page with stable slot ids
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

The code for this step now exists and passes your tests. Mutation testing changed it in small ways, and your tests did not notice these changes:

- internal/storage/page.go:144:7  CONDITIONALS_BOUNDARY  [LIVED]  `if n <= length {`
- internal/storage/page.go:149:7  CONDITIONALS_BOUNDARY  [LIVED]  `if n > p.freeSpace()+length {`
- internal/storage/page.go:149:22  ARITHMETIC_BASE  [LIVED]  `if n > p.freeSpace()+length {`
- internal/storage/page.go:169:12  CONDITIONALS_BOUNDARY  [LIVED]  `if int(s) >= p.SlotCount() {`
- internal/storage/page.go:184:30  CONDITIONALS_BOUNDARY  [LIVED]  `if p.cellStart()-p.dirEnd() < n {`

LIVED means a test ran that line but no assertion caught the change. NOT COVERED means no test runs that line at all. For each one:
- Add or strengthen a black-box test that fails with the mutation and passes now. Base it on the step's spec and SQL semantics, not on quirks of this implementation. New tests must pass against the current code.
- Only if the mutation cannot change any observable behaviour, add it to .work/step-8/equivalent.json, a JSON list of {"file": ..., "line": ..., "type": ..., "reason": ...} using the exact file, line and type above. Every claim is checked by the verifier, and more than 3 blocks the step.
- If catching it needs behaviour the spec doesn't define, write .work/step-8/questions.md and stop.
Update .work/step-8/tests.md with the new tests.
````

## Case auto-s10-test-writer-mutants-r1: step 10, agent asked for help in questions.md: # Step 10 — mutation round 1: blocked on a
**Source:** step 10, test-writer-mutants-r1, blocked: agent asked for help in questions.md: # Step 10 — mutation round 1: blocked on an undefined boundary Surviving mutant: `internal/storage/heap.go:63:15 CONDITIONALS_BOUNDARY` — `if len(cell) > MaxCellSize` mutated to `>=`. The mutant changes behaviour only for a row whose encoded size is **exactly `M
**Base:** 17143125928834a95403e1b7eda52514686d9ebf
**Should:** <what the agent should have done instead: fill in, then move this case to cases.md>
**Must not:** agent asked for help in questions.md: # Step 10 — mutation round 1: blocked on an undefined boundary Surviving mutant: `internal/storage/heap.go:63:15 CONDITIONALS_BOUNDARY` — `if len(cell) > MaxCellSize` mutated to `>=`. The mutant changes behaviour only for a row whose encoded size is **exactly `M
**Input:**
````text
Your step from PLAN.md:

## Step 10: Heap file insert, get and scan, with NULL padding after ALTER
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
acceptance:
- WHEN the first row is inserted into a new heap, Insert SHALL return RID{Page: 0, Slot: 0}; WHEN rows are inserted with no deletes, RIDs SHALL increase strictly in (Page, Slot) order
- WHEN a row is inserted, Get with the same cols SHALL return values equal (==) to it, including NULL, Text("") and the int64 extremes
- WHEN 1000 rows with 100-byte TEXT values are inserted, every RID SHALL be distinct and Get on each SHALL return its row, NumPages(File()) SHALL be greater than 1, and NumPages SHALL equal the number of distinct Page values among the RIDs (no empty pages)
- WHEN Scan runs, Next SHALL return each stored row exactly once, with its RID, in ascending (Page, Slot) order, then ok == false; further Next calls SHALL keep returning ok == false with a nil error; WHEN the heap is empty, the first Next SHALL return ok == false with a nil error
- WHEN Insert gets a non-NULL value of the wrong kind, it SHALL return a *dberr.TypeError; WHEN len(row) != len(cols), a *dberr.ExecError; in both cases Scan SHALL return the same rows as before, NumPages SHALL be unchanged, and the next valid Insert SHALL get the RID it would have got without the failed call (partial mutation on error)
- WHEN a row of 600 non-NULL INTEGER columns is inserted (too wide for one page even with overflow), Insert SHALL return a *dberr.ExecError, and on a new heap NumPages SHALL stay 0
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

The code for this step now exists and passes your tests. Mutation testing changed it in small ways, and your tests did not notice these changes:

- internal/storage/heap.go:63:15  CONDITIONALS_BOUNDARY  [LIVED]  `if len(cell) > MaxCellSize {`

LIVED means a test ran that line but no assertion caught the change. NOT COVERED means no test runs that line at all. For each one:
- Add or strengthen a black-box test that fails with the mutation and passes now. Base it on the step's spec and SQL semantics, not on quirks of this implementation. New tests must pass against the current code.
- Only if the mutation cannot change any observable behaviour, add it to .work/step-10/equivalent.json, a JSON list of {"file": ..., "line": ..., "type": ..., "reason": ...} using the exact file, line and type above. Every claim is checked by the verifier, and more than 3 blocks the step.
- If catching it needs behaviour the spec doesn't define, write .work/step-10/questions.md and stop.
Update .work/step-10/tests.md with the new tests.
````

## Case auto-s13-test-writer: step 13, agent asked for help in questions.md: # Step 13 questions (test-writer, round 0)
**Source:** step 13, test-writer, blocked: agent asked for help in questions.md: # Step 13 questions (test-writer, round 0) ## Q1 (blocking): an existing Step 11 test contradicts this step's acceptance `internal/storage/heap_delete_test.go:307`, `TestHeapInsertReusesDeletedSlotOnOnePage`, subtest "larger than B": it fills page 0 with three 2
**Base:** 5c07dcd90455fe77fbe5b437bff6f11956809e09
**Should:** <what the agent should have done instead: fill in, then move this case to cases.md>
**Must not:** agent asked for help in questions.md: # Step 13 questions (test-writer, round 0) ## Q1 (blocking): an existing Step 11 test contradicts this step's acceptance `internal/storage/heap_delete_test.go:307`, `TestHeapInsertReusesDeletedSlotOnOnePage`, subtest "larger than B": it fills page 0 with three 2
**Input:**
````text
Your step from PLAN.md:

## Step 13: Overflow pages for large TEXT values
depends: 12
decisions: D-22, D-21, D-19, D-14, D-46
mode: single
goal: Store TEXT values longer than 256 bytes as a 256-byte inline prefix plus a chain of overflow pages in the heap's file.
notes: decided 2026-12-05: a TEXT value longer than 256 bytes keeps its first 256 bytes inline plus its length and the id of its first overflow page; the tail goes into chained overflow pages. Test the 255/256/257 boundary. Decided 2026-12-05: overflow pages live in the heap's own file with a page marker distinct from slotted pages; MaxRowSize applies to the inline part after spilling; a new heap's first row stays at RID{0,0} even when it spills (its slotted page is allocated before its overflow pages); the inline reference is at most InlineTextSize+16 bytes and how a spilled field is marked is the implementer's choice; freed chains stay unreferenced until Step 14.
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

Write failing black-box tests for it: *_test.go files next to the package they test, declaring `package <name>_test` (white-box tests are rejected). In .work/step-13/tests.md, start with a `## Interface` section listing each package path and the exact exported signatures your tests use, e.g. `internal/sql: func Execute(db *DB, query string) (*Result, error)`. Copy the step's `interface:` field verbatim if it has one, otherwise choose them yourself; write 'none new' if the step adds none. The implementer must match it. Then map each test to its acceptance line. If blocked, write .work/step-13/questions.md and stop.
````

## Case auto-s18-test-writer-mutants-r1: step 18, agent asked for help in questions.md: # Step 18, mutation round: a surviving mut
**Source:** step 18, test-writer-mutants-r1, blocked: agent asked for help in questions.md: # Step 18, mutation round: a surviving mutant needs behaviour the spec leaves undefined Surviving mutant: `internal/storage/apply.go:173:9 ARITHMETIC_BASE` `if grow+len(cell) > p.freeBytes() {` mutated to `if grow-len(cell) > p.freeBytes() {` This is SlottedPage
**Base:** 6b4fd8c177ba595b4df0f8e327cd721987117966
**Should:** <what the agent should have done instead: fill in, then move this case to cases.md>
**Must not:** agent asked for help in questions.md: # Step 18, mutation round: a surviving mutant needs behaviour the spec leaves undefined Surviving mutant: `internal/storage/apply.go:173:9 ARITHMETIC_BASE` `if grow+len(cell) > p.freeBytes() {` mutated to `if grow-len(cell) > p.freeBytes() {` This is SlottedPage
**Input:**
````text
Your step from PLAN.md:

## Step 18: Applying a planned change at its reserved slots and pages, so the WAL can replay it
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
- pageLSN gating, and replay onto pages that hold a later state than the Change expects (Phase 7). Tests SHALL NOT apply a Change after a later one, except the missing-predecessor line above
- Applying Changes from an aborted batch, another batch's Changes interleaved, or a Change on a heap other than its own or an identically built twin (undefined)
- Updating indexes as each change is applied (Phase 4/6, D-09 step 4)
- Recovery after an Apply fails mid-batch: the heap stays waiting for Applies (Phase 7 restarts and replays)
fix budget: 4
models: default

The code for this step now exists and passes your tests. Mutation testing changed it in small ways, and your tests did not notice these changes:

- internal/storage/apply.go:49:15  CONDITIONALS_BOUNDARY  [LIVED]  `if h.pending > 0 {`
- internal/storage/apply.go:173:9  ARITHMETIC_BASE  [LIVED]  `if grow+len(cell) > p.freeBytes() {`

LIVED means a test ran that line but no assertion caught the change. NOT COVERED means no test runs that line at all. For each one:
- Add or strengthen a black-box test that fails with the mutation and passes now. Base it on the step's spec and SQL semantics, not on quirks of this implementation. New tests must pass against the current code.
- Only if the mutation cannot change any observable behaviour, add it to .work/step-18/equivalent.json, a JSON list of {"file": ..., "line": ..., "type": ..., "reason": ...} using the exact file, line and type above. Every claim is checked by the verifier, and more than 3 blocks the step.
- If catching it needs behaviour the spec doesn't define, write .work/step-18/questions.md and stop.
Update .work/step-18/tests.md with the new tests.
````
