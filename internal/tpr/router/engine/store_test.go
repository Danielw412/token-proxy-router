package engine

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// TestSavedStateIsPlainJSON checks the hand-written part of the state file against
// encoding/json, with awkward IDs and every field set.
func TestSavedStateIsPlainJSON(t *testing.T) {
	binding := Binding{Account: `a"b`, BoundAt: t0, LastSeen: t0.In(time.FixedZone("x", 3600)).Add(123456789),
		Requests: math.MaxInt64, DetourSince: t0.Add(time.Second), Last: "last\n"}
	link := Link{Parent: "<ünïcode> & \u2028", Seen: t0}
	for _, v := range []reflect.Value{reflect.ValueOf(binding), reflect.ValueOf(link)} {
		for i := range v.NumField() {
			if v.Field(i).IsZero() {
				t.Fatalf("%s.%s is not set here: add it, and to snapshot.encode", v.Type(), v.Type().Field(i).Name)
			}
		}
	}
	full := emptyState()
	full.Families = map[string]*Binding{"plain": {Account: "a", BoundAt: t0, LastSeen: t0}, "tab\t\\ \x7f \xff é": &binding}
	full.Links = map[string]Link{"child": link, `"`: {}}
	full.Accounts["a"] = &Account{ID: "a", Quota: &Quota{Short: &Window{UsedPercent: 1}}}
	full.History = []HistoryEntry{{At: t0, Kind: "k", Reason: "r"}}
	full.Pause = &Pause{Since: t0}
	for name, st := range map[string]State{"full": full, "empty": emptyState()} {
		path := filepath.Join(t.TempDir(), "state.json")
		if err := SaveState(path, st); err != nil {
			t.Fatal(name, err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var got, want any
		if err = json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, raw)
		}
		plain, _ := json.Marshal(st)
		if err = json.Unmarshal(plain, &want); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s:\n got %s\nwant %s", name, raw, plain)
		}
	}
}

// TestFailedSaveKeepsTheOldFile covers a state that cannot be written: the file on
// disk survives, no temp file is left behind, and the next save tries again.
func TestFailedSaveKeepsTheOldFile(t *testing.T) {
	e, _ := newTestEngine(t, nil)
	path := filepath.Join(t.TempDir(), "state.json")
	if saved, err := e.Save(path); !saved || err != nil {
		t.Fatal(saved, err)
	}
	before, _ := os.ReadFile(path)
	if saved, err := e.Save(path); saved || err != nil {
		t.Fatal("an unchanged state was saved again", err)
	}
	e.st.Families["bad"] = &Binding{LastSeen: time.Date(12345, 1, 1, 0, 0, 0, 0, time.UTC)}
	e.MarkDirty()
	for range 2 {
		if _, err := e.Save(path); err == nil {
			t.Fatal("a time JSON cannot hold was saved")
		}
	}
	after, _ := os.ReadFile(path)
	left, _ := os.ReadDir(filepath.Dir(path))
	if string(before) != string(after) || len(left) != 1 {
		t.Fatalf("a failed save changed the folder: %v", left)
	}
}
