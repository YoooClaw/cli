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

func TestShareOverviewFlags(t *testing.T) {
	now := time.Date(2026, 12, 15, 18, 0, 0, 0, time.UTC)
	cmd, _, _ := newShareCmd().Find([]string{"overview"})
	if err := cmd.ParseFlags([]string{"--date", "today", "--tz", "Asia/Shanghai", "--keyword", " 项目 ", "--limit", "3", "--offset", "6"}); err != nil {
		t.Fatal(err)
	}
	f, err := shareFilter(cmd, now)
	if err != nil || f.Scope != "" || f.Keyword != "项目" || f.Limit != 3 || f.Offset != 6 || !f.From.Equal(time.Date(2026, 12, 15, 16, 0, 0, 0, time.UTC)) || f.To.Sub(f.From) != 24*time.Hour {
		t.Fatal(f, err)
	}
	if cmd.Flags().Lookup("scope") != nil {
		t.Fatal("overview must derive scopes from account permissions")
	}
	for _, args := range [][]string{{"--count-only", "--limit", "1"}, {"--count-only", "--all"}, {"--count-only", "--offset", "5"}, {"--limit", "0"}} {
		cmd, _, _ := newShareCmd().Find([]string{"overview"})
		if err := cmd.ParseFlags(args); err != nil {
			t.Fatal(err)
		}
		if _, err := shareFilter(cmd, now); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
}

func TestShareCountCategories(t *testing.T) {
	for _, category := range []string{"file", "text", ""} {
		args := []string{"count", "--scope", "received", "--date", "today"}
		if category != "" {
			args = append(args, "--category", category)
		}
		cmd, flags, err := newShareCmd().Find(args)
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.ParseFlags(flags); err != nil {
			t.Fatal(err)
		}
		f, err := shareFilter(cmd, time.Now())
		if err != nil || f.Category != category || f.Scope != "received" {
			t.Fatal(args, f, err)
		}
	}
}
