package source

import "testing"

// A folder somebody shared makes a file server; a printer, its drivers and
// the profiles that a PC shares by itself do not.
func TestSharedFolders(t *testing.T) {
	share := func(name, path, typ string) fntsValue {
		return fntsValue{Name: name, Lines: []string{"CATimeout=0", "CSCFlags=0", "MaxUses=4294967295", "Path=" + path, "Permissions=0", "ShareName=" + name, "Type=" + typ}}
	}
	for _, c := range []struct {
		name string
		vals []fntsValue
		want int
	}{
		{"nothing is shared", nil, 0},
		{"two folders, one of them hidden", []fntsValue{share("Data", `D:\Data`, "0"), share("Home$", `D:\Home`, "0")}, 2},
		{"a printer and its drivers", []fntsValue{share("Printer", "Office,LocalsplOnly", "1"), share("print$", `C:\Windows\system32\spool\drivers`, "0")}, 0},
		{"a PC that shares its public folders", []fntsValue{share("Users", `C:\Users`, "0")}, 0},
		{"a folder of users on a server", []fntsValue{share("Users", `D:\Shares\Users`, "0")}, 1},
		{"a value that says nothing of its kind", []fntsValue{{Name: "Odd", Lines: []string{`Path=D:\Odd`}}}, 0},
	} {
		if n := len(sharedFolders(c.vals)); n != c.want {
			t.Errorf("%s: %d, want %d", c.name, n, c.want)
		}
	}
}
