package main

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSpaceSelectedBudget(t *testing.T) {
	p, b := parallelFixture(t)
	c := videoCatalog{id: "test"}
	for i, u := range b.URLs {
		c.rows = append(c.rows, candidate{target: videoTarget{url: u}, item: itemView{Size: int64(i * 100), Options: []formatOption{{Size: 42, selector: "v"}, {Size: 150, selector: "v+a", Estimated: true}}}})
	}
	selected, ok := c.selection(request{ID: c.id, Selected: []int{4, 1, 2}, Formats: map[int]int{2: 2}})
	if !ok || len(selected.Estimates) != 3 || selected.Estimates[1].Bytes != 150 || !selected.Estimates[1].Merge || !selected.Estimates[1].Estimated {
		t.Fatal("wrong size after changing format")
	}
	selected.Root = filepath.Join(filepath.Dir(p.root), "custom")
	selected.Concurrency = 1
	same, temp, final := false, uint64(600), uint64(450)
	probe := func(path string, allowParent bool) (volumeSpace, error) {
		if path == p.temp() {
			if !allowParent {
				t.Fatal("temporary path not yet created")
			}
			return volumeSpace{"temp", temp}, nil
		}
		if path != selected.Root || allowParent {
			t.Fatal("unexpected destination")
		}
		if same {
			return volumeSpace{"temp", final}, nil
		}
		return volumeSpace{"final", final}, nil
	}
	s := p.measureSpace(selected, probe)
	if s.OutputNeed != 450 || s.TempNeed != 600 || s.Unknown != 1 || !s.Estimated || s.Same || s.Block != "" {
		t.Fatalf("split disks %#v", s)
	}
	temp = 599
	if s = p.measureSpace(selected, probe); !strings.Contains(s.Block, "临时") {
		t.Fatal("missed full temporary disk", s)
	}
	temp, final = 900, 449
	if s = p.measureSpace(selected, probe); !strings.Contains(s.Block, "成品") {
		t.Fatal("missed full final disk", s)
	}
	same, final, temp = true, 750, 750
	if s = p.measureSpace(selected, probe); !s.Same || s.SharedNeed != 750 || s.Block != "" {
		t.Fatal("same drive double counted", s)
	}
	selected.Concurrency = 2
	if s = p.measureSpace(selected, probe); s.SharedNeed != 900 || s.TempNeed != 900 || s.Block == "" {
		t.Fatal("missed concurrent merge", s)
	}
	selected.Finished[2] = true
	selected.Removed = []bool{true, false, false}
	if s = p.measureSpace(selected, probe); s.OutputNeed != 150 || s.TempNeed != 300 || s.Unknown != 0 || s.Block != "" {
		t.Fatal("counted finished or removed", s)
	}
	selected.Paused = []bool{false, true, false}
	if s = p.measureSpace(selected, probe); s.SharedNeed != 0 {
		t.Fatal("counted paused", s)
	}
	selected.Estimates[1].Bytes = -1
	if selected.validSelection() {
		t.Fatal("accepted negative size")
	}
	selected.Estimates = selected.Estimates[:2]
	if selected.validSelection() {
		t.Fatal("accepted misaligned size array")
	}
}

func TestSpaceVolumeAndMissingPaths(t *testing.T) {
	p, b := parallelFixture(t)
	s := p.measureSpace(b, readSpace)
	if !s.Same || s.OutputFree == 0 || s.TempFree == 0 || s.Block != "" || s.Unknown != 4 {
		t.Fatalf("real volume probe %#v", s)
	}
	if _, err := os.Stat(p.root); !os.IsNotExist(err) {
		t.Fatal("planning created the destination")
	}
	b.Root = filepath.Join(filepath.Dir(p.root), "missing")
	if s = p.measureSpace(b, readSpace); s.Block == "" {
		t.Fatal("accepted missing custom destination")
	}
	b.Root = p.root
	if s = p.measureSpace(b, func(string, bool) (volumeSpace, error) { return volumeSpace{}, errors.New("offline") }); s.Block == "" {
		t.Fatal("failed probe interpreted as available")
	}
	b.Estimates = make([]sizeEstimate, len(b.URLs))
	b.Estimates[0].Bytes = math.MaxInt64
	if b.validSelection() {
		t.Fatal("oversize estimates accepted")
	}
}

func TestSpaceCreditForPausedPartial(t *testing.T) {
	p, _ := parallelFixture(t)
	b := newTask([]string{"https://example.test/test.mp4", "https://example.test/test2.mp4"})
	b.Estimates = []sizeEstimate{{Bytes: 1000}, {Bytes: 1000, Merge: true}}
	b.Selection = []int{0, 0}
	b.Expanded = true
	b.Concurrency = 2
	if err := p.prepareParts(b.ID); err != nil {
		t.Fatal(err)
	}
	for name, n := range map[string]int{"01/clip.mp4.part": 800, "01/unrelated.txt": 5000, "01/another.mp4.part": 310, "02/b-7030/other.m4a.part": 490, "02/b-4544/other.m4a.part": 250, "02/other.files.json": 200} {
		path := filepath.Join(p.parts(b.ID), name)
		if os.MkdirAll(filepath.Dir(path), 0700) != nil || os.WriteFile(path, make([]byte, n), 0600) != nil {
			t.Fatal("fixture")
		}
	}
	same := true
	probe := func(folder string, _ bool) (volumeSpace, error) {
		if !same && folder == p.root {
			return volumeSpace{"second", 2000}, nil
		}
		return volumeSpace{"first", 1710}, nil
	}
	if plan := p.measureSpace(b, probe); plan.Block == "" {
		t.Fatal("unconfirmed parts credited on new batch")
	}
	plan := p.resumeSpace(b, probe)
	if plan.Block != "" || plan.TempNeed != 1710 || plan.SharedNeed != 1710 {
		t.Fatalf("partial downloaded bytes counted twice %#v", plan)
	}
	same = false
	if plan = p.resumeSpace(b, probe); plan.Block != "" || plan.OutputNeed != 2000 {
		t.Fatal("cross-volume final budget credited source fragments", plan)
	}
	b.Paused = []bool{false, true}
	if plan = p.resumeSpace(b, probe); plan.TempNeed != 200 || plan.OutputNeed != 1000 {
		t.Fatal("paused item affected forecast", plan)
	}
}

func TestSpaceActualDriveComparison(t *testing.T) {
	p, b := parallelFixture(t)
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	b.Root = dir
	s := p.measureSpace(b, readSpace)
	if s.OutputFree == 0 || s.TempFree == 0 || s.Block != "" {
		t.Fatal("missing actual drive values")
	}
	if !strings.EqualFold(filepath.VolumeName(dir), filepath.VolumeName(p.root)) && !s.Same {
		t.Log("separate local Windows volumes checked")
	} else {
		t.Log("same volume or mapped volume checked")
	}
}
