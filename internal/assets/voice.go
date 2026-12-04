package assets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Each active storage day has its own immutable byte boundary. Its sorted
// offsets can be shared by readers without retaining dictation text or handles.
type voicePosition struct {
	Date    string `json:"date"`
	FileID  string `json:"id"`
	End     int64  `json:"end"`
	Next    int    `json:"next,omitempty"`
	Scanned int64  `json:"scanned,omitempty"`
	Ready   bool   `json:"ready,omitempty"`
}

type voiceRow struct {
	at                    time.Time
	id                    string
	start, end, recordEnd int64
	oversized             bool
}

func compareVoiceRows(a, b voiceRow) int {
	if cmp := b.at.Compare(a.at); cmp != 0 {
		return cmp
	}
	return strings.Compare(b.id, a.id)
}

// Reserve 80 bytes per row slot (including padding on 64-bit targets), plus
// the retained ID bytes. All 16 cached snapshots together fit in 32 MiB of rows/IDs.
const voiceOrderSlots = 16
const voiceOrderLimit = IndexLimit / voiceOrderSlots
const voiceRowBytes = 80

type voiceOrder struct {
	fileID       string
	scan         cursor
	rows         []voiceRow
	idBytes      int
	tooLarge     bool
	warnings     []Warning
	oversizedKey voiceRow
}

func (o *voiceOrder) addRow(row voiceRow) bool {
	idBytes := o.idBytes + len(row.id)
	maxRows := (voiceOrderLimit - idBytes) / voiceRowBytes
	if maxRows < max(cap(o.rows), len(o.rows)+1) {
		o.tooLarge = true
		o.rows = nil
		return false
	}
	if len(o.rows) == cap(o.rows) {
		nextCap := min(max(16, cap(o.rows)*2), maxRows)
		rows := make([]voiceRow, len(o.rows), nextCap)
		copy(rows, o.rows)
		o.rows = rows
	}
	row.at = row.at.UTC()
	row.id = strings.Clone(row.id)
	o.rows = append(o.rows, row)
	o.idBytes = idBytes
	return true
}

type voiceRun struct {
	pos   voicePosition
	snap  snapshot
	order *voiceOrder
}

// Rebuild evicted day indexes from the byte boundary recorded in the cursor.
func (s *Service) openVoiceDay(day dayFile, pos voicePosition) (*voiceRun, *Error) {
	snap, e := s.open("voice-history", day)
	if e != nil {
		return nil, e
	}
	if pos.FileID == "" {
		pos = voicePosition{Date: day.date, FileID: snap.id, End: snap.info.Size()}
	} else if pos.FileID != snap.id || pos.End > snap.info.Size() {
		snap.file.Close()
		return nil, expired()
	}
	var order *voiceOrder
	for i, cached := range s.voiceOrders {
		if cached.fileID == pos.FileID && cached.scan.SnapshotEnd == pos.End {
			order = cached
			s.voiceOrders = slices.Delete(s.voiceOrders, i, i+1)
			break
		}
	}
	if order == nil {
		order = &voiceOrder{fileID: snap.id, scan: cursor{SnapshotEnd: pos.End, Query: map[string]string{"direction": "forward"}}}
		if len(s.voiceOrders) == voiceOrderSlots {
			s.voiceOrders = slices.Delete(s.voiceOrders, 0, 1)
		}
	}
	s.voiceOrders = append(s.voiceOrders, order)
	return &voiceRun{pos: pos, snap: snap, order: order}, nil
}

// Both Capture and daemon writers put the sort keys before the dictation text.
// A line can exceed the projection limit while its timestamp is still readable.
func oversizedVoiceKey(prefix []byte) voiceRow {
	var key voiceRow
	d := json.NewDecoder(bytes.NewReader(prefix))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return key
	}
	for d.More() {
		name, err := d.Token()
		if err != nil {
			break
		}
		switch name {
		case "started_at":
			var stamp string
			if d.Decode(&stamp) != nil {
				return key
			}
			key.at, _ = time.Parse(time.RFC3339Nano, stamp)
		case "voice_id":
			if d.Decode(&key.id) != nil {
				return key
			}
			key.id = strings.TrimSpace(key.id)
		default:
			var unused json.RawMessage
			if d.Decode(&unused) != nil {
				return key
			}
		}
		if !key.at.IsZero() && key.id != "" {
			break
		}
	}
	return key
}

// Build the offset index incrementally. An unusually large day can take
// several requests before its first item can be returned in chronological order.
func (run *voiceRun) prepare(ctx context.Context, budget *int, p *page) (bool, *Error) {
	if run.order.tooLarge {
		return false, tooLarge()
	}
	if run.pos.Ready && run.order.scan.AfterByte == run.pos.End {
		return true, nil
	}
	o := run.order
	reader := lineReader{
		ctx: ctx, f: run.snap.file, end: run.pos.End, remaining: budget,
		onOversized: func(prefix []byte) {
			key := oversizedVoiceKey(prefix)
			if cap(o.rows)*voiceRowBytes+o.idBytes+len(key.id) > voiceOrderLimit {
				o.tooLarge = true
				o.rows = nil
				return
			}
			key.id = strings.Clone(key.id)
			o.oversizedKey = key
		},
	}
	warnings := page{Response: Response{Warnings: o.warnings}}
	defer func() { o.warnings = warnings.Warnings }()
	building := o.scan.AfterByte < run.pos.End
	for o.scan.AfterByte < run.pos.End {
		row, next, err := reader.next(o.scan)
		if o.tooLarge {
			return false, tooLarge()
		}
		o.scan = next
		run.pos.Scanned = next.AfterByte
		if errors.Is(err, errBudget) {
			return false, nil
		}
		if err != nil {
			return false, readFailed()
		}
		ref := voiceRow{start: row.start, end: row.end, recordEnd: row.recordEnd, oversized: row.oversized}
		if row.oversized {
			ref.at, ref.id = o.oversizedKey.at, o.oversizedKey.id
			o.oversizedKey = voiceRow{}
			if ref.at.IsZero() {
				// Unreadable metadata leaves only the storage date on the placeholder.
				ref.at, _ = time.Parse(time.DateOnly, run.pos.Date)
			}
		} else {
			if empty(row.raw) {
				continue
			}
			obj, ok := object(row.raw)
			if !ok {
				warnings.badRecord(row.tail)
				continue
			}
			at, err := time.Parse(time.RFC3339Nano, str(obj, "started_at"))
			ref.at, ref.id = at, voiceRecordID(obj)
			if err != nil || ref.id == "" {
				warnings.badRecord(false)
				continue
			}
		}
		if !o.addRow(ref) {
			return false, tooLarge()
		}
	}
	if building {
		slices.SortStableFunc(o.rows, compareVoiceRows)
	}
	if !run.pos.Ready {
		for _, w := range warnings.Warnings {
			p.addWarning(w.Code, w.Count)
		}
		run.pos.Ready = true
	}
	return true, nil
}

