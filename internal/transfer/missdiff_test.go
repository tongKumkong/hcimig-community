package transfer

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// P1c of the lab on release 142: which 4 KiB pieces of a missed block
// differed, and whether the new VM held zeros there.
func TestBlockDiffPieces(t *testing.T) {
	old := make([]byte, 64<<10)
	cur := make([]byte, 64<<10)
	cur[5*4096+7] = 1 // piece 5: the new VM held zeros
	cur[9*4096] = 2   // piece 9
	old[9*4096+1] = 3 // ... it held other data
	d := blockDiff(1<<20, old, cur)
	if d.Pieces != 2 || len(d.At) != 2 || d.At[0] != 1<<20+5*4096 || d.At[1] != 1<<20+9*4096 || d.WasZero {
		t.Fatalf("%+v", d)
	}
	old[9*4096+1] = 0
	if d := blockDiff(0, old, cur); !d.WasZero || d.Pieces != 2 {
		t.Fatalf("zeros before: %+v", d)
	}
	// A block written as zeros (cur nil) over data: every piece with data.
	for p := 0; p < 16; p++ {
		old[p*4096] = 1
	}
	if d := blockDiff(0, old, nil); d.Pieces != 16 || len(d.At) != diffPiecesKept || d.WasZero {
		t.Fatalf("zeroed: %+v", d)
	}
	if d := blockDiff(0, cur, cur); d.Pieces != 0 || d.WasZero {
		t.Fatalf("same: %+v", d)
	}
}

// The words for the record, with the owners a source names for each piece.
type placeDisk struct {
	liveAreaDisk
	asked []int64
}

func (p *placeDisk) PlaceOwners(offs []int64) []string {
	p.asked = offs
	out := make([]string, len(offs))
	out[0] = `cluster 0x17d292 of C: \Windows\softwaredistribution\DataStore\Logs`
	return out
}

func TestMissedWhereWords(t *testing.T) {
	src := &placeDisk{}
	w := missedWhere(src, []BlockDiff{{Offset: 6684672000, Pieces: 3, At: []int64{6684672000 + 8192, 6684672000 + 12288}}})
	if len(w) != 1 || !strings.Contains(w[0], `byte 6684672000: 3 of its 4 KiB pieces differed (the new VM held other data there): at 6684680192 (cluster 0x17d292 of C: \Windows\softwaredistribution\DataStore\Logs), 6684684288 and 1 more`) {
		t.Fatalf("%q", w)
	}
	if len(src.asked) != 2 {
		t.Fatalf("asked %v", src.asked)
	}
	if missedWhere(src, nil) != nil {
		t.Fatal("nothing from an old receiver")
	}
}

// Old and new ends: a sender that does not ask sends nothing new, and an
// older receiver's disk_ack has no missed_diffs: nothing more is said.
func TestDiffsFieldsOldPeers(t *testing.T) {
	b, _ := json.Marshal(Msg{Op: "disk_begin", Disk: 1})
	if bytes.Contains(b, []byte("diffs")) {
		t.Fatalf("a sender that does not ask sends nothing new: %s", b)
	}
	var m Msg
	if err := json.Unmarshal([]byte(`{"op":"disk_ack","disk":0,"stats":{"disk":0,"write_errors":0,"written_bytes":5}}`), &m); err != nil || m.Stats == nil || m.Stats.MissedDiffs != nil {
		t.Fatalf("%+v %v", m, err)
	}
}
