package inventory

// Programs on a Windows that were told to work with one network card out of several.
//
// Control software, a call recorder or a backup agent on a server in two networks is told
// which card to use, and many keep that by what Windows calls the card ("vmxnet3 Ethernet
// Adapter #2") or by the number of its adapter. The new VM has other cards. Addresses and
// the names of the connections come back, a ping is answered, and the program finds no card
// or stays silent. Nobody looks for it there.
//
// So the settings of programs in the copied registry are asked for the cards of the old
// machine. Many programs keep a list of the cards, and that is no choice: told is only one
// that knows some card and not all that are in use. What a program keeps in a file of its
// own, or for one user, this look does not see.

import (
	"encoding/binary"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf16"
)

const (
	winNets = `SYSTEM\CurrentControlSet\Control\Network\{4D36E972-E325-11CE-BFC1-08002BE10318}`
	winIPs  = `SYSTEM\CurrentControlSet\Services\Tcpip\Parameters\Interfaces`

	winNetClass = `SYSTEM\CurrentControlSet\Control\Class\{4D36E972-E325-11CE-BFC1-08002BE10318}`

	settingsMost = 50000 // so many keys are looked through
	settingsDeep = 24
)

// winNIC is a network card that is there.
type winNIC struct {
	id    string // the number of its adapter, in small letters and without brackets
	shown string // what Windows calls it, in small letters; "" when another is called the same
	maker string
	conn  string // the name of its connection
	used  bool   // it has an address
}

