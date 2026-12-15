package cli

import (
	"testing"
	"time"
)

func TestShareFilters(t *testing.T) {
	now := time.Date(2026, 3, 8, 8, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		args  []string
		hours int
		bad   bool
	}{
		{[]string{"list", "--date", "today", "--tz", "America/New_York"}, 23, false},
		{[]string{"count", "--date", "yesterday", "--tz", "Asia/Shanghai"}, 24, false},
		{[]string{"count", "--from", "2026-03-07", "--to", "2026-03-09"}, 48, false},
		{[]string{"list", "--last-days", "2"}, 48, false},
		{[]string{"list", "--date", "today", "--from", "2026-01-01"}, 0, true},
		{[]string{"list", "--limit", "0"}, 0, true},
		{[]string{"list", "--offset", "-1"}, 0, true},
		{[]string{"list", "--from", "2026-04-01", "--to", "2026-03-01"}, 0, true},
		{[]string{"list", "--date", "today", "--tz", "invalid"}, 0, true},
	} {
		cmd, args, err := newShareCmd().Find(tc.args)
		if err != nil {
			t.Fatal(err)
		}
		if err = cmd.ParseFlags(args); err != nil {
			t.Fatal(err)
		}
		f, err := shareFilter(cmd, now)
		if (err != nil) != tc.bad || !tc.bad && (f.Scope != "received" || f.To.Sub(f.From) != time.Duration(tc.hours)*time.Hour) {
			t.Errorf("%v: %v %v", tc.args, f, err)
		}
	}
}
