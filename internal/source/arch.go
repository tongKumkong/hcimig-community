package source

// peArch names a processor as Windows numbers it (IMAGE_FILE_MACHINE_...).
func peArch(machine uint16) string {
	switch machine {
	case 0xAA64:
		return "arm64"
	case 0x8664:
		return "amd64"
	case 0x014C:
		return "386"
	}
	return ""
}

// archOf: the processor to report for a machine whose own one is native ("":
// not known), by a program built for self. A Windows on ARM runs this program
// by emulation, and only there the two do not go together: a 32-bit program
// on a 64-bit x86 system is an ordinary thing and stays as it was.
func archOf(self, native string) string {
	if native == "arm64" {
		return native
	}
	return self
}
