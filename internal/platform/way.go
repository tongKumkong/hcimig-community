package platform

// Way is how the disks of a source came from its platform to the reader. From there to the
// new VM they are always encrypted, and so is everything that is read in the machine itself,
// from VMware and on a Hyper-V host: a reader says it only where it can be otherwise.
type Way struct {
	How   string `json:"how"`             // WayISCSI, WayNBD, WayHTTPS
	Clear bool   `json:"clear,omitempty"` // it was not encrypted
	From  string `json:"from,omitempty"`  // the platform's address (several: with commas)
	To    string `json:"to,omitempty"`    // the reader's
}

const (
	WayISCSI = "iSCSI" // Nutanix: never encrypted
	WayNBD   = "NBD"   // SCP: the disk port of a node
	WayHTTPS = "HTTPS" // Nutanix: the image download
)
