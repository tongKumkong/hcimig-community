package source

import "strings"

// isolatedNote says what this Windows does with its own hypervisor and its new
// VM will not: LsaIso is the process that keeps the secrets of signed-in
// people out of reach there (Credential Guard). "": it does not run.
func isolatedNote(running map[uint32]proc) string {
	for _, p := range running {
		if strings.EqualFold(p.name, "LsaIso") {
			return "Credential Guard runs on this Windows (LsaIso.exe). It needs nested virtualization, which hcimig does not switch on for the new VM: Windows starts there without it, and without memory integrity and hotpatching, which need the same. Where your rules ask for them, switch nested virtualization on for the new VM if its platform offers it"
		}
	}
	return ""
}
