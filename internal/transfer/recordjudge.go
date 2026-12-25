package transfer

import "strconv"

// judgeRecords has every disk that can (RecordJudge) look at its platform's
// record of writes before it is asked. o.Last is the last good copy's memo,
// also one the new VM no longer holds. words is what the pass leaves for the
// next one: a doubt about the source outlives memos, stopped passes and the
// disks themselves, so the words go by the record's own name, and those of a
// record that no disk of this pass has stay as they are.
func judgeRecords(o *SendOptions, disks []SourceDisk) (words map[string]string, doubts []RecordDoubt) {
	doubts = make([]RecordDoubt, len(disks))
	words = map[string]string{}
	for id, w := range o.Records {
		words[id] = w
	}
	if u := o.Before; u != nil {
		for id, w := range u.records {
			words[id] = w // newer: judged against the others by the pass that stopped
		}
	}
	named := map[string]int{}
	for i, d := range disks {
		j, is := d.(RecordJudge)
		if !is {
			continue
		}
		var was RecordPoint
		if l := o.Last; l != nil && len(l.Changes) == len(disks) && len(l.Sizes) == len(disks) {
			was.Token, was.Size = l.Changes[i], l.Sizes[i]
		} else if u := o.Before; l == nil && u != nil && len(u.changes) == len(disks) {
			was.Token, was.Size = u.changes[i], u.disks[i].Size
		}
		token := ""
		if ct, ok := d.(ChangeTracker); ok {
			token = ct.ChangeToken()
		}
		id := j.RecordID(token)
		if token == "" {
			id = j.RecordID(was.Token)
		} else if id != j.RecordID(was.Token) {
			was = RecordPoint{} // another disk stood in this place, or the record was started anew
		}
		if named[id]++; id != "" && named[id] > 1 {
			id += "#" + strconv.Itoa(named[id]) // disks that share a record's name: each has its own words
		}
		was.Kept = words[id]
		var kept string
		if doubts[i], kept = j.JudgeRecord(was); id != "" && kept != "" {
			words[id] = kept
		}
	}
	if len(words) == 0 {
		return nil, doubts
	}
	return words, doubts
}
