package planlist

import (
	"encoding/csv"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Columns is the header of hcimig's own CSV: what WriteCSV writes and
// Parse reads back (system, verdict, route, why and problems are written
// for the reader and worked out again on reading).
var Columns = []string{"name", "ref", "uuid", "bios_uuid", "platform", "datacenter", "cluster", "host", "folder", "power", "os",
	"cpus", "memory_mb", "disks", "provisioned_mb", "used_mb", "guest_used_mb", "networks", "firmware", "flags",
	"system", "verdict", "route", "why",
	"wave", "group", "order", "destination", "datastore", "network_map", "window_start", "window_end", "owner", "note",
	"new_address", "new_gateway", "new_dns", "problems"}

// WriteCSV writes rows in hcimig's own columns: the assessment to read,
// and the plan columns to fill in and import again. Times are written in
// loc. Values that a spreadsheet would take as a formula are defused.
func WriteCSV(w io.Writer, rows []Row, loc *time.Location) error {
	if loc == nil {
		loc = time.UTC
	}
	cw := csv.NewWriter(w)
	if err := cw.Write(Columns); err != nil {
		return err
	}
	num := func(v int64) string {
		if v < 0 {
			return ""
		}
		return strconv.FormatInt(v, 10)
	}
	pos := func(v int64) string {
		if v <= 0 {
			return ""
		}
		return strconv.FormatInt(v, 10)
	}
	tm := func(t *time.Time) string {
		if t == nil {
			return ""
		}
		return t.In(loc).Format(time.RFC3339)
	}
	rec := make([]string, len(Columns))
	for i := range rows {
		r := &rows[i]
		var nm []string
		for k, v := range r.NetworkMap {
			nm = append(nm, k+"="+v)
		}
		sort.Strings(nm)
		vals := []string{r.Name, r.Ref, r.UUID, r.BIOSUUID, r.Platform, r.Datacenter, r.Cluster, r.Host, r.Folder, r.Power, r.OS,
			pos(int64(r.CPUs)), pos(r.MemoryMB), pos(int64(r.Disks)), num(r.ProvisionedMB), num(r.UsedMB), num(r.GuestUsedMB),
			strings.Join(r.Networks, ";"), r.Firmware, strings.Join(r.Flags, ";"),
			r.System, r.Verdict, r.Route, strings.Join(r.Why, " | "),
			r.Wave, r.Group, pos(int64(r.Order)), r.Destination, r.Datastore, strings.Join(nm, ";"), tm(r.WindowStart), tm(r.WindowEnd),
			r.Owner, r.Note, r.NewAddress, r.NewGateway, r.NewDNS, strings.Join(r.Problems, " | ")}
		for k, v := range vals {
			rec[k] = CSVSafe(v)
		}
		if err := cw.Write(rec); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}
