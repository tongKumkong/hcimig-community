package inventory

// ByHand is something that runs on the machine now and that the machine does
// not start by itself: after the next start, and a migration is one, it is
// not there.
type ByHand struct {
	// What: "app.service (java, port 8080)", "container web (nginx:1.27)",
	// "file system /data (/dev/sdb1)".
	What string `json:"what"`
	// Fix: what the machine's administrator does about it ("systemctl
	// enable app.service").
	Fix string `json:"fix"`
}
