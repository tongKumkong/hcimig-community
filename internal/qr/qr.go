// Package qr draws a QR code (ISO/IEC 18004): what a phone scans instead of a text that a
// person would have to type. Bytes only, error correction M, up to version 15, which is
// 412 bytes.
package qr

import "errors"

// perBlock and blocks: for each version the error correction bytes of a block, and the
// number of blocks (the standard's table for M).
var (
	perBlock = [...]int{0, 10, 16, 26, 18, 24, 16, 18, 22, 22, 26, 30, 22, 22, 24, 24}
	blocks   = [...]int{0, 1, 1, 1, 2, 2, 4, 4, 4, 5, 5, 5, 8, 9, 9, 10}
)

type code struct {
	n       int      // modules on a side
	dark    [][]bool // [row][column]
	pattern [][]bool // finders, timing, alignment, format, version: no data there
}

// Encode returns the rows of the code, true for a dark module, without the quiet zone
// (4 light modules on each side) that whoever draws it has to leave.
func Encode(text string) ([][]bool, error) {
	for v := 1; v < len(blocks); v++ {
		count := 8 // bits of the length
		if v > 9 {
			count = 16
		}
		room := rawBits(v)/8 - perBlock[v]*blocks[v]
		if 4+count+8*len(text) > 8*room {
			continue
		}
		c := blank(v)
		c.place(interleave(payload(text, count, room), v))
		return c.best().dark, nil
	}
	return nil, errors.New("too long for a QR code")
}

// rawBits: how many modules of version v are left for data and error correction.
func rawBits(v int) int {
	r := (16*v+128)*v + 64
	if v >= 2 {
		a := v/7 + 2
		r -= (25*a-10)*a - 55
		if v >= 7 {
			r -= 36
		}
	}
	return r
}

// payload: byte mode, the length, the text, and the filling up to room bytes.
func payload(text string, count, room int) []byte {
	var out []byte
	var acc, n uint
	put := func(v uint, bits int) {
		for i := bits - 1; i >= 0; i-- {
			acc = acc<<1 | v>>uint(i)&1
			if n++; n == 8 {
				out, acc, n = append(out, byte(acc)), 0, 0
			}
		}
	}
	put(4, 4)
	put(uint(len(text)), count)
	for i := 0; i < len(text); i++ {
		put(uint(text[i]), 8)
	}
	for i := 0; i < 4 && len(out) < room; i++ {
		put(0, 1)
	}
	for n > 0 {
		put(0, 1)
	}
	for pad := byte(0xec); len(out) < room; pad ^= 0xec ^ 0x11 {
		out = append(out, pad)
	}
	return out
}

func mul(x, y byte) byte { // in GF(2^8) modulo x^8+x^4+x^3+x^2+1
	z := 0
	for i := 7; i >= 0; i-- {
		z = z<<1 ^ (z>>7)*0x11d ^ int(y>>uint(i)&1)*int(x)
	}
	return byte(z)
}

// correction: the n Reed-Solomon bytes of data.
func correction(data []byte, n int) []byte {
	div := make([]byte, n)
	div[n-1] = 1
	root := byte(1)
	for i := 0; i < n; i++ {
		for j := range div {
			div[j] = mul(div[j], root)
			if j+1 < n {
				div[j] ^= div[j+1]
			}
		}
		root = mul(root, 2)
	}
	rem := make([]byte, n)
	for _, b := range data {
		f := b ^ rem[0]
		copy(rem, rem[1:])
		rem[n-1] = 0
		for i := range rem {
			rem[i] ^= mul(div[i], f)
		}
	}
	return rem
}

// interleave splits the data into the blocks of the version, gives each its error
// correction, and takes them byte by byte in turn.
func interleave(data []byte, v int) []byte {
	nb, ec, raw := blocks[v], perBlock[v], rawBits(v)/8
	short, long := raw/nb-ec, raw%nb // the last blocks have a byte more
	var d, e [][]byte
	for i, at := 0, 0; i < nb; i++ {
		n := short
		if i >= nb-long {
			n++
		}
		d = append(d, data[at:at+n])
		e = append(e, correction(data[at:at+n], ec))
		at += n
	}
	var out []byte
	for i := 0; i <= short; i++ {
		for _, b := range d {
			if i < len(b) {
				out = append(out, b[i])
			}
		}
	}
	for i := 0; i < ec; i++ {
		for _, b := range e {
			out = append(out, b[i])
		}
	}
	return out
}

func (c *code) set(row, col int, dark bool) { c.dark[row][col], c.pattern[row][col] = dark, true }

