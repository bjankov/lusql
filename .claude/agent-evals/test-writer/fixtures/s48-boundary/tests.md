## Interface

- internal/index: func (t *BTree) Delete(key value.Value, rid storage.RID) error

Existing API also used (unchanged, Step 47): index.NewBTree, BTree.File/Insert/Scan/Shape,
index.Bound, Cursor.Next/Close, index.MaxKeySize, index.KeySize; storage.NewMemPool,
Pool.Pinned/NumPages/DropFile, storage.RID; dberr.ExecError; value.Null/Int/Text/Bool/Compare.
Step 47's test helpers in btree_test.go (btNew, btInsert, btAll, btScan, btExpect, btSorted,
btSlice, btFill, btPattern, btFixedText, btSizes, btRandText, btRandBound, …) are reused; no
earlier test is changed.

## Tests (internal/index/btree_delete_test.go, package index_test)

Conventions:
- Every Delete goes through `bdDelete` / `bdDeleteFails`, which check `Pinned() == 0` right
  after the call (acceptance 11); failures are checked by kind (errors.As *dberr.ExecError).
- Every Shape check goes through `bdTrack.shape`: level sums, ≥ 2 children per inner node,
  leaf entries = n, no empty non-root leaf, and **NumPages ≤ the most nodes Shape has shown in
  that test + 1** (acceptance 10, second sentence). With C/Ci known (keys of one size) it also
  checks min fill ⌊C/2⌋ / ⌊Ci/2⌋ and no leaf above C (btFill). Step 47's btShape is not used
  after deletes, because its "NumPages ≤ current nodes + 1" no longer holds once pages are freed.
- C and Ci are found by inserting as Step 47 defines them (`bdCapacity`: ascending entries in
  a tree of their own; C = entries before the first split, Ci = most root children before a
  third level), and Ci is raised to any larger count Shape shows.
- Scans are compared in returned order against the model sorted by value, Page, Slot (D-45).
- Nothing pins which sibling is used or merge vs redistribute where both meet the minimum
  (unspecified 1), nor the mixed-size fill beyond "no non-root node empty" (unspecified 2).

