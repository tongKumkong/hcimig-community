package source

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"hcimig/internal/transfer"
)

// The writers' own words decide which databases are read at every copy, not a
// list of services. A server with AD LDS and an application hcimig has never
// heard of: until 2026-12-24 neither database was looked at, and the record of
// writes was trusted for both.
func TestDatabasesOfEveryWriterThatRecoversAreRead(t *testing.T) {
	rec := []recovering{
		{Writer: "ADAM (Portal) Writer", Files: []writerFile{
			{Path: `%ProgramFiles%\Microsoft ADAM\Portal\data`, Spec: "adamntds.dit"},
			{Path: `%ProgramFiles%\Microsoft ADAM\Portal\data`, Spec: "edb*.log"}}},
		{Writer: "Example Ledger Writer", Files: []writerFile{{Path: `E:\ledger\`, Spec: "*", Deep: true}}},
	}
	f := &fakeVSS{t: t, plans: []fakeSession{{before: prepWriters, after: okWriters, recovers: rec}}}
	set := makeShadowSet(f.opener, threeVols, "", quick())
	if !reflect.DeepEqual(set.recovers, rec) {
		t.Fatalf("%+v", set)
	}
	env := func(k string) string { return map[string]string{"ProgramFiles": `C:\Program Files`}[k] }
	stores := recoverStores(set.recovers, env)
	tree := map[string][2][]string{
		`\Program Files\Microsoft ADAM\Portal\data`: {{"adamntds.dit", "edb.log", "edb.chk", "temp.edb"}, nil},
		`\ledger`:      {{"head.db"}, {"2025"}},
		`\ledger\2025`: {{"q1.db"}, nil},
	}
	list := func(rel string) (files, dirs []string, err error) { d := tree[rel]; return d[0], d[1], nil }
	paths, dirs, what, left := rewrittenPaths(threeVols[0].name, "C:", stores, list)
	const data = `\Program Files\Microsoft ADAM\Portal\data`
	// The engine's checkpoint and temporary files too, which no writer names.
	if got := paths[len(ntfsRewritten):]; !reflect.DeepEqual(got, []string{data + `\adamntds.dit`, data + `\edb.log`, data + `\edb.chk`, data + `\temp.edb`}) {
		t.Errorf("C: %q", got)
	}
	if !reflect.DeepEqual(what, []string{"AD LDS (Portal)"}) || dirs[len(dirs)-1] != data || len(left) != 0 {
		t.Errorf("C: %v %q %v", what, dirs, left)
	}
	paths, _, what, _ = rewrittenPaths(threeVols[2].name, "E:", stores, list)
	if got := paths[len(ntfsRewritten):]; !reflect.DeepEqual(got, []string{`\ledger\head.db`, `\ledger\2025\q1.db`}) || !reflect.DeepEqual(what, []string{"Example Ledger Writer"}) {
		t.Errorf("E: %q %v", got, what)
	}

	// Descriptions that cannot be read cost the set nothing; the registry is
	// the other way to the databases.
	f = &fakeVSS{t: t, plans: []fakeSession{{before: prepWriters, after: okWriters, recovers: rec[:1], recoverErr: errors.New("writer 7 did not answer")}}}
	set = makeShadowSet(f.opener, threeVols, "", quick())
	if l := strings.Join(set.lines, "\n"); len(set.recovers) != 1 || !strings.Contains(l, "writer 7 did not answer") || strings.Contains(l, "WARNING") {
		t.Fatalf("%+v", set)
	}
}

func TestDatabasesOfSQLServerAreNotReadAgainAtEveryCopy(t *testing.T) {
	for flags, want := range map[uint32]bool{
		0: false,
		2: false, // SQL Server
		6: false,
		1: true,
		3: true, // Active Directory, AD LDS
	} {
		if recoversInside(flags) != want {
			t.Errorf("component flags %d: %v", flags, !want)
		}
	}
}

func TestEveryInstanceOfADLDSIsAskedForInTheRegistry(t *testing.T) {
	var got []string
	for _, v := range storeValues([]string{"Spooler", "ADAM_VMwareVCMSDS", "adam_two", "ADAM_"}) {
		if strings.HasPrefix(v.What, "AD LDS") {
			got = append(got, v.Key+"|"+v.Value+"|"+v.What)
		}
	}
	var want []string
	for _, s := range [][2]string{{"ADAM_VMwareVCMSDS", "VMwareVCMSDS"}, {"adam_two", "two"}} {
		for _, v := range []string{"DSA Database file", "Database log files path", "DSA Working Directory"} {
			want = append(want, s[0]+`\Parameters|`+v+"|AD LDS ("+s[1]+")")
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if n := len(storeValues(nil)); n != len(appStoreValues) {
		t.Errorf("%d", n)
	}
	for w, want := range map[string]string{"NTDS": "Active Directory", "ADAM (VMwareVCMSDS) Writer": "AD LDS (VMwareVCMSDS)",
		"Dhcp Jet Writer": appStoreValues[len(appStoreValues)-1].What, "Certificate Authority": "Certificate Services", "ADAM () Writer": "ADAM () Writer", "Other": "Other"} {
		if got := writerOwner(w); got != want {
			t.Errorf("%q: %q, want %q", w, got, want)
		}
	}
}

// A volume is known by its id: a database server mounts volumes in folders of
// C:, one volume often in two of them, and a folder can be a link to another
// volume.
func TestAStoreIsFoundOnTheVolumeItLiesOn(t *testing.T) {
	const c, db = `\\?\Volume{0c}\`, `\\?\Volume{db}\`
	final := func(p string) string {
		return map[string]string{
			`C:\Databases\DB1`: db + `DB1.db`, `C:\Link`: db + `linked`,
			`C:\Windows\NTDS`: c + `Windows\NTDS`, `D:\`: db}[p]
	}
	for _, x := range []struct {
		path, vol, label, want string
		ok                     bool
	}{
		{`C:\Databases\DB1`, db, `C:\Volumes\Vol1\`, `\DB1.db`, true}, // mounted in two folders
		{`C:\Databases\DB1`, c, "C:", "", false},
		{`C:\Link`, db, `D:`, `\linked`, true},
		{`C:\Link`, c, "C:", "", false},
		{`C:\Windows\NTDS`, c, "C:", `\Windows\NTDS`, true},
		{`D:\`, db, "D:", "", true}, // the volume's root
		// Not there on the running machine: by the names people use.
		{`C:\Gone\x`, c, "C:", `\Gone\x`, true},
		{`\\?\C:\Gone\x`, c, "C:", `\Gone\x`, true},
		{`C:\Volumes\Vol1\y`, db, `C:\Volumes\Vol1\`, `\y`, true},
		{`C:\Volumes\Vol10\y`, db, `C:\Volumes\Vol1\`, "", false},
		{`C:\a\..\b`, c, "C:", "", false},
		{`\\server\share\x`, c, "C:", "", false},
		{``, c, "C:", "", false},
		{`C:\x`, db, "", "", false},
	} {
		got, ok := storeOn(placeStores([]appStore{{Path: x.path}}, final)[0].Path, x.vol, x.label)
		if got != x.want || ok != x.ok {
			t.Errorf("%s on %s (%s): %q %v, want %q %v", x.path, x.label, x.vol, got, ok, x.want, x.ok)
		}
	}
}

// A certificate server that no backup looked after holds thousands of closed
// logs. What was written inside the shadow copy is the newest there, and the
// lister hands out the newest first.
func TestTheNewestOfThousandsOfLogsAreRead(t *testing.T) {
	logs := []string{"edb.log", "edb.chk"}
	for i := 9000; i > 0; i-- {
		logs = append(logs, fmt.Sprintf("edb%05X.log", i))
	}
	logs = append(logs, "ca.edb") // closed long ago as far as its folder says
	list := func(rel string) ([]string, []string, error) {
		switch rel {
		case `\CertLog`:
			return logs, nil, nil
		case "":
			return []string{"pagefile.sys", "app.edb"}, []string{"Windows"}, nil
		}
		return nil, nil, nil
	}
	stores := []appStore{{Path: `C:\CertLog`, Dir: true, Spec: "ca.edb", What: "x"}, {Path: `C:\CertLog`, Dir: true, Spec: "edb*.log", What: "x"}, {Path: `C:\`, Dir: true, Spec: "*.edb", What: "y"}}
	paths, _, _, left := rewrittenPaths("v", "C:", stores, list)
	all := strings.Join(paths, "|") + "|"
	for _, want := range []string{`\CertLog\ca.edb|`, `\CertLog\edb.log|`, `\CertLog\edb.chk|`, `\CertLog\edb02328.log|`, `|\app.edb|`} {
		if !strings.Contains(all, want) {
			t.Errorf("%s is not read", want)
		}
	}
	if len(paths) > len(ntfsRewritten)+1100 || strings.Contains(all, "pagefile") || strings.Contains(all, "edb00001.log") || len(left) != 0 {
		t.Errorf("%d paths, left out %v", len(paths), left)
	}
	// Folders without end are cut, and that is said once.
	deep := func(rel string) ([]string, []string, error) { return nil, []string{"a", "b"}, nil }
	if _, _, _, left := rewrittenPaths("v", "C:", []appStore{{Path: `C:\App`, Dir: true, Deep: true, What: "Example Ledger Writer"}}, deep); !reflect.DeepEqual(left, []string{"Example Ledger Writer: more than 1024 folders"}) {
		t.Errorf("%q", left)
	}
}

func TestFileNamesAsAWriterMeansThem(t *testing.T) {
	for _, x := range []struct {
		spec, name string
		want       bool
	}{
		{"*", "a", true}, {"*.*", "noext", true}, {"edb*.log", "EDB00001.LOG", true}, {"edb*.log", "edb.log", true}, {"edb*.log", "edb.chk", false},
		{"adamntds.dit", "AdamNtds.dit", true}, {"adamntds.dit", "adamntds.dit.bak", false}, {"e??.log", "edb.log", true}, {"e??.log", "edbx.log", false},
		{"*a*b", "xaxxb", true}, {"*a*b", "xaxxbc", false}, {"", "x", false}, {"ฐาน*", "ฐานข้อมูล.db", true},
	} {
		if got := specMatch(x.spec, x.name); got != x.want {
			t.Errorf("%q %q: %v", x.spec, x.name, got)
		}
	}
}

// A place that is not known can be anywhere on its volume: the volume is read
// whole, as when the look for the places was cut short. Until 2026-12-24 the
// copy went on without it and left a warning, and since a Windows machine's
// record is trusted, no compare before the cutover finds it either.
func TestAVolumeWithAPlaceThatIsNotKnownIsReadWhole(t *testing.T) {
	const start, length = 1 << 20, 40 << 30
	denied := []string{"$Secure: denied", "the index of Windows: denied"}
	whole := []transfer.Extent{{Offset: start, Length: length}}
	if got := wholeWhen("", denied, start, length); !reflect.DeepEqual(got, whole) {
		t.Errorf("a place not known: %v", got)
	}
	if got := wholeWhen("the time for it ran out", nil, start, length); !reflect.DeepEqual(got, whole) {
		t.Errorf("the look was cut short: %v", got)
	}
	if got := wholeWhen("", nil, start, length); got != nil {
		t.Errorf("every place known: %v", got)
	}
	if l := unplacedLine("C:", nil, length); l != "" {
		t.Error(l)
	}
	l := unplacedLine("C:", denied, length)
	for _, want := range []string{"C: ", "$Secure: denied; the index of Windows: denied", "the whole volume (40.0 GiB", "at this copy and the next"} {
		if !strings.Contains(l, want) {
			t.Errorf("%q is not in: %s", want, l)
		}
	}
	for _, f := range []string{"writerareas.go", "fnts.go"} {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(src), "left to the compare before the cutover") {
			t.Errorf("%s still promises a compare that is not made", f)
		}
	}
}
