package source

import (
	"encoding/binary"
	"reflect"
	"testing"
)

// P1c of the lab on release 142: the answer for the 255 clusters of the
// missed block is longer than the first buffer. Every entry the buffer holds
// keeps its cluster, the answer says it is not complete and what it needs,
// and each cluster asked about gets the stream named for it.
func TestParseStreamHitsPartialAnswer(t *testing.T) {
	entry := func(name string, lcn int64) []byte {
		e := lookupEntry(name, true)
		binary.LittleEndian.PutUint64(e[16:], uint64(lcn))
		return e
	}
	head := make([]byte, 16)
	binary.LittleEndian.PutUint32(head, 16)
	binary.LittleEndian.PutUint32(head[4:], 3) // three matches
	b := append(append(head, entry(`\model_msdblog.ldf`, 100)...), entry(`\model_msdblog.ldf`, 101)...)
	full := append(append([]byte{}, b...), entry(`\Windows\softwaredistribution\DataStore\Logs`, 107)...)
	binary.LittleEndian.PutUint32(b[8:], uint32(len(full)))
	binary.LittleEndian.PutUint32(full[8:], uint32(len(full)))
	hits, need, complete, err := parseStreamHits(b)
	if err != nil || complete || need != len(full) || len(hits) != 2 || hits[1].Cluster != 101 {
		t.Fatalf("part: %+v need %d complete %v %v", hits, need, complete, err)
	}
	hits, _, complete, err = parseStreamHits(full)
	if err != nil || !complete || len(hits) != 3 {
		t.Fatalf("full: %+v %v %v", hits, complete, err)
	}
	got := ownerByCluster([]int64{107, 100, 105}, hits)
	if !reflect.DeepEqual(got, []string{`\Windows\softwaredistribution\DataStore\Logs`, `\model_msdblog.ldf`, ""}) {
		t.Fatalf("owners %q", got)
	}
}
