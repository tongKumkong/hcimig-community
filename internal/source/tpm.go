package source

import (
	"os"
	"path/filepath"
	"strings"
)

// tpmFromSys says whether a Linux kernel shows a TPM, from its sysfs class
// directory (/sys/class/tpm): "2.0", "1.2", "none", or "" when it cannot
// say. Without the class directory the kernel may simply lack the driver,
// so that is "not known", not "none".
func tpmFromSys(class string) string {
	if fi, err := os.Stat(class); err != nil || !fi.IsDir() {
		return ""
	}
	dev := filepath.Join(class, "tpm0")
	if _, err := os.Stat(dev); err != nil {
		return "none"
	}
	if b, err := os.ReadFile(filepath.Join(dev, "tpm_version_major")); err == nil {
		switch strings.TrimSpace(string(b)) {
		case "2":
			return "2.0"
		case "1":
			return "1.2"
		}
	}
	// Older kernels have no tpm_version_major: a TPM 1.2 shows its caps
	// there; a TPM 2.0 has a resource manager device of its own.
	if _, err := os.Stat(filepath.Join(dev, "caps")); err == nil {
		return "1.2"
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(class), "tpmrm", "tpmrm0")); err == nil {
		return "2.0"
	}
	return ""
}

// tpmVersionWord is the version of TPM_DEVICE_INFO.tpmVersion (Windows'
// Tbsi_GetDeviceInfo): 1 is 1.2, 2 is 2.0.
func tpmVersionWord(v uint32) string {
	switch v {
	case 1:
		return "1.2"
	case 2:
		return "2.0"
	}
	return ""
}
