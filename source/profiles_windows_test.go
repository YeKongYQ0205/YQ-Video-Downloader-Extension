package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	profileA = "0123456789abcdef0123456789abcdef"
	profileB = "fedcba9876543210fedcba9876543210"
)

func mustReserveProfile(t *testing.T, p locations, id string, incognito bool) (locations, func()) {
	t.Helper()
	q, closeSession, err := p.reserveProfile(id, incognito)
	if err != nil {
		t.Fatal("cannot reserve profile", err)
	}
	return q, sync.OnceFunc(closeSession)
}

func TestBrowserProfileReservations(t *testing.T) {
	base, _ := setupFixture(t)
	a, doneA := mustReserveProfile(t, base, profileA, false)
	defer doneA()
	b, doneB := mustReserveProfile(t, base, profileB, false)
	defer doneB()
	if a.work == b.work || a.work == base.work || b.work == base.work || a.parts("id") == b.parts("id") {
		t.Fatal("shared data between profiles")
	}
	for _, id := range []string{profileA, profileB, "", "../", strings.ToUpper(profileA), profileA + "a"} {
		if _, closer, err := base.reserveProfile(id, false); err == nil {
			closer()
			t.Errorf("admitted duplicate or invalid profile %q", id)
		}
	}
	doneA()
	if unlock, err := lock(base); err == nil {
		unlock()
		t.Fatal("setup admitted while second profile still open")
	}
	again, closeAgain := mustReserveProfile(t, base, profileA, false)
	if again.work != a.work {
		t.Error("reconnect changed task path")
	}
	closeAgain()
	doneB()
	unlock, err := lock(base)
	if err != nil {
		t.Fatal("setup still blocked", err)
	}
	defer unlock()
	if _, closer, err := base.reserveProfile(profileB, false); err == nil {
		closer()
		t.Fatal("new browser admitted during setup or old version session")
	}
}

// 最后一个旧连接刚释放组标记时，旧版互斥对象可能还在。新连接要能跨过这个短窗口。
func TestBrowserHandoff(t *testing.T) {
	base, _ := setupFixture(t)
	leave, err := lock(base)
	if err != nil {
		t.Fatal(err)
	}
	timer := time.AfterFunc(15*time.Millisecond, leave)
	defer func() {
		if timer.Stop() {
			leave()
		}
	}()
	_, closeProfile := mustReserveProfile(t, base, profileA, false)
	closeProfile()
}

// 回退后再升级时，旧目录和新版配置目录可以同时有任务，不能用旧目录遮住已保存的新版进度。
func TestLegacyDoesNotHideExistingProfile(t *testing.T) {
	base, legacy := parallelFixture(t)
	current := newTask([]string{"https://example.test/new.mp4"})
	profile := base
	profile.work += "-" + profileA
	for p, batch := range map[locations]task{base: legacy, profile: current} {
		if err := os.MkdirAll(p.work, 0700); err != nil {
			t.Fatal(err)
		}
		if err := p.save(batch); err != nil {
			t.Fatal(err)
		}
	}
	a, doneA := mustReserveProfile(t, base, profileA, false)
	defer doneA()
	b, doneB := mustReserveProfile(t, base, profileB, false)
	defer doneB()
	if got, err := a.load(); err != nil || got.ID != current.ID {
		t.Error("existing profile lost its own progress", err)
	}
	if got, err := b.load(); err != nil || got.ID != legacy.ID {
		t.Error("empty profile cannot recover the legacy task", err)
	}
}

func TestLegacyProfileOwnsResumeInPlace(t *testing.T) {
	base, batch := parallelFixture(t)
	if err := os.MkdirAll(base.work, 0700); err != nil {
		t.Fatal(err)
	}
	if err := base.save(batch); err != nil {
		t.Fatal(err)
	}
	if err := base.prepareParts(batch.ID); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(base.archive(batch.ID, 0), []byte("test clip\n"), 0600); err != nil {
		t.Fatal(err)
	}
	private, donePrivate := mustReserveProfile(t, base, strings.Repeat("c", 32), true)
	donePrivate()
	if private.work == base.work {
		t.Fatal("private window took over legacy downloads")
	}
	a, doneA := mustReserveProfile(t, base, profileA, false)
	defer doneA()
	if a.work != base.work || a.count(batch.ID) != 1 {
		t.Fatal("lost legacy resume data")
	}
	doneA()
	b, doneB := mustReserveProfile(t, base, profileB, false)
	defer doneB()
	if _, err := b.load(); !os.IsNotExist(err) {
		t.Fatal("another profile saw legacy task", err)
	}
	if err := b.cleanup(); err != nil {
		t.Fatal(err)
	}
	again, closeAgain := mustReserveProfile(t, base, profileA, false)
	defer closeAgain()
	if got, err := again.load(); err != nil || got.ID != batch.ID || again.count(got.ID) != 1 {
		t.Fatal("legacy task inaccessible on reconnect", err)
	}
	closeAgain()
	doneB()
	if err := base.clearSettings(); err != nil {
		t.Fatal(err)
	}
	assertMissing(t, filepath.Dir(base.work), base.parts(batch.ID))
}

