package source

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

type programRig struct {
	t      *testing.T
	root   string
	h      programsHere
	clock  time.Time
	shares []sharedFolder
	opened []string
	took   time.Duration // of the look at what is open
	asked  int
	far    bool
}

func newProgramRig(t *testing.T) *programRig {
	r := &programRig{t: t, root: t.TempDir(), clock: time.Now()}
	r.shares = []sharedFolder{{Name: "ACC", Path: filepath.Join(r.root, "Acc")}, {Name: "Data", Path: filepath.Join(r.root, "Data")}}
	for _, s := range r.shares {
		os.MkdirAll(s.Path, 0755)
	}
	return r
}

func (r *programRig) file(name string, size int, age time.Duration) string {
	p := filepath.Join(r.root, name)
	os.MkdirAll(filepath.Dir(p), 0755)
	if err := os.WriteFile(p, make([]byte, size), 0644); err != nil {
		r.t.Fatal(err)
	}
	os.Chtimes(p, time.Now().Add(-age), time.Now().Add(-age))
	return p
}

func (r *programRig) look(after time.Duration) string {
	r.clock = r.clock.Add(after)
	return inventory.AttachedNames(inventory.CleanAttached(r.h.take(programLook{
		now: func() time.Time { return r.clock }, shares: func() []sharedFolder { return r.shares },
		open: func(each func(string)) {
			r.asked++
			for _, p := range r.opened {
				each(p)
			}
			r.clock = r.clock.Add(r.took)
		},
		says: func(p string) (string, string) {
			if filepath.Base(p) == "Express.exe" {
				return "Express Accounting", "ExpressSoft Co., Ltd."
			}
			return "", ""
		},
		onDisks: func(string) bool { return !r.far },
	})))
}

// A program counts when PCs work with it: two have it open, or one for an hour. What is
// started once, lies in no shared folder or is no program does not.
func TestAProgramThatPCsStartFromAShare(t *testing.T) {
	r := newProgramRig(t)
	express := r.file("Acc/Express.exe", 10, 0)
	stock := r.file("Data/tools/stock.exe", 10, 0)
	for _, p := range []string{r.file("Acc/Setup.exe", 9, 0), r.file("Acc/ExpressUpdate.exe", 9, 0), r.file("private/other.exe", 9, 0), r.file("Accounts/near.exe", 9, 0), r.file("Acc/book.dbf", 9, 400*24*time.Hour)} {
		r.opened = append(r.opened, p, p, p)
	}
	if got := r.look(0); got != "" {
		t.Errorf("none of them is a program that PCs work with: %s", got)
	}
	r.opened = append(r.opened, express, express, stock)
	if got := r.look(5 * time.Minute); got != "Express Accounting (ExpressSoft Co., Ltd., share ACC)" {
		t.Errorf("two PCs: %q", got)
	}
	r.opened = []string{stock}
	if got := r.look(50 * time.Minute); got != "Express Accounting (ExpressSoft Co., Ltd., share ACC)" {
		t.Errorf("one PC, not for an hour yet: %q", got)
	}
	if got := r.look(10 * time.Minute); got != "Express Accounting (ExpressSoft Co., Ltd., share ACC), stock.exe (share Data)" {
		t.Errorf("one PC for an hour: %q", got)
	}
	// It stays while nobody works, and is gone when it is taken away.
	r.opened = nil
	if got := r.look(48 * time.Hour); got != "Express Accounting (ExpressSoft Co., Ltd., share ACC), stock.exe (share Data)" {
		t.Errorf("on a Sunday: %q", got)
	}
	os.Remove(express)
	if got := r.look(5 * time.Minute); got != "stock.exe (share Data)" {
		t.Errorf("removed: %q", got)
	}
	r.shares = nil
	if got := r.look(5 * time.Minute); got != "" {
		t.Errorf("nothing is shared any more: %q", got)
	}
}

// Nobody works: a program beside the files of its database, that somebody wrote to
// lately, is one; the largest of the folder. Not deeper than one folder, not beside data
// that nobody uses, and not on another machine's disk.
func TestAProgramBesideItsDatabase(t *testing.T) {
	r := newProgramRig(t)
	r.file("Acc/Pro/helper.exe", 10, 0)
	r.file("Acc/Pro/Express.exe", 1000, 0)
	r.file("Acc/Pro/Setup.exe", 9000, 0)
	r.file("Acc/Pro/GL.DBF", 10, 24*time.Hour)
	r.file("Data/old.exe", 10, 0)
	r.file("Data/old.mdb", 10, 400*24*time.Hour)
	r.file("Data/a/b/deep.exe", 10, 0)
	r.file("Data/a/b/deep.mdb", 10, 0)
	r.file("Data/plain/notes.exe", 10, 0)
	r.far = true
	if got := r.look(0); got != "" {
		t.Errorf("on another machine's disk: %q", got)
	}
	r.far = false
	if got := r.look(time.Hour); got != "" {
		t.Errorf("the folders are looked into once a day: %q", got)
	}
	if got := r.look(24 * time.Hour); got != "Express Accounting (ExpressSoft Co., Ltd., share ACC)" {
		t.Errorf("beside its database: %q", got)
	}
	// One of its helpers is what the PCs have open: named as well, and no other one is added.
	p := filepath.Join(r.root, "Data", "plain", "notes.exe")
	r.file("Data/plain/n.accdb", 10, 0)
	r.opened = []string{p, p}
	if got := r.look(24 * time.Hour); got != "Express Accounting (ExpressSoft Co., Ltd., share ACC), notes.exe (share Data)" {
		t.Errorf("open and beside a database: %q", got)
	}
}

// Two shares, one in the other: the inner one is named. A long list of open files is
// asked for less often.
func TestTheLookAtOpenFilesCostsLittle(t *testing.T) {
	r := newProgramRig(t)
	r.shares = append(r.shares, sharedFolder{Name: "Inner", Path: filepath.Join(r.root, "Acc", "in") + string(filepath.Separator)})
	p := r.file("Acc/in/app.exe", 1, 0)
	r.opened, r.took = []string{p, p}, time.Second
	if got := r.look(0); got != "app.exe (share Inner)" {
		t.Errorf("the innermost folder: %q", got)
	}
	r.look(5 * time.Minute)
	r.look(5 * time.Minute)
	if r.asked != 1 {
		t.Errorf("asked %d times within 10 minutes, though it takes a second", r.asked)
	}
	if r.look(10 * time.Minute); r.asked != 2 {
		t.Errorf("asked %d times", r.asked)
	}
}
