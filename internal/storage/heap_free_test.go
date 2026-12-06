package storage_test

import (
	"fmt"
	"math/rand"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// Step 14: overflow pages freed by Delete and Update go on an in-memory
// free-page list that later page allocations draw from (D-22, D-17, D-46).
// Helpers shared with overflow_test.go, heap_test.go, heap_delete_test.go and
// heap_update_test.go (heapNew, ovModel, updPack, ...).
//
// Which free page an overflow chain takes is unspecified, so tests only count
// pages; the one ordered case is a new slotted page, which takes the lowest
// free page id. A TEXT of fpMax(k) bytes needs exactly k overflow pages, as
// does one of fpMin(k) bytes.

// --- helpers ----------------------------------------------------------------

var fpT16 = ovTextCols(16)

// fpMax is the longest TEXT needing exactly k overflow pages.
func fpMax(k int) int { return 256 + k*ovO }

// fpMin is the shortest TEXT needing exactly k overflow pages (k >= 1).
func fpMin(k int) int { return 256 + (k-1)*ovO + 1 }

func fpWantPages(t *testing.T, p *storage.Pool, h *storage.Heap, want int, what string) {
	t.Helper()
	if n := heapPages(t, p, h); n != want {
		t.Fatalf("%s: NumPages = %d, want %d", what, n, want)
	}
}

// fpNotSlotted returns, in ascending order, the pages of h that
// LoadSlottedPage refuses; each refusal must be a *dberr.ExecError.
func fpNotSlotted(t *testing.T, p *storage.Pool, h *storage.Heap, when string) []storage.PageID {
	t.Helper()
	var out []storage.PageID
	for id := 0; id < heapPages(t, p, h); id++ {
		_, err := storage.LoadSlottedPage(updPageBytes(t, p, h, storage.PageID(id)))
		if err != nil {
			heapWantErr[*dberr.ExecError](t, fmt.Sprintf("%s: LoadSlottedPage(page %d)", when, id), err)
			out = append(out, storage.PageID(id))
		}
	}
	return out
}

// fpLong is a 16-TEXT row whose first value is a TEXT of n bytes and the rest
// NULL.
func fpLong(seed, n int) []value.Value {
	row := make([]value.Value, 16)
	row[0] = value.Text(ovBytes(seed, n))
	return row
}

// fpShort16 is a small 16-TEXT row.
func fpShort16(seed int) []value.Value {
	row := make([]value.Value, 16)
	row[0] = value.Text(fmt.Sprintf("short-%04d", seed))
	return row
}

// fpWide is a 16-TEXT row with no value over 256 bytes (so nothing spills)
// whose EncodeRow output is exactly n bytes.
func fpWide(t *testing.T, seed, n int) []value.Value {
	t.Helper()
	for base := 256; base >= 0; base-- {
		for last := 0; last <= 256; last++ {
			row := make([]value.Value, 16)
			for i := 0; i < 15; i++ {
				row[i] = value.Text(ovBytes(seed*31+i, base))
			}
			row[15] = value.Text(ovBytes(seed*31+15, last))
			enc, err := storage.EncodeRow(fpT16, row)
			if err != nil {
				t.Fatalf("EncodeRow: %v", err)
			}
			if len(enc) == n {
				return row
			}
		}
	}
	t.Fatalf("test bug: no 16-TEXT row encodes to %d bytes", n)
	return nil
}

// fpIns inserts row, records it in m and returns its RID.
func fpIns(t *testing.T, p *storage.Pool, h *storage.Heap, m *ovModel, row []value.Value) storage.RID {
	t.Helper()
	rid := heapInsert(t, p, h, m.cols, row)
	if _, ok := m.rows[rid]; ok {
		t.Fatalf("Insert returned the RID %v of a live row", rid)
	}
	m.add(rid, row)
	return rid
}

func fpDel(t *testing.T, p *storage.Pool, h *storage.Heap, m *ovModel, rid storage.RID) {
	t.Helper()
	heapDelete(t, p, h, rid)
	delete(m.rows, rid)
}

func fpUpd(t *testing.T, p *storage.Pool, h *storage.Heap, m *ovModel, rid storage.RID, row []value.Value) {
	t.Helper()
	updUpdate(t, p, h, m.cols, rid, row)
	m.add(rid, row)
	heapWantRow(t, fmt.Sprintf("Get(%v) after Update", rid), heapGet(t, p, h, m.cols, rid), row)
}

// fpInsWant inserts row and checks NumPages grew by exactly grow.
func fpInsWant(t *testing.T, p *storage.Pool, h *storage.Heap, m *ovModel, row []value.Value, grow int, what string) storage.RID {
	t.Helper()
	n := heapPages(t, p, h)
	rid := fpIns(t, p, h, m, row)
	fpWantPages(t, p, h, n+grow, what)
	heapWantRow(t, what+": Get", heapGet(t, p, h, m.cols, rid), row)
	return rid
}

// --- acceptance 1: Delete then Insert ------------------------------------------

func TestFreeDeleteThenInsertReusesPages(t *testing.T) {
	for _, k := range []int{2, 3} {
		for _, sLen := range []int{fpMin(k), fpMax(k)} {
			cases := []struct {
				name string
				tLen int
				grow int
			}{
				{"k-1 pages (longest)", fpMax(k - 1), 0},
				{"k-1 pages (shortest)", fpMin(k - 1), 0},
				{"k pages (shortest)", fpMin(k), 0},
				{"k pages (longest)", fpMax(k), 0},
				{"k+1 pages (shortest)", fpMin(k + 1), 1},
				{"k+1 pages (longest)", fpMax(k + 1), 1},
			}
			for _, c := range cases {
				t.Run(fmt.Sprintf("k=%d deleted len %d, insert %s", k, sLen, c.name), func(t *testing.T) {
					p, h := heapNew(t)
					m := ovNewModel(heapIT, nil)
					fpIns(t, p, h, m, ovRow(1, "first"))
					s := fpIns(t, p, h, m, ovRow(2, ovHeaderCopies(t, 2, sLen)))
					fpIns(t, p, h, m, ovRow(3, "third"))
					fpDel(t, p, h, m, s)
					m.check(t, p, h, "after Delete")
					fpInsWant(t, p, h, m, ovRow(4, ovAllBytes(4, c.tLen)), c.grow, "Insert after Delete")
					m.check(t, p, h, "after Insert")
				})
			}
		}
	}
	t.Run("row with two spilled values", func(t *testing.T) {
		// 2 + 1 overflow pages are freed by one Delete.
		for _, grow := range []int{0, 1} {
			p, h := heapNew(t)
			m := ovNewModel(ovIT2, nil)
			fpIns(t, p, h, m, []value.Value{value.Int(1), value.Text("a"), value.Null()})
			s := fpIns(t, p, h, m, []value.Value{value.Int(2), value.Text(ovBytes(2, fpMax(2))), value.Text(ovBytes(3, fpMin(1)))})
			fpDel(t, p, h, m, s)
			fpInsWant(t, p, h, m, []value.Value{value.Int(3), value.Text(ovBytes(4, fpMax(3+grow))), value.Null()}, grow, fmt.Sprintf("Insert needing %d", 3+grow))
			m.check(t, p, h, "after Insert")
		}
	})
	t.Run("freed pages split over several inserts", func(t *testing.T) {
		p, h := heapNew(t)
		m := ovNewModel(ovIT2, nil)
		fpIns(t, p, h, m, []value.Value{value.Int(1), value.Text("a"), value.Null()})
		s := fpIns(t, p, h, m, []value.Value{value.Int(2), value.Text(ovBytes(2, fpMax(4))), value.Null()})
		fpIns(t, p, h, m, []value.Value{value.Int(3), value.Text("c"), value.Null()})
		fpDel(t, p, h, m, s)
		fpInsWant(t, p, h, m, []value.Value{value.Int(4), value.Text(ovBytes(4, fpMin(1))), value.Text(ovBytes(5, fpMax(1)))}, 0, "Insert needing 2 of 4")
		fpInsWant(t, p, h, m, []value.Value{value.Int(5), value.Text(ovBytes(6, fpMin(2))), value.Null()}, 0, "Insert needing 2 of 2 left")
		fpInsWant(t, p, h, m, []value.Value{value.Int(6), value.Text(ovBytes(7, fpMin(1))), value.Null()}, 1, "Insert needing 1, none left")
		m.check(t, p, h, "after Inserts")
	})
}

// Free pages belong to the heap that freed them: page ids are per file.
func TestFreePagesStayWithTheirHeap(t *testing.T) {
	p := storage.NewMemPool()
	a, b := heapOn(t, p), heapOn(t, p)
	ma, mb := ovNewModel(heapIT, nil), ovNewModel(heapIT, nil)
	fpIns(t, p, a, ma, ovRow(1, "a"))
	s := fpIns(t, p, a, ma, ovRow(2, ovBytes(2, fpMax(3))))
	fpIns(t, p, b, mb, ovRow(1, "b"))
	fpDel(t, p, a, ma, s)
	na := heapPages(t, p, a)
	fpInsWant(t, p, b, mb, ovRow(3, ovBytes(3, fpMax(3))), 3, "Insert into the other heap")
	fpWantPages(t, p, a, na, "freeing heap after the other heap's Insert")
	fpInsWant(t, p, a, ma, ovRow(4, ovBytes(4, fpMax(3))), 0, "Insert into the freeing heap")
	ma.check(t, p, a, "heap a")
	mb.check(t, p, b, "heap b")
}

// --- acceptance 2: Update to an unspilled value ----------------------------------

func TestFreeUpdateToShortFreesChain(t *testing.T) {
	for _, k := range []int{1, 3} {
		for _, newLen := range []int{256, 255, 0, 257} {
			t.Run(fmt.Sprintf("k=%d to len %d", k, newLen), func(t *testing.T) {
				p, h := heapNew(t)
				m := ovNewModel(heapIT, nil)
				fpIns(t, p, h, m, ovRow(1, "first"))
				s := fpIns(t, p, h, m, ovRow(2, ovHeaderCopies(t, 2, fpMax(k))))
				fpIns(t, p, h, m, ovRow(3, "third"))
				n := heapPages(t, p, h)
				fpUpd(t, p, h, m, s, ovRow(20, ovBytes(20, newLen)))
				if newLen <= 256 {
					fpWantPages(t, p, h, n, "Update to an unspilled value")
				}
				m.check(t, p, h, "after Update")
				fpInsWant(t, p, h, m, ovRow(4, ovAllBytes(4, fpMax(k))), 0, "Insert needing k")
				fpInsWant(t, p, h, m, ovRow(5, ovAllBytes(5, fpMin(1))), 1, "Insert needing 1 more")
				m.check(t, p, h, "after Inserts")
			})
		}
	}
	t.Run("one of two spilled values", func(t *testing.T) {
		p, h := heapNew(t)
		m := ovNewModel(ovIT2, nil)
		s := fpIns(t, p, h, m, []value.Value{value.Int(1), value.Text(ovBytes(1, fpMax(2))), value.Text(ovBytes(2, fpMax(1)))})
		fpUpd(t, p, h, m, s, []value.Value{value.Int(1), value.Text(ovBytes(3, 256)), value.Text(ovBytes(2, fpMax(1)))})
		fpInsWant(t, p, h, m, []value.Value{value.Int(2), value.Text(ovBytes(4, fpMax(2))), value.Null()}, 0, "Insert needing 2")
		fpInsWant(t, p, h, m, []value.Value{value.Int(3), value.Text(ovBytes(5, fpMax(1))), value.Null()}, 1, "Insert needing 1 more")
		m.check(t, p, h, "after Inserts")
	})
}

// --- acceptance 3: repeated same-length updates ------------------------------------

func TestFreeRepeatedSameLengthUpdates(t *testing.T) {
	run := func(t *testing.T, p *storage.Pool, h *storage.Heap, m *ovModel, rid storage.RID, rowFor func(i int) []value.Value) {
		t.Helper()
		var first int
		var last []value.Value
		for i := 1; i <= 100; i++ {
			last = rowFor(i)
			updUpdate(t, p, h, m.cols, rid, last)
			m.add(rid, last)
			n := heapPages(t, p, h)
			if i == 1 {
				first = n
			} else if n != first {
				t.Fatalf("NumPages after update %d = %d, after the first = %d", i, n, first)
			}
			if i%10 == 0 {
				heapWantRow(t, fmt.Sprintf("Get after update %d", i), heapGet(t, p, h, m.cols, rid), last)
			}
		}
		heapWantRow(t, "Get after the 100th update", heapGet(t, p, h, m.cols, rid), last)
		m.check(t, p, h, "after 100 updates")
	}
	for _, l := range []int{fpMin(1), fpMax(1), fpMin(3)} {
		t.Run(fmt.Sprintf("at home, len %d", l), func(t *testing.T) {
			p, h := heapNew(t)
			m := ovNewModel(heapIT, nil)
			fpIns(t, p, h, m, ovRow(0, "before"))
			rid := fpIns(t, p, h, m, ovRow(1, ovBytes(1, l)))
			fpIns(t, p, h, m, ovRow(2, "after"))
			run(t, p, h, m, rid, func(i int) []value.Value { return ovRow(100+i, ovBytes(100+i, l)) })
		})
		t.Run(fmt.Sprintf("forwarded, len %d", l), func(t *testing.T) {
			p, h := heapNew(t)
			es := updPack(t, p, h, heapIT, func(i int) []value.Value { return heapTextRow(i, 100) })
			m := ovNewModel(heapIT, es)
			rid := es[5].rid
			fpUpd(t, p, h, m, rid, ovRow(1, ovBytes(1, l)))
			if loc := updLocate(t, p, h, rid); loc.Page == rid.Page {
				t.Fatalf("test bug: Locate(%v) = %v, want forwarded", rid, loc)
			}
			run(t, p, h, m, rid, func(i int) []value.Value { return ovRow(100+i, ovHeaderCopies(t, 100+i, l)) })
		})
	}
	t.Run("two spilled values", func(t *testing.T) {
		p, h := heapNew(t)
		m := ovNewModel(ovIT2, nil)
		row := func(i int) []value.Value {
			return []value.Value{value.Int(int64(i)), value.Text(ovBytes(2*i, fpMax(2))), value.Text(ovBytes(2*i+1, 300))}
		}
		rid := fpIns(t, p, h, m, row(0))
		run(t, p, h, m, rid, row)
	})
}

// --- acceptance 4: forwarded row deleted, pages reused once ---------------------------

func TestFreeForwardedDeleteReusedOnce(t *testing.T) {
	for _, k := range []int{1, 3} {
		t.Run(fmt.Sprintf("k=%d", k), func(t *testing.T) {
			p, h := heapNew(t)
			es := updPack(t, p, h, heapIT, func(i int) []value.Value { return heapTextRow(i, 100) })
			m := ovNewModel(heapIT, es)
			x := es[7].rid
			fpUpd(t, p, h, m, x, ovRow(1, ovHeaderCopies(t, 1, fpMax(k))))
			if loc := updLocate(t, p, h, x); loc.Page == x.Page {
				t.Fatalf("test bug: Locate(%v) = %v, want forwarded", x, loc)
			}
			fpDel(t, p, h, m, x)
			m.check(t, p, h, "after Delete")
			n := heapPages(t, p, h)
			a := fpIns(t, p, h, m, ovRow(2, ovAllBytes(2, fpMax(k))))
			b := fpIns(t, p, h, m, ovRow(3, ovAllBytes(3, fpMax(k))))
			fpWantPages(t, p, h, n+k, "two Inserts after Delete")
			heapWantRow(t, "Get(a)", heapGet(t, p, h, heapIT, a), m.rows[a])
			heapWantRow(t, "Get(b)", heapGet(t, p, h, heapIT, b), m.rows[b])
			m.check(t, p, h, "after Inserts")
		})
	}
}

// --- acceptance 5: a new slotted page takes the lowest free page ----------------------

func TestFreeNewSlottedPageTakesLowestFreeID(t *testing.T) {
	for _, order := range []string{"first chain freed first", "second chain freed first"} {
		t.Run("Insert, "+order, func(t *testing.T) {
			p, h := heapNew(t)
			m := ovNewModel(fpT16, nil)
			a := fpIns(t, p, h, m, fpLong(1, fpMax(3)))
			b := fpIns(t, p, h, m, fpLong(2, fpMax(3)))
			fpIns(t, p, h, m, fpShort16(3))
			if a.Page != 0 || b.Page != 0 {
				t.Fatalf("test bug: spilled rows at %v and %v, want page 0", a, b)
			}
			if order == "first chain freed first" {
				fpDel(t, p, h, m, a)
				fpDel(t, p, h, m, b)
			} else {
				fpDel(t, p, h, m, b)
				fpDel(t, p, h, m, a)
			}
			free := fpNotSlotted(t, p, h, "after Deletes")
			if len(free) != 6 {
				t.Fatalf("%d pages refused by LoadSlottedPage, want the 6 freed overflow pages", len(free))
			}
			n := heapPages(t, p, h)
			big := fpWide(t, 4, storage.MaxRowSize)
			rid := fpIns(t, p, h, m, big)
			if rid.Page != free[0] {
				t.Fatalf("Insert needing a new slotted page: RID %v, want page %d (lowest free page; free %v)", rid, free[0], free)
			}
			fpWantPages(t, p, h, n, "Insert needing a new slotted page")
			heapWantRow(t, "Get of the wide row", heapGet(t, p, h, fpT16, rid), big)
			m.check(t, p, h, "after wide Insert")
			fpInsWant(t, p, h, m, fpLong(5, fpMax(5)), 0, "Insert needing the 5 free pages left")
			fpInsWant(t, p, h, m, fpLong(6, fpMin(1)), 1, "Insert needing 1 more")
			m.check(t, p, h, "after Inserts")
		})
	}
	t.Run("forwarding Update", func(t *testing.T) {
		// "any heap page allocation, overflow or slotted, takes the lowest
		// free page id first": a row forwarded to a new slotted page.
		p, h := heapNew(t)
		m := ovNewModel(fpT16, nil)
		u := fpIns(t, p, h, m, fpShort16(1))
		a := fpIns(t, p, h, m, fpLong(2, fpMax(3)))
		fpIns(t, p, h, m, fpShort16(3))
		fpDel(t, p, h, m, a)
		free := fpNotSlotted(t, p, h, "after Delete")
		if len(free) != 3 {
			t.Fatalf("%d pages refused by LoadSlottedPage, want the 3 freed overflow pages", len(free))
		}
		n := heapPages(t, p, h)
		fpUpd(t, p, h, m, u, fpWide(t, 4, storage.MaxRowSize))
		if loc := updLocate(t, p, h, u); loc.Page != free[0] {
			t.Fatalf("forwarded row: Locate(%v) = %v, want page %d (lowest free page; free %v)", u, loc, free[0], free)
		}
		fpWantPages(t, p, h, n, "forwarding Update")
		m.check(t, p, h, "after forwarding Update")
		fpInsWant(t, p, h, m, fpLong(5, fpMax(2)), 0, "Insert needing the 2 free pages left")
		m.check(t, p, h, "after Insert")
	})
}

// --- acceptance 6: freed pages are not slotted pages --------------------------------

func TestFreePagesAreNotSlottedOrScanned(t *testing.T) {
	p, h := heapNew(t)
	m := ovNewModel(heapIT, nil)
	fpIns(t, p, h, m, ovRow(1, "first"))
	s1 := fpIns(t, p, h, m, ovRow(2, ovHeaderCopies(t, 2, fpMax(3))))
	s2 := fpIns(t, p, h, m, ovRow(3, ovHeaderCopies(t, 3, fpMax(2))))
	fpIns(t, p, h, m, ovRow(4, "fourth"))
	if got := len(fpNotSlotted(t, p, h, "before")); got != 5 {
		t.Fatalf("test bug: %d overflow pages, want 5", got)
	}
	fpDel(t, p, h, m, s1)
	fpUpd(t, p, h, m, s2, ovRow(3, "short now"))
	free := fpNotSlotted(t, p, h, "after freeing")
	if len(free) != 5 {
		t.Fatalf("%d pages refused by LoadSlottedPage after freeing, want 5", len(free))
	}
	m.check(t, p, h, "after freeing")
	n := heapPages(t, p, h)
	for _, pg := range free {
		for slot := 0; slot < 3; slot++ {
			rid := storage.RID{Page: pg, Slot: storage.SlotID(slot)}
			updGetFails(t, p, h, heapIT, rid)
			updLocateFails(t, p, h, rid)
			heapDeleteFails(t, p, h, heapIT, rid)
			ovUpdateFails[*dberr.ExecError](t, p, h, heapIT, rid, ovRow(9, "x"))
			ovUpdateFails[*dberr.ExecError](t, p, h, heapIT, rid, ovRow(9, ovBytes(9, fpMax(2))))
		}
	}
	fpWantPages(t, p, h, n, "after calls on free pages")
	m.check(t, p, h, "after calls on free pages")
	fpInsWant(t, p, h, m, ovRow(5, ovBytes(5, fpMax(5))), 0, "Insert needing all 5 free pages")
	m.check(t, p, h, "after Insert")
}

// --- acceptance 7: failed calls don't consume free pages ------------------------------

// fpFailFixture: page 0 packed with short rows, row x forwarded (unspilled)
// to page 1, and a row with 2+1 overflow pages deleted from page 1. It
// returns the deleted row's RID, x's RID and x's data slot.
func fpFailFixture(t *testing.T) (*storage.Pool, *storage.Heap, *ovModel, storage.RID, storage.RID, storage.RID) {
	t.Helper()
	p, h := heapNew(t)
	es := updPack(t, p, h, ovIT2, func(i int) []value.Value {
		return []value.Value{value.Int(int64(i)), value.Text(ovBytes(i, 90)), value.Null()}
	})
	m := ovNewModel(ovIT2, es)
	x := es[3].rid
	fpUpd(t, p, h, m, x, []value.Value{value.Int(901), value.Text(ovBytes(901, 250)), value.Text(ovBytes(902, 250))})
	dataSlot := updLocate(t, p, h, x)
	if dataSlot == x {
		t.Fatalf("test bug: row %v not forwarded", x)
	}
	s := fpIns(t, p, h, m, []value.Value{value.Int(900), value.Text(ovBytes(900, fpMax(2))), value.Text(ovBytes(903, 1000))})
	fpDel(t, p, h, m, s)
	m.check(t, p, h, "fixture")
	return p, h, m, s, x, dataSlot
}

// fpAllFreeUsed checks that the 3 free pages are all still there.
func fpAllFreeUsed(t *testing.T, p *storage.Pool, h *storage.Heap, m *ovModel) {
	t.Helper()
	fpInsWant(t, p, h, m, []value.Value{value.Int(7), value.Text(ovBytes(7, fpMax(3))), value.Null()}, 0, "Insert needing all 3 free pages")
	fpInsWant(t, p, h, m, []value.Value{value.Int(8), value.Text(ovBytes(8, fpMin(1))), value.Null()}, 1, "Insert needing 1 more")
	m.check(t, p, h, "after Inserts")
}

func TestFreeFailedCallsDoNotConsume(t *testing.T) {
	for _, bc := range ovBadRows() {
		t.Run("Insert "+bc.name, func(t *testing.T) {
			p, h, m, _, _, _ := fpFailFixture(t)
			if bc.typeErr {
				ovInsertFails[*dberr.TypeError](t, p, h, ovIT2, bc.row)
			} else {
				ovInsertFails[*dberr.ExecError](t, p, h, ovIT2, bc.row)
			}
			fpAllFreeUsed(t, p, h, m)
		})
		for _, target := range []string{"short row", "forwarded row"} {
			t.Run("Update "+target+" "+bc.name, func(t *testing.T) {
				p, h, m, _, x, _ := fpFailFixture(t)
				rid := x
				if target == "short row" {
					rid = storage.RID{Page: 0, Slot: 10}
				}
				before := heapGet(t, p, h, ovIT2, rid)
				if bc.typeErr {
					ovUpdateFails[*dberr.TypeError](t, p, h, ovIT2, rid, bc.row)
				} else {
					ovUpdateFails[*dberr.ExecError](t, p, h, ovIT2, rid, bc.row)
				}
				heapWantRow(t, "Get after failed Update", heapGet(t, p, h, ovIT2, rid), before)
				fpAllFreeUsed(t, p, h, m)
			})
		}
	}
	t.Run("Update on bad RIDs", func(t *testing.T) {
		p, h, m, s, _, dataSlot := fpFailFixture(t)
		free := fpNotSlotted(t, p, h, "fixture")
		if len(free) != 3 {
			t.Fatalf("%d pages refused by LoadSlottedPage, want the 3 freed pages", len(free))
		}
		n := heapPages(t, p, h)
		long := []value.Value{value.Int(1), value.Text(ovBytes(1, fpMax(2))), value.Text(ovBytes(2, fpMax(1)))}
		for _, rid := range []storage.RID{
			s, // deleted
			{Page: storage.PageID(n), Slot: 0},
			{Page: storage.PageID(n + 5), Slot: 0},
			{Page: 0, Slot: storage.SlotID(updSlotCount(t, p, h, 0))},
			dataSlot,
			{Page: free[0], Slot: 0},
			{Page: free[2], Slot: 1},
		} {
			ovUpdateFails[*dberr.ExecError](t, p, h, ovIT2, rid, long)
		}
		m.check(t, p, h, "after failed Updates")
		fpAllFreeUsed(t, p, h, m)
	})
	t.Run("Delete of the deleted row again", func(t *testing.T) {
		// A second Delete must not free the chain a second time: two rows
		// needing 3 pages each then take 3 freed pages and 3 new ones.
		p, h, m, s, _, _ := fpFailFixture(t)
		heapDeleteFails(t, p, h, ovIT2, s)
		heapDeleteFails(t, p, h, ovIT2, s)
		n := heapPages(t, p, h)
		a := fpIns(t, p, h, m, []value.Value{value.Int(7), value.Text(ovBytes(7, fpMax(3))), value.Null()})
		b := fpIns(t, p, h, m, []value.Value{value.Int(8), value.Null(), value.Text(ovBytes(8, fpMin(3)))})
		fpWantPages(t, p, h, n+3, "two Inserts needing 3 pages each")
		heapWantRow(t, "Get(a)", heapGet(t, p, h, ovIT2, a), m.rows[a])
		heapWantRow(t, "Get(b)", heapGet(t, p, h, ovIT2, b), m.rows[b])
		m.check(t, p, h, "after Inserts")
	})
	t.Run("inline part over MaxRowSize", func(t *testing.T) {
		p, h := heapNew(t)
		m := ovNewModel(fpT16, nil)
		r := fpIns(t, p, h, m, fpShort16(1))
		s := fpIns(t, p, h, m, fpLong(2, fpMax(3)))
		fpIns(t, p, h, m, fpShort16(3))
		fpDel(t, p, h, m, s)
		for _, bad := range [][]value.Value{ovTexts(90, 16, 1000), ovTexts(91, 16, 257), fpWide(t, 5, storage.MaxRowSize+1)} {
			ovInsertFails[*dberr.ExecError](t, p, h, fpT16, bad)
			ovUpdateFails[*dberr.ExecError](t, p, h, fpT16, r, bad)
		}
		m.check(t, p, h, "after failed calls")
		fpInsWant(t, p, h, m, fpLong(4, fpMax(3)), 0, "Insert needing all 3 free pages")
		fpInsWant(t, p, h, m, fpLong(5, fpMin(1)), 1, "Insert needing 1 more")
		m.check(t, p, h, "after Inserts")
	})
}

// --- acceptance 8: freed when the value is dropped, not on slot reuse ---------------

func TestFreeAtDropNotAtSlotReuse(t *testing.T) {
	for _, k := range []int{1, 3} {
		t.Run(fmt.Sprintf("Delete, slot not reused, k=%d", k), func(t *testing.T) {
			p, h := heapNew(t)
			es := updPack(t, p, h, heapIT, func(i int) []value.Value { return heapTextRow(i, 100) })
			m := ovNewModel(heapIT, es)
			s := fpIns(t, p, h, m, ovRow(1, ovBytes(1, fpMax(k))))
			if s.Page == 0 {
				t.Fatalf("test bug: spilled row on the packed page 0")
			}
			for _, i := range []int{0, 1, 2} {
				fpDel(t, p, h, m, es[i].rid)
			}
			fpDel(t, p, h, m, s)
			rid := fpInsWant(t, p, h, m, ovRow(2, ovBytes(2, fpMax(k))), 0, "Insert into page 0's freed slots")
			if rid.Page != 0 {
				t.Fatalf("Insert went to %v, want page 0 (lowest page with a deleted slot and room)", rid)
			}
			updSlotDeleted(t, p, h, s, "the deleted spilled row's slot")
			m.check(t, p, h, "after Insert")
		})
	}
	t.Run("Update to NULL", func(t *testing.T) {
		p, h := heapNew(t)
		m := ovNewModel(heapIT, nil)
		s := fpIns(t, p, h, m, ovRow(1, ovBytes(1, fpMax(3))))
		fpIns(t, p, h, m, ovRow(2, "b"))
		fpUpd(t, p, h, m, s, []value.Value{value.Int(1), value.Null()})
		fpInsWant(t, p, h, m, ovRow(3, ovBytes(3, fpMax(3))), 0, "Insert needing 3")
		fpInsWant(t, p, h, m, ovRow(4, ovBytes(4, fpMin(1))), 1, "Insert needing 1 more")
		m.check(t, p, h, "after Inserts")
	})
	t.Run("forwarded spilled row updated back home", func(t *testing.T) {
		p, h := heapNew(t)
		es := updPack(t, p, h, heapIT, func(i int) []value.Value { return heapTextRow(i, 100) })
		m := ovNewModel(heapIT, es)
		x := es[4].rid
		fpUpd(t, p, h, m, x, ovRow(1, ovBytes(1, fpMax(3))))
		if loc := updLocate(t, p, h, x); loc.Page == x.Page {
			t.Fatalf("test bug: Locate(%v) = %v, want forwarded", x, loc)
		}
		fpUpd(t, p, h, m, x, ovRow(1, "short"))
		if loc := updLocate(t, p, h, x); loc != x {
			t.Fatalf("Locate(%v) = %v, want back home", x, loc)
		}
		fpInsWant(t, p, h, m, ovRow(3, ovBytes(3, fpMax(3))), 0, "Insert needing 3")
		m.check(t, p, h, "after Insert")
	})
}

// --- acceptances 9, 10: random sequence against a model, then no leak ---------------

func fpRandomRun(t *testing.T, seed int64, ops int) {
	rng := rand.New(rand.NewSource(seed))
	p, h := heapNew(t)
	m := ovNewModel(ovIT2, nil)
	var live []storage.RID
	var dead []storage.RID
	for op := 0; op < ops; op++ {
		r := rng.Intn(100)
		switch {
		case r < 40 || len(live) == 0:
			rid := fpIns(t, p, h, m, ovRandRow(rng, op))
			live = append(live, rid)
		case r < 72:
			rid := live[rng.Intn(len(live))]
			row := ovRandRow(rng, op)
			updUpdate(t, p, h, ovIT2, rid, row)
			m.add(rid, row)
		case r < 92:
			i := rng.Intn(len(live))
			fpDel(t, p, h, m, live[i])
			dead = append(dead, live[i])
			live[i] = live[len(live)-1]
			live = live[:len(live)-1]
		case r < 95:
			rid := live[rng.Intn(len(live))]
			bad := []value.Value{value.Text("x"), value.Text(ovBytes(op, fpMax(2))), value.Null()}
			ovUpdateFails[*dberr.TypeError](t, p, h, ovIT2, rid, bad)
		case r < 97 && len(dead) > 0:
			rid := dead[rng.Intn(len(dead))]
			if _, ok := m.rows[rid]; !ok {
				ovUpdateFails[*dberr.ExecError](t, p, h, ovIT2, rid, []value.Value{value.Int(1), value.Text(ovBytes(op, fpMax(3))), value.Null()})
			}
		default:
			ovInsertFails[*dberr.TypeError](t, p, h, ovIT2, []value.Value{value.Int(1), value.Text(ovBytes(op, fpMax(2))), value.Int(2)})
		}
		if op%100 == 99 {
			m.check(t, p, h, fmt.Sprintf("seed %d op %d", seed, op))
		}
	}
	m.check(t, p, h, fmt.Sprintf("seed %d end", seed))

	for _, e := range m.entries() {
		fpDel(t, p, h, m, e.rid)
	}
	m.check(t, p, h, "after deleting every row")
	n := heapPages(t, p, h)
	slotted := n - len(fpNotSlotted(t, p, h, "after deleting every row"))
	f := n - slotted
	if f < 3 {
		t.Fatalf("test bug: only %d non-slotted pages after the run", f)
	}
	// The F pages go to two rows: one needing F-1 pages in one value, one
	// needing 1.
	fpInsWant(t, p, h, m, []value.Value{value.Int(1), value.Text(ovBytes(1, fpMax(f-1))), value.Null()}, 0, fmt.Sprintf("Insert needing %d of F=%d", f-1, f))
	fpInsWant(t, p, h, m, []value.Value{value.Int(2), value.Null(), value.Text(ovBytes(2, fpMin(1)))}, 0, "Insert needing the last free page")
	fpInsWant(t, p, h, m, []value.Value{value.Int(3), value.Text(ovBytes(3, fpMin(1))), value.Null()}, 1, "Insert needing one page more than F")
	m.check(t, p, h, "after refilling")
}

func TestFreeRandomAgainstModel(t *testing.T) {
	for _, seed := range []int64{14, 2027} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			fpRandomRun(t, seed, 2100)
		})
	}
}

