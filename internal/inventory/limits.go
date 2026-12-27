package inventory

// Limit is what somebody set on its platform for a machine, one of its disks or one of its
// network cards: so much at the most, so much kept for it, or more or less of it than others
// when several ask at once. What the platform has by default is none of these.
//
// hcimig reads them and sets none of them on the new VM. Many are leftovers that nobody
// wants back, and a limit that slows a machine without anybody's knowledge is worse than
// none. But a provider sells machines by them, and has to know which there were.
type Limit struct {
	Of   string `json:"of"`             // cpu | memory | disk | card
	Name string `json:"name,omitempty"` // the disk or the card, as the platform names it
	Max  int64  `json:"max,omitempty"`
	Min  int64  `json:"min,omitempty"`
	Unit string `json:"unit,omitempty"` // of both: MHz | % | MB | IOPS | Mbit/s
	// Shares: "high", "low" or a number of the platform's own.
	Shares string `json:"shares,omitempty"`
}

// AddLimit adds x to l where something is set in it. A platform says -1 or 0 for "no limit".
func AddLimit(l []Limit, x Limit) []Limit {
	if x.Max < 0 {
		x.Max = 0
	}
	if x.Min < 0 {
		x.Min = 0
	}
	if x.Max == 0 && x.Min == 0 && x.Shares == "" {
		return l
	}
	return append(l, x)
}
