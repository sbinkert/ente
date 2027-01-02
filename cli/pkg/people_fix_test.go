package pkg

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

const (
	faceA = "1_00100_00100_00200_00200"
	faceB = "1_00300_00100_00400_00200"
	faceC = "9_00100_00100_00200_00200"
)

func person(id, data string) ExportedPerson {
	return ExportedPerson{ID: id, UpdatedAt: 1, Data: json.RawMessage(data)}
}

func testPeople() map[string]ExportedPerson {
	return map[string]ExportedPerson{
		"p1": person("p1", `{"name":"One","assigned":[{"id":"c1","faces":["`+faceA+`"]},{"id":"c2","faces":["`+faceB+`","`+faceC+`"],"x":1}],"rejectedFaceIDs":[],"manuallyAssigned":[9007199254740993],"future":{"a":1}}`),
		"p2": person("p2", `{"name":"Two","assigned":[{"id":"c3","faces":["`+faceA+`"]}],"rejectedFaceIDs":["`+faceA+`"]}`),
		"p3": person("p3", `{"name":"Three"}`),
	}
}

// run plans and applies the fixes, as fixFaces does without a server.
func run(t *testing.T, people map[string]ExportedPerson, fixes ...faceFix) []personChange {
	t.Helper()
	changes, err := planFaceFixes(people, fixes)
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range changes {
		if c.Created {
			data, err := newIgnoredPerson(c.Added)
			if err != nil {
				t.Fatal(err)
			}
			id := fmt.Sprintf("ignored%d-%d", len(people), i)
			people[id] = person(id, string(data))
			continue
		}
		data, err := applyPersonChange(people[c.Person].Data, c)
		if err != nil {
			t.Fatal(err)
		}
		people[c.Person] = person(c.Person, string(data))
	}
	return changes
}

func has(people map[string]ExportedPerson, id, face string) bool {
	return facesOf(summarize(people[id].Data))[face]
}

func TestFixMovesFaceAndKeepsOtherData(t *testing.T) {
	people := testPeople()
	fix := faceFix{Face: faceA, From: []string{"p1"}, To: "p3"}
	changes := run(t, people, fix)
	if len(changes) != 2 || changes[0].Person != "p3" || changes[1].Person != "p1" {
		t.Fatalf("the receiving person must be written first: %+v", changes)
	}
	if has(people, "p1", faceA) || !has(people, "p3", faceA) || !has(people, "p1", faceB) || !has(people, "p1", faceC) {
		t.Fatal("wrong owners after move")
	}
	s := summarize(people["p1"].Data)
	if len(s.Assigned) != 1 || !slices.Equal(s.RejectedFaceIDs, []string{faceA}) {
		t.Fatalf("emptied cluster or rejection wrong: %+v", s)
	}
	for _, want := range []string{"9007199254740993", `"future":{"a":1}`, `"x":1`} {
		if !strings.Contains(string(people["p1"].Data), want) {
			t.Fatalf("lost %s", want)
		}
	}
	if id := summarize(people["p3"].Data).Assigned[0].ID; !strings.HasPrefix(id, "cluster_") || len(id) != 30 {
		t.Fatalf("bad cluster ID %q", id)
	}
	if again := run(t, people, fix); len(again) != 0 {
		t.Fatalf("repeating a fix must change nothing: %+v", again)
	}
}

func TestFixUndo(t *testing.T) {
	people := testPeople()
	run(t, people, faceFix{Face: faceA, From: []string{"p1"}, To: "p3"})
	run(t, people, faceFix{Face: faceA, From: []string{"p3"}, To: "p1"})
	if !has(people, "p1", faceA) || has(people, "p3", faceA) {
		t.Fatal("undo did not restore the owner")
	}
	if slices.Contains(summarize(people["p1"].Data).RejectedFaceIDs, faceA) {
		t.Fatal("rejection was not lifted")
	}
}

func TestFixToPersonThatRejectedTheFace(t *testing.T) {
	people := testPeople()
	run(t, people, faceFix{Face: faceA, From: []string{"p1"}, To: "p2"})
	n := 0
	for _, c := range summarize(people["p2"].Data).Assigned {
		for _, f := range c.Faces {
			if f == faceA {
				n++
			}
		}
	}
	if n != 1 || !has(people, "p2", faceA) {
		t.Fatalf("face must be in exactly one cluster, found %d", n)
	}
}

func TestFixRemoveAndSwap(t *testing.T) {
	people := testPeople()
	run(t, people, faceFix{Face: faceB, From: []string{"p1"}})
	if has(people, "p1", faceB) || !has(people, "p1", faceC) {
		t.Fatal("remove failed")
	}
	people = testPeople()
	run(t, people, faceFix{Face: faceA, From: []string{"p1"}, To: "p3"})
	run(t, people, faceFix{Face: faceA, From: []string{"p3"}, To: "p1"}, faceFix{Face: faceB, From: []string{"p1"}, To: "p3"})
	if !has(people, "p1", faceA) || !has(people, "p3", faceB) || has(people, "p1", faceB) {
		t.Fatal("swap failed")
	}
}

func TestFixIgnore(t *testing.T) {
	people := testPeople()
	fix := faceFix{Face: faceB, From: []string{"p1"}, Ignore: true}
	changes := run(t, people, fix)
	if len(changes) != 2 || !changes[0].Created || changes[1].Person != "p1" {
		t.Fatalf("the ignored person must be written first: %+v", changes)
	}
	ignored := ""
	for id, p := range people {
		if isIgnored(summarize(p.Data)) {
			ignored = id
		}
	}
	if len(people) != 4 || ignored == "" || !has(people, ignored, faceB) || has(people, "p1", faceB) || !has(people, "p1", faceC) {
		t.Fatal("wrong owners after ignore")
	}
	if again := run(t, people, fix); len(again) != 0 || len(people) != 4 {
		t.Fatalf("ignoring twice must change nothing: %+v", again)
	}
	// Undo, without the caller knowing the ID of the ignored person.
	run(t, people, faceFix{Face: faceB, From: []string{"p1"}, To: "p3"})
	if has(people, ignored, faceB) || !has(people, "p3", faceB) {
		t.Fatal("undo of ignore failed")
	}
	// A hidden person with a name is a real person.
	people["p2"] = person("p2", `{"name":"Two","isHidden":true,"assigned":[{"id":"c3","faces":["`+faceA+`"]}]}`)
	if _, err := planFaceFixes(people, []faceFix{{Face: faceA, From: []string{"p1"}, Ignore: true}}); err == nil {
		t.Fatal("a named hidden owner must be a conflict")
	}
}

func TestFixConflicts(t *testing.T) {
	for name, fixes := range map[string][]faceFix{
		"other owner":    {{Face: faceA, From: []string{"p2"}, To: "p3"}},
		"missing target": {{Face: faceA, From: []string{"p1"}, To: "gone"}},
		"bad face":       {{Face: "x", From: []string{"p1"}}},
		"twice":          {{Face: faceA, From: []string{"p1"}}, {Face: faceA, From: []string{"p1"}, To: "p3"}},
		"ignore and to":  {{Face: faceA, From: []string{"p1"}, To: "p3", Ignore: true}},
		"empty":          {},
	} {
		_, err := planFaceFixes(testPeople(), fixes)
		var conflict *fixConflictError
		if !errors.As(err, &conflict) {
			t.Errorf("%s: expected a conflict, got %v", name, err)
		}
	}
}