func (s *Service) readVoice(ctx context.Context, r request, p *page) *Error {
	if r.resume && r.Mode != "voice_time" {
		return expired()
	}
	days, e := dates(s.sources[r.Kind], false, r.cursor)
	if e != nil {
		return e
	}
	// Only index construction and consumption share this lock. Uploads remain
	// independent and only synchronize while a file handle is captured.
	s.voiceMu.Lock()
	defer s.voiceMu.Unlock()
	c := r.cursor
	c.Mode = "voice_time"
	var runs []*voiceRun
	var handles []snapshot
	defer func() {
		for _, snap := range handles {
			snap.file.Close()
		}
	}()
	open := func(day dayFile, pos voicePosition) *Error {
		// Well-sharded history needs at most three overlapping local dates.
		// Bound legacy/mis-sharded inputs before opening more files or signing a cursor.
		if len(runs) >= 8 {
			return tooLarge()
		}
		run, err := s.openVoiceDay(day, pos)
		if err == nil {
			handles = append(handles, run.snap)
			runs = append(runs, run)
		}
		return err
	}
	for _, pos := range c.VoiceDays {
		if e := open(dayFile{pos.Date, pos.Date + ".jsonl"}, pos); e != nil {
			return e
		}
	}
	i := 0
	for i < len(days) && c.BeforeDate != "" && days[i].date >= c.BeforeDate {
		i++
	}
	save := func() {
		c.VoiceDays = nil
		for _, run := range runs {
			c.VoiceDays = append(c.VoiceDays, run.pos)
		}
		s.next(p, c)
	}
	budget := ScanLimit
	opened := 0
	for {
		if ctx.Err() != nil {
			return readFailed()
		}
		best := -1
		for j := 0; j < len(runs); {
			run := runs[j]
			ready, err := run.prepare(ctx, &budget, p)
			if err != nil {
				return err
			}
			if !ready {
				p.warn("SCAN_BUDGET_REACHED")
				save()
				return nil
			}
			if run.pos.Next < 0 || run.pos.Next > len(run.order.rows) {
				return expired()
			}
			if run.pos.Next == len(run.order.rows) {
				runs = slices.Delete(runs, j, j+1)
				continue
			}
			if best < 0 || compareVoiceRows(run.order.rows[run.pos.Next], runs[best].order.rows[runs[best].pos.Next]) < 0 {
				best = j
			}
			j++
		}
		if i < len(days) {
			// Ingest shards by the device's local date (offset within ±14h).
			// Even a previous date may contain a later instant from another device.
			date, _ := time.Parse(time.DateOnly, days[i].date)
			if best < 0 || date.Add(24*time.Hour+14*time.Hour).After(runs[best].order.rows[runs[best].pos.Next].at) {
				if opened == 8 {
					save()
					return nil
				}
				if e := open(days[i], voicePosition{}); e != nil {
					return e
				}
				c.BeforeDate = days[i].date
				i++
				opened++
				continue
			}
		}
		if best < 0 {
			return nil
		}
		run := runs[best]
		if len(p.Items) >= r.limit || len(p.Items) > 0 && *p.Items[0].StorageDate != run.pos.Date {
			save()
			return nil
		}
		added, err := run.addNext(s.profile, p, &budget)
		if err != nil {
			return err
		}
		if !added {
			save()
			return nil
		}
	}
}

func (run *voiceRun) addNext(profile string, p *page, budget *int) (bool, *Error) {
	row := run.order.rows[run.pos.Next]
	size := row.end - row.start
	id := digest(profile, "voice-history", run.pos.Date, run.pos.FileID, strconv.FormatInt(row.recordEnd, 10))
	it := oversizedItem(id, run.pos.Date, size)
	if !row.oversized {
		if size > int64(*budget) {
			p.warn("SCAN_BUDGET_REACHED")
			return false, nil
		}
		raw := make([]byte, size)
		if _, err := run.snap.file.ReadAt(raw, row.start); err != nil {
			return false, readFailed()
		}
		*budget -= len(raw)
		obj, ok := object(raw)
		if !ok {
			return false, changed()
		}
		it, ok = project("voice-history", obj, id, run.pos.Date)
		if !ok {
			p.badRecord(false)
			run.pos.Next++
			return true, nil
		}
		if it.Status == "oversized" {
			it.SourceBytes = size
		}
	}
	if !p.add(it) {
		return false, nil
	}
	run.pos.Next++
	return true, nil
}
