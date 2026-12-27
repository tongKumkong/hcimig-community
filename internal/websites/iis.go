package websites

import (
	"encoding/xml"
	"strings"

	"hcimig/internal/inventory"
)

// IIS: the sites of an IIS, from its applicationHost.config. A site that is set not to
// start serves nobody.
func IIS(config []byte) []inventory.WebSite {
	var c struct {
		Sites []struct {
			Start    string `xml:"serverAutoStart,attr"`
			Bindings []struct {
				Protocol string `xml:"protocol,attr"`
				Info     string `xml:"bindingInformation,attr"`
			} `xml:"bindings>binding"`
		} `xml:"system.applicationHost>sites>site"`
	}
	if xml.Unmarshal(config, &c) != nil {
		return nil
	}
	var r reader
	for _, s := range c.Sites {
		if strings.EqualFold(s.Start, "false") {
			continue
		}
		for _, b := range s.Bindings {
			tls := strings.EqualFold(b.Protocol, "https")
			i := strings.LastIndexByte(b.Info, ':') // "*:80:www.example.com"
			if !tls && !strings.EqualFold(b.Protocol, "http") || i < 0 {
				continue
			}
			if addr, port, ok := hostPort(b.Info[:i]); ok && port > 0 {
				r.add(Name(b.Info[i+1:]), addr, port, tls)
			}
		}
	}
	return r.sites()
}

// IISElsewhere: the settings of this IIS are kept in another place (redirection.config),
// and applicationHost.config here is not the one it works with.
func IISElsewhere(redirection []byte) bool {
	var c struct {
		To []struct {
			On string `xml:"enabled,attr"`
		} `xml:"configurationRedirection"`
	}
	return xml.Unmarshal(redirection, &c) == nil && len(c.To) > 0 && strings.EqualFold(c.To[0].On, "true")
}
