package source

// What other machines have open in the shared folders of this one.
//
// Who is signed in to a server says nothing about the people who work with its files from
// their own PCs, and a cutover takes these files from under them: what a program is writing
// when the network goes is cut off in the middle, and what is saved later is not on the new
// VM. So they are counted for the person who is about to cut the machine over.
//
// A file counts when another machine may write to it: one that is only read loses nothing.
// Windows says under which account a file is open, and which machines are connected with
// that account. Both are used to count; only the two numbers are kept.

import "strings"

// OpenFiles is that: each file counts once.
type OpenFiles struct {
	Files     int
	Computers int // that have them open; 0: not known
}

// openShared is one time that a file is open over a share.
type openShared struct {
	path, user string
	may        uint32
}

// shareSession is one machine that is connected to the shares with an account.
type shareSession struct {
	from, user string
	opens      uint32
	own        bool // this machine itself, over the network
}

const mayWrite = 2 | 4 // Windows' PERM_FILE_WRITE, PERM_FILE_CREATE

// counts: somebody can lose work in it. Not the files that programs keep beside the one a
// person works with (Office and Access note there who has it open, Explorer its small
// pictures), nor those reached over Windows' own shares (shareOf).
func (f openShared) counts(shares []sharedFolder) bool {
	n := strings.ToLower(baseName(f.path))
	return f.may&mayWrite != 0 && !strings.HasPrefix(n, "~$") && !strings.HasSuffix(n, ".ldb") && !strings.HasSuffix(n, ".laccdb") && n != "thumbs.db" &&
		shareOf(f.path, shares) != ""
}

// countOpen counts files that count, and the machines that have them open. Where several
// machines use one account, Windows does not say which of them has a file open: then no
// more of them count than that account has files open.
func countOpen(files []openShared, sessions []shareSession) OpenFiles {
	from, own := map[string]map[string]bool{}, map[string]bool{} // by account
	for _, s := range sessions {
		u := strings.ToLower(s.user)
		switch {
		case s.opens == 0:
		case s.own:
			own[u] = true
		case from[u] == nil:
			from[u] = map[string]bool{s.from: true}
		default:
			from[u][s.from] = true
		}
	}
	names, opens := map[string]bool{}, map[string]int{}
	for _, f := range files {
		u := strings.ToLower(f.user)
		if own[u] && from[u] == nil {
			continue // a program of this machine, on its own share
		}
		names[strings.ToLower(f.path)] = true
		opens[u]++
	}
	all, n := map[string]bool{}, 0
	for u, times := range opens {
		for c := range from[u] {
			all[c] = true
		}
		if times > len(from[u]) {
			times = len(from[u])
		}
		n += times
	}
	if n > len(all) { // a machine that is connected with two accounts
		n = len(all)
	}
	return OpenFiles{Files: len(names), Computers: n}
}
