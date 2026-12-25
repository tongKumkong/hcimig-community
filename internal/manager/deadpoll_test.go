package manager

import (
	"context"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// An agent that updates itself ends while its long poll waits here, and its
// new program enrols again with the same id and secret. A verify ordered
// 2 s later never began (the lab): the dead poll was woken, took the
// command and wrote it to a closed connection. A poll whose caller is gone
// takes nothing; the living poll gets the command.
func TestCommandIsNotTakenByThePollOfAnEndedProgram(t *testing.T) {
	m, _ := testManager(t)
	n, err := m.register(&RegisterReq{Kind: "agent", Name: "w1", Machine: &inventory.Machine{Hostname: "w1", Platform: "windows", OS: "Windows Server 2022",
		Disks: []inventory.Disk{{Name: "PhysicalDrive0", Size: 8 << 30, Boot: true}}}}, "192.0.2.40")
	if err != nil {
		t.Fatal(err)
	}
	ctx, gone := context.WithCancel(context.Background())
	took := make(chan []Command, 1)
	go func() {
		c, _ := m.pollCtx(ctx, n.ID, n.Secret, nodeWord{}, 30*time.Second)
		took <- c
	}()
	time.Sleep(100 * time.Millisecond) // the old program's poll waits
	gone()                             // the old program ends
	select {
	case c := <-took:
		if len(c) != 0 {
			t.Fatalf("the ended poll took %v", c)
		}
	case <-time.After(2 * time.Second):
		// Without the fix it is still waiting: the order below wakes it.
	}
	m.mu.Lock()
	m.enqueue(n, Command{Cmd: CmdInventoryNow})
	m.mu.Unlock()
	time.Sleep(200 * time.Millisecond) // the new program polls a moment later
	got, err := m.poll(n.ID, n.Secret, nil, time.Second)
	if err != nil || len(got) != 1 || got[0].Cmd != CmdInventoryNow {
		t.Fatalf("the new program's poll got %v (%v)", got, err)
	}
}