// 旧记录损坏时只阻止接管它的配置覆盖进度，其他配置仍能独立工作。
func TestLegacyDamageIsIsolated(t *testing.T) {
	base, _ := setupFixture(t)
	if err := os.MkdirAll(base.work, 0700); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(base.work, "task.json")
	if err := os.WriteFile(record, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	a, doneA := mustReserveProfile(t, base, profileA, false)
	defer doneA()
	if _, err := a.load(); err == nil || os.IsNotExist(err) {
		t.Fatal("corrupt checkpoint must block writing a new task in this profile")
	}
	b, doneB := mustReserveProfile(t, base, profileB, false)
	defer doneB()
	if _, err := b.load(); !os.IsNotExist(err) {
		t.Fatal("broken checkpoint blocked an unrelated profile", err)
	}
	if data, err := os.ReadFile(record); err != nil || string(data) != "{" {
		t.Fatal("damaged record was modified")
	}
}

func TestSimultaneousBrowserProfiles(t *testing.T) {
	base, _ := setupFixture(t)
	// 并行连接、修改同一份位置偏好。固定的 folder.json.tmp 会让两个写入方互相替换或删除临时文件。
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			p, closeProfile, err := base.reserveProfile(fmt.Sprintf("%032x", i+1), false)
			if err != nil {
				t.Error("profile connection", err)
				return
			}
			defer closeProfile()
			for range 4 {
				if err := p.saveRoot(base.bin); err != nil {
					t.Error("concurrent save", err)
					return
				}
				if folder, err := p.loadRoot(); err != nil || folder != base.bin {
					t.Error("concurrent read", folder, err)
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestProfileWorkBoundaries(t *testing.T) {
	base, _ := setupFixture(t)
	a, b := base, base
	a.work += "-" + profileA
	b.work += "-" + profileB
	if err := a.checkWork(); err != nil {
		t.Fatal("valid profile cannot save a task", err)
	}
	for _, suffix := range []string{"-", "-a", "-" + strings.ToUpper(profileA), "-" + profileA + "0", "-../x", "-backup"} {
		p := base
		p.work += suffix
		if p.checkWork() == nil {
			t.Errorf("accepted unexpected work path %q", suffix)
		}
	}
	for _, path := range []string{base.work, b.work, filepath.Join(b.work, "nested"), strings.ToUpper(b.work)} {
		if a.safeRoot(path) {
			t.Errorf("profile can place media in private state %s", path)
		}
	}
}

func TestUninstallCleansOnlyRecognizedProfileTasks(t *testing.T) {
	base, _ := setupFixture(t)
	a, b := base, base
	a.work += "-" + profileA
	b.work += "-" + profileB
	batch := newTask([]string{"https://example.test/same.mp4"})
	for _, p := range []locations{base, a, b} {
		if err := os.MkdirAll(p.work, 0700); err != nil {
			t.Fatal(err)
		}
		if err := saveJSON(filepath.Join(p.work, "task.json"), batch); err != nil {
			t.Fatal(err)
		}
		if err := p.prepareParts(batch.ID); err != nil {
			t.Fatal(err)
		}
	}
	unknown := base.work + "-other"
	if err := os.Mkdir(unknown, 0700); err != nil {
		t.Fatal(err)
	}
	records := []string{base.history(profileA, false).path, base.history(profileB, false).path + ".tmp"}
	for _, path := range records {
		if err := os.WriteFile(path, []byte("[]"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	keep := []string{filepath.Join(unknown, "task.json"), filepath.Join(b.work, "notes.txt"), filepath.Join(base.root, "movie.mp4"),
		filepath.Join(filepath.Dir(base.work), "history-other.json"), records[0] + ".bak"}
	for _, path := range keep {
		if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := base.clearSettings(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []locations{base, a, b} {
		assertMissing(t, filepath.Join(p.work, "task.json"), p.parts(batch.ID))
	}
	assertMissing(t, records...)
	for _, path := range keep {
		if data, err := os.ReadFile(path); err != nil || string(data) != "keep" {
			t.Error("uninstall modified unrelated file", path)
		}
	}
}
