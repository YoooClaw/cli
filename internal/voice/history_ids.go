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

const (
	maxHistoryDays      = 4096
	historyFilterBudget = 32 << 20
	maxDayFilterBytes   = 128 << 10
	historyFilterProbes = 6
)

// The filter only rules out absent IDs. Positive candidates are checked against the JSONL.
type dayIDCache struct {
	info        os.FileInfo
	completeEnd int64
	bits        []uint64
}

// Grow in powers of two so an append normally only needs to scan the new tail.
// Allow roughly one filter byte per 16 source bytes, bounded by this day's share.
func dayFilterWords(fileBytes int64, maxWords int) int {
	words := 64
	for words*2 <= maxWords && int64(words)*8*16 < fileBytes {
		words *= 2
	}
	return words
}

func (d *dayIDCache) mayContain(hash uint64) bool {
	mask := uint64(len(d.bits)*64 - 1)
	step := (hash >> 32) | 1
	for range historyFilterProbes {
		bit := hash & mask
		if d.bits[bit/64]&(1<<(bit%64)) == 0 {
			return false
		}
		hash += step
	}
	return true
}

func (d *dayIDCache) add(hash uint64) {
	mask := uint64(len(d.bits)*64 - 1)
	step := (hash >> 32) | 1
	for range historyFilterProbes {
		bit := hash & mask
		d.bits[bit/64] |= 1 << (bit % 64)
		hash += step
	}
}

type historyLookup struct {
	dates       map[string]string
	files       map[string]os.FileInfo
	unavailable map[string]bool
}

func (s *Storage) findHistoryIDs(wanted map[string]int) (historyLookup, error) {
	found := historyLookup{
		dates:       make(map[string]string),
		files:       make(map[string]os.FileInfo),
		unavailable: make(map[string]bool),
	}
	entries, err := os.ReadDir(s.historyDir)
	if os.IsNotExist(err) {
		clear(s.seenByDate)
		return found, nil
	}
	if err != nil {
		return found, err
	}
	hashes := make([]uint64, 0, len(wanted))
	for id := range wanted {
		hashes = append(hashes, maphash.String(s.hashSeed, id))
	}

	previous := s.seenByDate
	s.seenByDate = make(map[string]*dayIDCache)
	cacheDays := min(max(len(entries), 1), maxHistoryDays)
	maxWords := min(maxDayFilterBytes, historyFilterBudget/cacheDays) / 8
	// Keep the newest days when a profile exceeds the cache's date limit.
	for _, entry := range slices.Backward(entries) {
		if !dailyHistoryName.MatchString(entry.Name()) {
			continue
		}
		date := strings.TrimSuffix(entry.Name(), ".jsonl")
		cache := previous[date]
		if len(found.dates) < len(wanted) {
			info, err := entry.Info()
			if err != nil || !info.Mode().IsRegular() {
				found.unavailable[date] = true
				continue
			}
			var matches map[string]struct{}
			cache, matches, err = s.scanDayIDs(date, info, wanted, hashes, cache, dayFilterWords(info.Size(), maxWords))
			if err != nil {
				found.unavailable[date] = true
				continue
			}
			for id := range matches {
				if _, exists := found.dates[id]; !exists {
					found.dates[id] = date
				}
			}
			found.files[date] = info
		}
		if cache != nil && len(cache.bits) <= maxWords && len(s.seenByDate) < maxHistoryDays {
			s.seenByDate[date] = cache
		}
	}
	return found, nil
}

func (s *Storage) scanDayIDs(date string, info os.FileInfo, wanted map[string]int, hashes []uint64, old *dayIDCache, words int) (*dayIDCache, map[string]struct{}, error) {
	var idx dayIDCache
	var start int64
	if old != nil && len(old.bits) == words && os.SameFile(old.info, info) && (info.Size() > old.info.Size() ||
		(info.Size() == old.info.Size() && info.ModTime().Equal(old.info.ModTime()))) {
		if !slices.ContainsFunc(hashes, old.mayContain) {
			if info.Size() == old.info.Size() {
				return old, nil, nil
			}
			idx = *old
			start = idx.completeEnd
		}
	}
	f, err := s.openHistory(s.dayPath(date))
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !os.SameFile(info, actual) || actual.Size() < info.Size() {
		return nil, nil, os.ErrInvalid
	}
	if idx.bits == nil {
		idx.bits = make([]uint64, words)
	}
	// Publish matches and the scanned boundary only after the entire snapshot was read.
	var matches map[string]struct{}
	reader := bufio.NewReader(io.NewSectionReader(f, start, info.Size()-start))
	pos := start
	for {
		line, err := reader.ReadBytes('\n')
		pos += int64(len(line))
		if err == nil {
			idx.completeEnd = pos
		} else if err != io.EOF {
			return nil, nil, err
		}
		var item sourceHistoryItem
		if len(line) > 0 && json.Unmarshal(line, &item) == nil && validSourceHistory(&item) {
			idx.add(maphash.String(s.hashSeed, item.VoiceID))
			if wanted[item.VoiceID] > 0 {
				if matches == nil {
					matches = make(map[string]struct{})
				}
				matches[item.VoiceID] = struct{}{}
			}
		}
		if err == io.EOF {
			break
		}
	}
	if pos != info.Size() {
		return nil, nil, io.ErrUnexpectedEOF
	}
	idx.info = info
	return &idx, matches, nil
}
