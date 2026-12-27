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
	// Desk: the name of a program that runs in the session of somebody who is signed in to
	// a Windows: after a start it waits for a person there.
	Desk string `json:"desk,omitempty"`
	// Service: the name by which the system starts it. The new VM does that
	// at its first start (OwnServices).
	Service string `json:"service,omitempty"`
}

// OwnServices is what the system of a new VM says of the services that ran on
// its source when the final copy began (source/ran.go, cmd/hcimig-report).
type OwnServices struct {
	// All: how many there are.
	All int `json:"all"`
	// Down: those that do not run, More: so many beside those.
	Down []DownService `json:"down,omitempty"`
	More int           `json:"more,omitempty"`
	// For: seconds since that system was started, or a little less.
	For int `json:"for_s,omitempty"`
	// Started: those that are set to start by hand, and that hcimig started.
	Started []string `json:"started,omitempty"`
}

// DownService is one that ran on the source and does not run on the new VM.
type DownService struct {
	Name string `json:"name"`
	// ByHand: it is set to start by hand; hcimig starts it.
	ByHand bool `json:"by_hand,omitempty"`
	// Waits: it is starting, or its turn has not come.
	Waits bool `json:"waits,omitempty"`
	// Error: what the system says went wrong ("error 1067", "exit-code 1");
	// "": it ended by itself, and nothing did.
	Error string `json:"error,omitempty"`
}
