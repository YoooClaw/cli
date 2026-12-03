package voice

import (
	"bufio"
	"encoding/json"
	"hash/maphash"
	"io"
	"os"
	"slices"
	"strings"
)

// Each day keeps a 512-byte Bloom filter. A miss avoids reading unchanged
// history. A hit always requires an exact voice_id match in the JSONL file.
type dayIDCache struct {
	info        os.FileInfo
	completeEnd int64
	bits        [64]uint64
}

func filterPositions(hash uint64) [2]uint64 {
	const bitCount = 64 * 64
	return [2]uint64{hash % bitCount, (hash >> 32) % bitCount}
}

func (d *dayIDCache) mayContain(hash uint64) bool {
	for _, bit := range filterPositions(hash) {
		if d.bits[bit/64]&(1<<(bit%64)) == 0 {
			return false
		}
	}
	return true
}

func (d *dayIDCache) add(hash uint64) {
	for _, bit := range filterPositions(hash) {
		d.bits[bit/64] |= 1 << (bit % 64)
	}
}

type historyLookup struct {
	dates map[string]string
	files map[string]os.FileInfo
}

func (s *Storage) findHistoryIDs(wanted map[string]int) (historyLookup, error) {
	found := historyLookup{dates: make(map[string]string), files: make(map[string]os.FileInfo)}
	entries, err := os.ReadDir(s.historyDir)
	if os.IsNotExist(err) {
		return found, nil
	}
	if err != nil {
		return found, err
	}
	hashes := make([]uint64, 0, len(wanted))
	for id := range wanted {
		hashes = append(hashes, maphash.String(s.hashSeed, id))
	}
	for _, entry := range entries {
		if entry.IsDir() || !dailyHistoryName.MatchString(entry.Name()) {
			continue
		}
		date := strings.TrimSuffix(entry.Name(), ".jsonl")
		info, err := entry.Info()
		if err != nil {
			return found, err
		}
		if !info.Mode().IsRegular() {
			return found, os.ErrInvalid
		}
		if err := s.scanDayIDs(date, info, wanted, hashes, found.dates); err != nil {
			return found, err
		}
		found.files[date] = info
		if len(found.dates) == len(wanted) {
			break
		}
	}
	return found, nil
}

func (s *Storage) scanDayIDs(date string, info os.FileInfo, wanted map[string]int, hashes []uint64, found map[string]string) error {
	var idx dayIDCache
	var start int64
	old := s.seenByDate[date]
	if old != nil && os.SameFile(old.info, info) && (info.Size() > old.info.Size() ||
		(info.Size() == old.info.Size() && info.ModTime().Equal(old.info.ModTime()))) {
		if !slices.ContainsFunc(hashes, old.mayContain) {
			if info.Size() == old.info.Size() {
				return nil
			}
			idx = *old
			start = idx.completeEnd
		}
	}
	f, err := os.Open(s.dayPath(date))
	if err != nil {
		return err
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(info, actual) || actual.Size() < info.Size() {
		return os.ErrInvalid
	}
	// Publish only the size actually scanned. Later appends are scanned on the next call.
	reader := bufio.NewReader(io.NewSectionReader(f, start, info.Size()-start))
	pos := start
	for {
		line, err := reader.ReadBytes('\n')
		pos += int64(len(line))
		if err == nil {
			idx.completeEnd = pos
		} else if err != io.EOF {
			return err
		}
		var item sourceHistoryItem
		if len(line) > 0 && json.Unmarshal(line, &item) == nil && validSourceHistory(&item) {
			idx.add(maphash.String(s.hashSeed, item.VoiceID))
			if wanted[item.VoiceID] > 0 {
				found[item.VoiceID] = date
			}
		}
		if err == io.EOF {
			break
		}
	}
	if pos != info.Size() {
		return io.ErrUnexpectedEOF
	}
	idx.info = info
	if old != nil || len(s.seenByDate) < 4096 {
		s.seenByDate[date] = &idx
	}
	return nil
}
