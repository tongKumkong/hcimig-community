package source

import (
	"time"

	"hcimig/internal/inventory"
)

// localSharePrograms: the programs beside their database in a folder that Samba offers.
// Which files are open only Samba's own tools say, and they are not started for this.
func localSharePrograms() []inventory.Attached {
	return localPrograms.take(programLook{now: time.Now, shares: localShares, open: func(func(string)) {},
		says:    func(string) (string, string) { return "", "" },
		onDisks: func(dir string) bool { return len(folderDisks(dir)) > 0 }})
}