| Test | Acceptance line |
|---|---|
| TestBTreeDeleteRemovesOnlyThatEntry | 1: each of Step 47's 20 special INTEGER entries deleted from a one-leaf tree (scan = others, bounded scan of its value); D-37 both ways ((30,{0,1}) deleted leaves (30,{0,3}) and vice versa); only entry of a one-leaf tree for INTEGER/TEXT ''/TEXT 1312 bytes/BOOLEAN → [[0]], empty scans, inserts again → [[1]]; TEXT leaf emptied one by one; multi-leaf INTEGER/BOOLEAN/TEXT with duplicates spanning leaves: first, last, random entries deleted, full and per-value scans after each |
| TestBTreeDeleteMisuseChangesNothing | 2: INTEGER/TEXT/BOOLEAN trees of 0, 1, 2, 5 and 3000 entries (the 3000 tree half deleted first, so merged): values never inserted (below, above, between, MinInt64/MaxInt64, a 1313-byte TEXT), held value with RID differing in Page only / Slot only / both, NULL key, keys of other kinds (and Kind(9)), held RID under another kind, entry already deleted (twice), any entry of an empty tree → ExecError, no pin, Scan and Shape unchanged; the deleted entry then inserts and deletes again |
| TestBTreeDeleteMergesTwoLeaves | 3: INTEGER (the line), plus fixed-size TEXT 100 and 1312 (same rule from the notes): keys 1…C+1 ascending → highest deleted to right = ⌊C/2⌋, lowest to left = ⌊C/2⌋ → [[2] [⌊C/2⌋ ⌊C/2⌋]]; one more delete (left lowest, left highest, right lowest = separator, right highest) → [[2⌊C/2⌋−1]], Scan in order, every value found by a bounded Scan; growing again reuses the freed page |
| TestBTreeDeleteRedistributesLeaves | 4: INTEGER (the line) and TEXT 100 (both have ⌊C/2⌋−1+C > C, so a merge can't fit; TEXT 1312 has C = 3, where a merge fits, so it is left out per unspecified 1): fill right leaf to C, delete lowest (or the left leaf's highest) until the underflowing delete → [[2] [x y]], x, y ≥ ⌊C/2⌋, x + y = ⌊C/2⌋−1+C; Scan in order after each delete; the separator is right (point, from-value and below-value Scans for every key); then delete down to [[0]] |
| TestBTreeDeleteFourLargestKeys | 5: the four 1312-byte keys ([[2] [2 2]]) deleted in all 24 orders: Scan (whole keys) after each, [[1]] with one left, [[0]] at the end, min fill (C = 3) |
| TestBTreeDeleteAllOfHundredThousand | 6: 100000 INTEGER entries (pairs of equal values), random insert, ≥ 3 levels; deleted in seeded random order; Shape consistent incl. min fill after each of the first 2000 and every 1000th; height never grows; full Scan = model every 10000th; last → [[0]]; 3000 inserts afterwards work |
| TestBTreeDeleteHalfThenRangeScans | 7: 100000 INTEGER entries (triples of equal values), half deleted in random order; full Scan = survivors; 300 random range Scans (incl/excl, unbounded, bounds on deleted values) = model |
| TestBTreeDeleteManyEntriesOfOneValue | 8: 5000 entries of value 7 (plus 40 each of 6 and 8): after each delete, Scan [7, 7] = remaining RIDs in RID order, Shape consistent with min fill; neighbours unchanged |
| TestBTreeDeleteRandomOpsMatchModel | 9: 100000 ops (55/35/5/5) on INTEGER 0–50, TEXT 0–1312 bytes (both extremes, short and long keys mixed) and BOOLEAN trees; every 1000 ops full Scan + 20 range Scans = model, Shape consistent (min fill for INTEGER/BOOLEAN, non-empty nodes for TEXT); ExecError exactly when the model expects; ≥ 10000 entries held at the end |
| TestBTreeDeleteAllAndReinsertReusesPages | 10: 50000 INTEGER entries, random and ascending orders: delete all, reinsert in the same order, NumPages ≤ value after the first round; full Scan exact |
| (bdTrack.shape everywhere) | 10: NumPages ≤ most nodes shown + 1 at every Shape check |
| (bdDelete/bdDeleteFails everywhere), TestBTreeDeleteOnDroppedFileLeavesNoPin | 11: Pinned == 0 after every Delete, success or error (also on a dropped file, where Delete must fail) |

Error paths: TestBTreeDeleteMisuseChangesNothing, the absent-delete ops of
TestBTreeDeleteRandomOpsMatchModel, TestBTreeDeleteOnDroppedFileLeavesNoPin.

### Note for the implementer: extra Shape checks in TestBTreeDeleteRandomOpsMatchModel

Between its 1000-op checks the tree shrinks and grows, so its peak node count can fall
between two checks; a correct free-list tree then has NumPages = peak + 1 > "most nodes
shown" + 1. So the test also checks Shape after every op that grew NumPages. A tree that
takes freed pages before allocating grows its file only when every page but the meta page
(one extra page is allowed) is a live node, so that check sees the peak. In practice: allocate
from the pool only when the free list is empty, and never allocate a page that the same
operation frees again.

## Checked against a throwaway reference (removed)

A rough Delete (byte-based underflow, merge if the pair fits else redistribute by
splitAt, parent split if a bigger separator doesn't fit, free list in the meta page) passed
everything; whole package under -race ≈ 180 s (the Step 46 hash tests take ≈ 90 s of it).
Ten hand mutations were each caught: no page reuse, page never freed, wrong leaf link on
merge/redistribution, leaf underflow threshold ±1, inner underflow −1, no root collapse,
stale separator after redistribution, deleting a neighbour when the entry is absent.
