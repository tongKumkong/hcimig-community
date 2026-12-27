package source

import "testing"

func TestFilesThatOthersHaveOpen(t *testing.T) {
	shares := []sharedFolder{{Name: "Data", Path: `D:\Data`}, {Name: "Scan", Path: `D:\Scan`}}
	for _, c := range []struct {
		path string
		may  uint32
		want bool
	}{
		{`D:\Data\stock.dbf`, 3, true},
		{`D:\Data\2026\offer.docx`, 35, true},
		{`D:\Data\new.txt`, 4, true},
		{`D:\Data\manual.pdf`, 1, false}, // only read: nothing of it is lost
		{`D:\Data`, 1, false},
		{`D:\Data\~$offer.docx`, 3, false}, // who has the offer open: that counts already
		{`D:\Data\shop.LDB`, 3, false},
		{`D:\Data\shop.laccdb`, 3, false},
		{`D:\Data\Thumbs.db`, 3, false},
		{`C:\Windows\Temp\x.log`, 3, false}, // over C$, by who looks after the machine
		{`\\srv\pipe\spoolss`, 3, false},
	} {
		if got := (openShared{path: c.path, may: c.may}).counts(shares); got != c.want {
			t.Errorf("%s, %d: %v", c.path, c.may, got)
		}
	}

	file := func(path, user string) openShared { return openShared{path: path, user: user, may: 3} }
	pc := func(from, user string, opens uint32) shareSession {
		return shareSession{from: from, user: user, opens: opens}
	}
	own := shareSession{from: "192.0.2.10", user: "backup", opens: 2, own: true}
	for _, c := range []struct {
		name     string
		files    []openShared
		sessions []shareSession
		want     OpenFiles
	}{
		{"nothing", nil, []shareSession{pc("192.0.2.21", "anna", 1)}, OpenFiles{}},
		{"one person, one file", []openShared{file("a", "anna")}, []shareSession{pc("192.0.2.21", "Anna", 1), pc("192.0.2.22", "ben", 4)}, OpenFiles{1, 1}},
		{"one file that three have open", []openShared{file("a.dbf", "anna"), file("A.DBF", "ben"), file("a.dbf", "carl")},
			[]shareSession{pc("192.0.2.21", "anna", 1), pc("192.0.2.22", "ben", 1), pc("192.0.2.23", "carl", 1)}, OpenFiles{1, 3}},
		{"five PCs with one account, one of them has a file open", []openShared{file("a", "shop")},
			[]shareSession{pc("192.0.2.21", "shop", 1), pc("192.0.2.22", "shop", 1), pc("192.0.2.23", "shop", 2), pc("192.0.2.24", "shop", 1), pc("192.0.2.25", "shop", 0)}, OpenFiles{1, 1}},
		{"five PCs with one account, all in the stock list", []openShared{file("s", "shop"), file("s", "shop"), file("s", "shop"), file("i", "shop"), file("i", "shop"), file("i", "shop")},
			[]shareSession{pc("192.0.2.21", "shop", 2), pc("192.0.2.22", "shop", 2), pc("192.0.2.23", "shop", 2)}, OpenFiles{2, 3}},
		{"a PC that is connected with two accounts", []openShared{file("a", "anna"), file("b", "admin")},
			[]shareSession{pc("192.0.2.21", "anna", 1), pc("192.0.2.21", "admin", 1)}, OpenFiles{2, 1}},
		{"Windows does not say who is connected", []openShared{file("a", "anna"), file("b", "")}, nil, OpenFiles{2, 0}},
		{"a program of this machine, on its own share", []openShared{file("a", "backup"), file("b", "anna")}, []shareSession{own, pc("192.0.2.21", "anna", 1)}, OpenFiles{1, 1}},
		{"the same account here and elsewhere", []openShared{file("a", "backup")}, []shareSession{own, pc("192.0.2.21", "backup", 1)}, OpenFiles{1, 1}},
	} {
		if got := countOpen(c.files, c.sessions); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}
