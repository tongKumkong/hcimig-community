package source

import "testing"

func TestRulesOfUdevThatKnowADiskByItsNumber(t *testing.T) {
	for name, c := range map[string]struct {
		file string
		want bool
	}{
		"snapd's, of a modem":   {"# serial ports\nATTRS{serial}==\"1234567890ABCDEF\", ENV{ID_SERIAL_SHORT}=\"\"\nSUBSYSTEM==\"block\", KERNEL==\"loop*\", TAG+=\"snap_x\"\n", false},
		"a serial converter":    {`SUBSYSTEM=="tty", ATTRS{serial}=="A6008isP", SYMLINK+="modem"`, false},
		"Oracle ASM":            {`KERNEL=="sd?1", SUBSYSTEM=="block", PROGRAM=="/usr/lib/udev/scsi_id -g -u -d /dev/$parent", RESULT=="3600", SYMLINK+="oracleasm/disk1"`, true},
		"a disk by its serial":  {`KERNEL=="sd*", ENV{ID_SERIAL}=="36000c29f", OWNER="grid"`, true},
		"one over two lines":    {"SUBSYSTEM==\"block\", \\\n  ENV{ID_SERIAL}==\"36000c29f\", OWNER=\"grid\"", true},
		"a file for disks only": {"SUBSYSTEM!=\"block\", GOTO=\"end\"\nENV{ID_WWN}==\"0x6000\", SYMLINK+=\"data1\"\nLABEL=\"end\"", true},
		"VirtIO":                {`KERNEL=="vdb", ATTR{serial}=="data1", OWNER="mysql"`, true},
		"switched off":          {`# KERNEL=="sd*", ENV{ID_SERIAL}=="36000c29f", OWNER="grid"`, false},
		"several paths":         {`ENV{DM_UUID}=="mpath-3600*", SYMLINK+="asm1"`, true},
	} {
		if got := diskRules(c.file); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
