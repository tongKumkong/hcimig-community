package source

import (
	"regexp"
	"strings"
)

// shadowDevice is what Windows calls a shadow copy's device. A name that
// does not look like this is a cut-off or foreign answer, not a device to
// open.
var shadowDevice = regexp.MustCompile(`^\\\\\?\\GLOBALROOT\\Device\\HarddiskVolumeShadowCopy[0-9]+$`)

// parseShadowAnswer reads what createShadow's script printed: "ID|<id>" and
// "DEV|<device>" on lines of their own, or "ERR|<code>". The device comes
// back empty when it is not a whole shadow copy device name.
func parseShadowAnswer(out string) (id, device, code string) {
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "|")
		if !ok {
			continue
		}
		switch v = strings.TrimSpace(v); k {
		case "ID":
			id = v
		case "DEV":
			if shadowDevice.MatchString(v) {
				device = v
			}
		case "ERR":
			code = v
		}
	}
	return id, device, code
}

// clip shortens a program's output for an error sentence.
func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
