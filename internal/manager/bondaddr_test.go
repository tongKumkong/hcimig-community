package manager

import (
	"testing"

	"hcimig/internal/addrlook"
	"hcimig/internal/inventory"
)

// A source with a bond answers with the bond's address, which may be none
// of its cards': that is still the source, not another machine.
func TestBondThatAnswersIsTheSource(t *testing.T) {
	src := &Node{Machine: &inventory.Machine{NICs: []inventory.NIC{
		{Name: "eth0", MAC: "02:00:00:00:00:01", UsedMAC: "02:00:00:00:00:AA"},
		{Name: "eth1", MAC: "02:00:00:00:00:02", UsedMAC: "02:00:00:00:00:AA"},
	}}}
	got := addrAnswers(addrlook.Result{Found: []addrlook.Found{
		{Item: addrlook.Item{IP: "192.0.2.10"}, MAC: "02:00:00:00:00:aa"}, {Item: addrlook.Item{IP: "192.0.2.10"}, MAC: "02:00:00:00:00:02"}, {Item: addrlook.Item{IP: "192.0.2.10"}, MAC: "02:00:00:00:00:03"},
	}}, src)
	if len(got) != 3 || !got[0].Source || !got[1].Source || got[2].Source {
		t.Fatalf("%+v", got)
	}
}