// SoftAdapter: a program or Windows made this adapter (guid: the id of its settings, pnp: the id
// of its device), it is no card: a team, a virtual switch, a VPN, Wi-Fi Direct. Cards are on every
// other bus, also on one that their maker's driver stands for, as the on-board cards of many
// servers (B06BDRV, EBDRV, MLX4). A bus with a number for its name can be either: NVIDIA's shows
// the cards of its boards, Windows' own the adapters of virtual Wi-Fi. There the driver has said
// what it is when it was installed.
func SoftAdapter(r Registry, guid, pnp string) bool {
	pnp = strings.ToUpper(pnp)
	for _, bus := range []string{`ROOT\`, `SWD\`, `SW\`, `BTH\`, `COMPOSITEBUS\`} {
		if strings.HasPrefix(pnp, bus) {
			return true
		}
	}
	if !strings.HasPrefix(pnp, `{`) {
		return false
	}
	for _, n := range r.Keys(winNetClass) {
		if k := winNetClass + `\` + n; strings.EqualFold(regText(r.Value(k, "NetCfgInstanceId")), guid) {
			return regNumber(r.Value(k, "Characteristics"))&4 == 0 // NCF_PHYSICAL
		}
	}
	return true
}

// networkCards lists the cards of this Windows that are there: no tunnel, no team and no
// adapter that a program made.
func networkCards(r Registry, here Presence) (out []winNIC) {
	for _, g := range r.Keys(winNets) {
		con := winNets + `\` + g + `\Connection`
		at := regText(r.Value(con, "PnpInstanceID"))
		if at == "" || SoftAdapter(r, g, at) || strings.HasPrefix(strings.ToUpper(at), `USB\`) || !here.Present(at) {
			continue // (USB: the card of a management controller, which programs do not list)
		}
		name := shownName(r, winEnum+`\`+at)
		c := winNIC{id: strings.ToLower(strings.Trim(g, "{}")), shown: strings.ToLower(name), maker: maker(r, winEnum+`\`+at), conn: regText(r.Value(con, "Name"))}
		if c.conn == "" {
			c.conn = name
		}
		for _, v := range []string{"IPAddress", "DhcpIPAddress"} {
			for _, a := range regList(r.Value(winIPs+`\`+g, v)) {
				c.used = c.used || a != "0.0.0.0"
			}
		}
		out = append(out, c)
	}
	same := map[string]int{}
	for _, c := range out {
		same[c.shown]++
	}
	for i := range out {
		if same[out[i].shown] > 1 {
			out[i].shown = ""
		}
	}
	return out
}

// anotherOfIt: what follows a card's name where the second of its kind is meant (" #2", or
// " _2" as the counters of Windows write it), or the tenth where the name ends in 1.
var anotherOfIt = regexp.MustCompile(`^( [#_])?[0-9]`)

// in: does this text of a program's settings (in small letters) name the card?
func (c winNIC) in(text string) bool {
	if strings.Contains(text, c.id) {
		return true
	}
	for len(c.shown) >= 8 {
		_, after, ok := strings.Cut(text, c.shown)
		if !ok {
			break
		}
		if !anotherOfIt.MatchString(after) {
			return true
		}
		text = after
	}
	return false
}

// WindowsCardChoices lists the programs whose settings name some of the network cards, and
// not all that are in use, each with the names of those connections. here: which devices are
// there; nil where nobody knows, and then none is told.
func WindowsCardChoices(r Registry, here Presence) []Attached {
	if here == nil {
		return nil
	}
	cards := networkCards(r, here)
	if len(cards) < 2 {
		return nil // there was nothing to choose
	}
	named, left := map[string]map[int]bool{}, settingsMost
	for _, top := range []string{`SOFTWARE`, `SOFTWARE\WOW6432Node`} {
		for _, by := range r.Keys(top) {
			if notAProgram[strings.ToLower(by)] || ofCards(cards, by) {
				continue
			}
			program := by
			look := func(text string) {
				text = strings.ToLower(text)
				for i, c := range cards {
					if c.in(text) {
						if named[program] == nil {
							named[program] = map[int]bool{}
						}
						named[program][i] = true
					}
				}
			}
			eachValue(r, top+`\`+by, look)
			for _, p := range r.Keys(top + `\` + by) {
				if program = by + `\` + p; strings.EqualFold(program, cardsSeen) {
					continue
				}
				look(p)
				eachSetting(r, top+`\`+program, 0, &left, look)
			}
		}
	}
	var out []Attached
	for program, is := range named {
		var conns []string
		all := true
		for i, c := range cards {
			if is[i] {
				conns = append(conns, c.conn)
			}
			all = all && (is[i] || !c.used)
		}
		if !all {
			sort.Strings(conns)
			out = append(out, Attached{Kind: AttachedChoice, Name: program, On: strings.Join(conns, ", ")})
		}
	}
	return CleanAttached(out)
}

// notAProgram: keys under SOFTWARE that Windows keeps itself.
var notAProgram = map[string]bool{"microsoft": true, "classes": true, "clients": true, "policies": true, "registeredapplications": true, "odbc": true, "wow6432node": true}

// cardsSeen: VMware Tools keep a list of the cards that they have seen (VMUpgradeHelper). One
// that was added later is not in it, and these tools do not stay on the new VM.
const cardsSeen = `VMware, Inc.\VMware Tools`

// ofCards: do the settings under this maker's name come with one of the cards? Such a
// program knows its maker's cards only, and is of no use without them.
func ofCards(cards []winNIC, by string) bool {
	for _, c := range cards {
		if sameMaker(by, c.maker) || sameMaker(by, c.shown) {
			return true
		}
	}
	return false
}

// sameMaker: "RedHat" and "Red Hat, Inc.", "Intel" and "Intel(R) PRO/1000", but not "Red
// Lion" and "Red Hat".
func sameMaker(a, b string) bool {
	words := func(s string) []string {
		return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	}
	begins := func(l []string, whole string) bool {
		s := ""
		for _, w := range l {
			if s += w; s == whole {
				return true
			}
		}
		return false
	}
	x, y := words(a), words(b)
	return begins(x, strings.Join(y, "")) || begins(y, strings.Join(x, ""))
}

// eachSetting calls f for the values of a key, and for the name and the values of each key
// below it.
func eachSetting(r Registry, key string, deep int, left *int, f func(string)) {
	if *left--; *left < 0 || deep > settingsDeep { // a damaged registry can lead in a circle
		return
	}
	eachValue(r, key, f)
	for _, k := range r.Keys(key) {
		f(k)
		eachSetting(r, key+`\`+k, deep+1, left, f)
	}
}

// eachValue calls f for the names and the texts of a key's values.
func eachValue(r Registry, key string, f func(string)) {
	for i, n := range r.Names(key) {
		if i == 1000 {
			return // a store of data, no settings
		}
		f(n)
		v := r.Value(key, n)
		if len(v) < 16 {
			continue // shorter than what any card is called
		}
		u := make([]uint16, len(v)/2)
		for i := range u {
			u[i] = binary.LittleEndian.Uint16(v[2*i:])
		}
		f(string(utf16.Decode(u)))
		f(string(v)) // some keep it in bytes of their own
	}
}
