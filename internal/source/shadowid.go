package source

import (
	"regexp"
	"strings"

	"hcimig/internal/proto"
)

// shadowID is the shape of a shadow copy's id as Windows gives it: a GUID
// in braces, and nothing else.
var shadowID = regexp.MustCompile(`^\{[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}\}$`)

// staleShadowIDs reads the record of shadow copies an earlier run made
// (shadows.txt): only ids of the shape Windows gives are kept; anything
// else is said and dropped, and never reaches a command.
func staleShadowIDs(record string, logf func(string, ...interface{})) []string {
	var out []string
	for _, w := range strings.Fields(record) {
		if !shadowID.MatchString(w) {
			logf("the record of shadow copies left by an earlier run holds a line that is not a shadow copy's id; it is ignored")
			continue
		}
		out = append(out, w)
	}
	return out
}

// shadowMakeScript makes a shadow copy of one volume and answers with its id and
// its device, one short field per line. In one long line PowerShell 2.0 cut the device
// name to "...HarddiskVolumeS" (the lab), and the volume was read live.
func shadowMakeScript(vol string) string {
	return proto.PSSay + `$ErrorActionPreference='Stop'
$r=([WMICLASS]'Win32_ShadowCopy').Create('` + vol + `','ClientAccessible')
if($r.ReturnValue -ne 0){ Say ('ERR|' + $r.ReturnValue); exit 3 }
$s=Get-WmiObject Win32_ShadowCopy | Where-Object { $_.ID -eq $r.ShadowID }
Say ('ID|' + $r.ShadowID)
Say ('DEV|' + $s.DeviceObject)`
}

// shadowDeleteScript is the PowerShell that deletes shadow copy id; false
// when id is not of the shape Windows gives (nothing is run then).
func shadowDeleteScript(id string) (string, bool) {
	if !shadowID.MatchString(id) {
		return "", false
	}
	return `$ErrorActionPreference='Stop'; Get-WmiObject Win32_ShadowCopy | Where-Object { $_.ID -eq ` + proto.PSQuote(id) + ` } | ForEach-Object { $_.Delete() }`, true
}
