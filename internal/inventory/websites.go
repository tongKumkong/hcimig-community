package inventory

// WebSite is a web site that the running system serves, as the settings of its web
// server name it. A web server takes the connections for all of its sites on one port,
// and chooses by the name in the question: an open port says nothing of any of them.
type WebSite struct {
	// Name: "" for the site that answers whoever asks by the address alone, where the
	// settings name none for that port.
	Name string `json:"name,omitempty"`
	Port int    `json:"port"`
	TLS  bool   `json:"tls,omitempty"`
	// Addr: the one address to which it is bound; "" for every address of the machine.
	Addr string `json:"addr,omitempty"`
}
