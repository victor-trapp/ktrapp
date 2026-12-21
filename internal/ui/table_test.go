package ui

import "testing"

func TestCachedTableSortAndLayout(t *testing.T) {
	tb := newTable()
	cols := []column{{title: "NAME"}, {title: "X"}, {title: "Y"}}
	tb.setData(cols, rowsOf("z", "9", "10", "Z", "a"))
	tb.cycleSort()
	tb.layout(80)
	if tb.rows[tb.view[0]].key != "9" || tb.rows[tb.view[1]].key != "10" {
		t.Fatal("lexicographic numeric sort")
	}
	tb.reverseSort()
	if tb.rows[tb.view[0]].key != "z" || tb.rows[tb.view[1]].key != "Z" || tb.layoutWidth != 0 {
		t.Fatal("unstable ties or stale layout")
	}
	tb.setData(cols, rowsOf("a", "b"))
	if tb.rows[tb.view[0]].key != "b" {
		t.Fatal("stale sort key after refresh")
	}
	tb.setFilter("a")
	if len(tb.view) != 1 || tb.rows[tb.view[0]].key != "a" {
		t.Fatal("stale sort key after filter")
	}
}
