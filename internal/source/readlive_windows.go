package source

import (
	"errors"
	"fmt"
	"strings"
)

// readRunning takes the volumes of a copy that was ordered without shadow copies
// (Options.ReadLive) and says which of them it reads while Windows runs: by
// Windows' names for them, and as the record names them. The others get their
// shadow copy as in every copy. What the copy leaves out of a volume that it
// reads so is noted with the disk here, and openLocal only has it read.
func readRunning(o *Options, s *Session, byNum map[int]*winDisk, vols []volume, multi []multiVolume) (running map[string]bool, names []string) {
	if clusterNode() {
		// What another node writes to a disk they share is in no record of
		// this one, and only a check block can find it.
		o.logf("%s", liveCopyLine(nil, []string{"this Windows is a node of a failover cluster"}))
		return nil, nil
	}
	running = map[string]bool{}
	var kept []string
	values := pageFileValues()
	for _, v := range vols {
		d := byNum[v.disk]
		if d == nil || v.fs != "NTFS" && v.fs != "ReFS" {
			continue // not read here, or without a shadow copy in every copy
		}
		label := volumeLabel(v.name)
		name := label
		if !volumeHasPath(v.name, label) {
			name = "a volume without a drive letter (" + quietVolume(v.fs, v.length) + ")"
		}
		raw, ok := d.raw.(*handlePool)
		if !ok {
			kept = append(kept, name+" (it is read as a plain disk)")
			continue
		}
		var pool *handlePool
		var vf *volumeFree
		_, table := parsePartTable(handleReader{raw}, d.info.SectorSize)
		why := needsShadow(v.fs, d.tracker != nil && d.change != "", table == nil, func() (err error) {
			if pool, err = newHandlePool(strings.TrimRight(v.name, `\`), 1); err != nil {
				return fmt.Errorf("the running volume cannot be opened: %v", err)
			}
			s.onClose(func() error { pool.close(); return nil })
			if vf, err = freeBy(pool.hs[0], v, d.info.SectorSize); err != nil {
				return fmt.Errorf("the running volume does not say what is free on it: %v", err)
			}
			if laySealed(o, s, d, v, label, "this copy was ordered without them") != nil {
				return errors.New("it may lie encrypted on the disk, and the running volume does not give it decrypted")
			}
			return nil
		})
		if why != "" {
			kept = append(kept, name+" ("+why+")")
			continue
		}
		running[v.name], names = true, append(names, name)
		o.logf("%s", liveFreeLine(label, v.length, vf, nil, false))
		src := shadowRecords{pool: pool, cs: vf.ClusterSize}
		if d.canCopy {
			d.offload = append(d.offload, ntfsVol{what: label, start: v.start, length: v.length, src: src, cs: vf.ClusterSize, clusters: vf.Clusters})
		}
		files, lines := (&runningFiles{src: src, cs: vf.ClusterSize}).notRead(label, values, v.start, v.length, vf.Clusters)
		for _, l := range lines {
			o.logf("%s", l)
		}
		_, own := withFiles(nil, files)
		d.liveFree = append(append(d.liveFree, vf.Free...), own...)
		d.files = append(d.files, own...)
	}
	for _, m := range multi {
		if m.fs == "NTFS" || m.fs == "ReFS" {
			kept = append(kept, volumeLabel(m.name)+" (it is made of several pieces of disk)")
		}
	}
	if len(names)+len(kept) > 0 {
		o.logf("%s", liveCopyLine(names, kept))
	}
	return running, names
}
