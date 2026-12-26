package models

import "testing"

func TestCategoryRefRoundTrip(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		wantOK    bool
		wantID    int64
		wantPar   bool
		wantTitle string
		wantEnc   string
		wantDisp  string
	}{
		{name: "empty", raw: "", wantOK: false},
		{name: "garbage", raw: "garbage", wantOK: false},
		{name: "bad kind", raw: "leaf:45", wantOK: false},
		{name: "bad id", raw: "child:abc", wantOK: false},
		{name: "zero id", raw: "child:0", wantOK: false},
		{name: "negative id", raw: "parent:-5", wantOK: false},
		{name: "legacy parent", raw: "parent:37", wantOK: true, wantID: 37, wantPar: true, wantEnc: "parent:37", wantDisp: "категория 37"},
		{name: "legacy child", raw: "child:45", wantOK: true, wantID: 45, wantPar: false, wantEnc: "child:45", wantDisp: "категория 45"},
		{name: "titled child", raw: "child:45:Ноутбуки", wantOK: true, wantID: 45, wantPar: false, wantTitle: "Ноутбуки", wantEnc: "child:45:Ноутбуки", wantDisp: "Ноутбуки"},
		{name: "titled parent with colon", raw: "parent:37:ТВ: аудио", wantOK: true, wantID: 37, wantPar: true, wantTitle: "ТВ: аудио", wantEnc: "parent:37:ТВ: аудио", wantDisp: "ТВ: аудио"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ref, ok := ParseCategoryRef(tc.raw)
			if ok != tc.wantOK {
				t.Fatalf("ParseCategoryRef(%q) ok=%v, want %v", tc.raw, ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if ref.ID != tc.wantID || ref.IsParent != tc.wantPar || ref.Title != tc.wantTitle {
				t.Fatalf("got %+v", ref)
			}
			if got := ref.Encode(); got != tc.wantEnc {
				t.Fatalf("Encode() = %q, want %q", got, tc.wantEnc)
			}
			if got := ref.DisplayTitle(); got != tc.wantDisp {
				t.Fatalf("DisplayTitle() = %q, want %q", got, tc.wantDisp)
			}
		})
	}
}