func abs(a int) int {
	if a < 0 {
		return -a
	}
	return a
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// blank: the patterns of version v, without data and format.
func blank(v int) *code {
	c := &code{n: 4*v + 17}
	for i := 0; i < c.n; i++ {
		c.dark, c.pattern = append(c.dark, make([]bool, c.n)), append(c.pattern, make([]bool, c.n))
	}
	for i := 0; i < c.n; i++ {
		c.set(6, i, i%2 == 0)
		c.set(i, 6, i%2 == 0)
	}
	for _, at := range [][2]int{{3, 3}, {3, c.n - 4}, {c.n - 4, 3}} {
		for y := -4; y <= 4; y++ {
			for x := -4; x <= 4; x++ {
				if r, k := at[0]+y, at[1]+x; r >= 0 && r < c.n && k >= 0 && k < c.n {
					ring := max(abs(x), abs(y))
					c.set(r, k, ring != 2 && ring != 4)
				}
			}
		}
	}
	if v >= 2 {
		n := v/7 + 2
		step := (v*4 + n*2 + 1) / (n*2 - 2) * 2
		at := []int{6}
		for p := c.n - 7 - (n-2)*step; p < c.n; p += step {
			at = append(at, p)
		}
		for i, r := range at {
			for k, col := range at {
				if i == 0 && k == 0 || i == 0 && k == n-1 || i == n-1 && k == 0 {
					continue // a finder is there
				}
				for y := -2; y <= 2; y++ {
					for x := -2; x <= 2; x++ {
						c.set(r+y, col+x, max(abs(x), abs(y)) != 1)
					}
				}
			}
		}
	}
	if v >= 7 {
		rem := v
		for i := 0; i < 12; i++ {
			rem = rem<<1 ^ (rem>>11)*0x1f25
		}
		for i, bits := 0, v<<12|rem; i < 18; i++ {
			a, b, dark := c.n-11+i%3, i/3, bits>>uint(i)&1 == 1
			c.set(b, a, dark)
			c.set(a, b, dark)
		}
	}
	c.format(0) // its place is taken before the data comes
	return c
}

// format writes the error correction level and the mask, twice.
func (c *code) format(mask int) {
	data := mask // M is 0
	rem := data
	for i := 0; i < 10; i++ {
		rem = rem<<1 ^ (rem>>9)*0x537
	}
	bits := (data<<10 | rem) ^ 0x5412
	bit := func(i int) bool { return bits>>uint(i)&1 == 1 }
	for i := 0; i <= 5; i++ {
		c.set(i, 8, bit(i))
	}
	c.set(7, 8, bit(6))
	c.set(8, 8, bit(7))
	c.set(8, 7, bit(8))
	for i := 9; i < 15; i++ {
		c.set(8, 14-i, bit(i))
	}
	for i := 0; i < 8; i++ {
		c.set(8, c.n-1-i, bit(i))
	}
	for i := 8; i < 15; i++ {
		c.set(c.n-15+i, 8, bit(i))
	}
	c.set(c.n-8, 8, true)
}

// place fills the free modules from the right to the left, up and down in turn.
func (c *code) place(data []byte) {
	i := 0
	for right := c.n - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		for k := 0; k < c.n; k++ {
			for j := 0; j < 2; j++ {
				row, col := k, right-j
				if (right+1)&2 == 0 {
					row = c.n - 1 - k
				}
				if !c.pattern[row][col] && i < 8*len(data) {
					c.dark[row][col] = data[i/8]>>uint(7-i%8)&1 == 1
					i++
				}
			}
		}
	}
}

func (c *code) masked(mask int) *code {
	out := &code{n: c.n, pattern: c.pattern}
	for y := range c.dark {
		row := append([]bool(nil), c.dark[y]...)
		for x := range row {
			var on bool
			switch mask {
			case 0:
				on = (x+y)%2 == 0
			case 1:
				on = y%2 == 0
			case 2:
				on = x%3 == 0
			case 3:
				on = (x+y)%3 == 0
			case 4:
				on = (x/3+y/2)%2 == 0
			case 5:
				on = x*y%2+x*y%3 == 0
			case 6:
				on = (x*y%2+x*y%3)%2 == 0
			case 7:
				on = ((x+y)%2+x*y%3)%2 == 0
			}
			row[x] = row[x] != (on && !c.pattern[y][x])
		}
		out.dark = append(out.dark, row)
	}
	out.format(mask)
	return out
}

// best takes of the eight masks the one that is read most easily, by the standard's rules.
func (c *code) best() *code {
	var out *code
	least := 0
	for mask := 0; mask < 8; mask++ {
		m := c.masked(mask)
		if p := m.penalty(); out == nil || p < least {
			out, least = m, p
		}
	}
	return out
}

func (c *code) penalty() int {
	p, dark := 0, 0
	line := func(at func(i int) bool) {
		run, hist := 0, 0
		for i := 0; i < c.n; i++ {
			if i > 0 && at(i) == at(i-1) {
				run++
			} else {
				run = 1
			}
			if run == 5 {
				p += 3
			} else if run > 5 {
				p++
			}
			hist = hist << 1 & 0x7ff
			if at(i) {
				hist |= 1
			}
			if i >= 10 && (hist == 0x5d || hist == 0x5d0) { // looks like a finder
				p += 40
			}
		}
	}
	for k := 0; k < c.n; k++ {
		line(func(i int) bool { return c.dark[k][i] })
		line(func(i int) bool { return c.dark[i][k] })
		for i := 0; i < c.n; i++ {
			d := c.dark[k][i]
			if d {
				dark++
			}
			if k > 0 && i > 0 && d == c.dark[k-1][i] && d == c.dark[k][i-1] && d == c.dark[k-1][i-1] {
				p += 3
			}
		}
	}
	all := c.n * c.n
	return p + abs(dark*20-all*10)/all*10
}