// --- acceptance 11: dirty pages ----------------------------------------------------

func fpWantAllDirty(t *testing.T, p *storage.Pool, h *storage.Heap, ids []storage.PageID, what string) {
	t.Helper()
	if len(ids) == 0 {
		t.Fatalf("test bug: %s: no pages to check", what)
	}
	for _, id := range ids {
		d, err := p.IsDirty(h.File(), id)
		if err != nil {
			t.Fatalf("IsDirty(%d): %v", id, err)
		}
		if !d {
			t.Fatalf("%s: page %d not dirty after FlushFile", what, id)
		}
	}
}

func TestFreeDirtyAfterFlush(t *testing.T) {
	setup := func(t *testing.T) (*storage.Pool, *storage.Heap, *ovModel, storage.RID, []storage.PageID) {
		t.Helper()
		p, h := heapNew(t)
		m := ovNewModel(fpT16, nil)
		fpIns(t, p, h, m, fpShort16(1))
		s := fpIns(t, p, h, m, fpLong(2, fpMax(3)))
		fpIns(t, p, h, m, fpShort16(3))
		chain := fpNotSlotted(t, p, h, "setup")
		if len(chain) != 3 {
			t.Fatalf("test bug: %d overflow pages, want 3", len(chain))
		}
		return p, h, m, s, chain
	}
	t.Run("Delete frees", func(t *testing.T) {
		p, h, m, s, chain := setup(t)
		updFlush(t, p, h)
		fpDel(t, p, h, m, s)
		fpWantAllDirty(t, p, h, chain, "Delete")
	})
	t.Run("Update frees", func(t *testing.T) {
		p, h, m, s, chain := setup(t)
		updFlush(t, p, h)
		fpUpd(t, p, h, m, s, fpShort16(2))
		fpWantAllDirty(t, p, h, chain, "Update to a short value")
	})
	t.Run("Insert reuses for overflow", func(t *testing.T) {
		p, h, m, s, chain := setup(t)
		fpDel(t, p, h, m, s)
		updFlush(t, p, h)
		fpInsWant(t, p, h, m, fpLong(4, fpMax(3)), 0, "Insert needing all 3 free pages")
		fpWantAllDirty(t, p, h, chain, "Insert reusing free pages")
		m.check(t, p, h, "after Insert")
	})
	t.Run("Insert reuses for a slotted page", func(t *testing.T) {
		p, h, m, s, chain := setup(t)
		fpDel(t, p, h, m, s)
		updFlush(t, p, h)
		rid := fpInsWant(t, p, h, m, fpWide(t, 4, storage.MaxRowSize), 0, "Insert needing a new slotted page")
		if rid.Page != chain[0] {
			t.Fatalf("wide row at %v, want page %d (lowest free page)", rid, chain[0])
		}
		fpWantAllDirty(t, p, h, []storage.PageID{rid.Page}, "Insert reusing a free page as a slotted page")
		m.check(t, p, h, "after Insert")
	})
}
