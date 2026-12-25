package shareintent

import (
	"fmt"
	"strings"
	"testing"

	"github.com/YoooClaw/cli/internal/transfercloud"
)

func TestBindShareRetry(t *testing.T) {
	dir := t.TempDir()
	r := Request{RequestID: NewID(), Owner: Owner("me", "private", "test"), Targets: transfercloud.Targets{Scope: "organization"}}
	if err := r.Bind(dir, "recording", "summary"); err != nil {
		t.Fatal(err)
	}
	if r.Bind(dir, "recording", "summary") == nil {
		t.Fatal("reused ID without retry")
	}
	r.Retry = true
	if err := r.Bind(dir, "recording", "summary"); err != nil {
		t.Fatal(err)
	}
	if r.Bind(dir, "recording", "new summary") == nil || r.Bind(dir, "text", "summary") == nil {
		t.Fatal("changed source")
	}
	for _, owner := range []string{Owner("me", "private", "prod"), Owner("me", "new-key", "test"), Owner("other", "private", "test")} {
		changed := r
		changed.Owner = owner
		if changed.Bind(dir, "recording", "summary") == nil {
			t.Fatal("account boundary")
		}
	}
	r.RequestID = "../../invalid"
	if r.Bind(dir, "recording", "summary") == nil {
		t.Fatal("invalid request")
	}
}

func TestShareAudienceDeduplication(t *testing.T) {
	r := Request{RequestID: NewID(), Targets: transfercloud.Targets{Scope: "members"}}
	for i := 0; i < 100; i++ {
		r.Targets.To = append(r.Targets.To, fmt.Sprintf("mem_%d", i))
	}
	r.Targets.To = append(r.Targets.To, "mem_0")
	if err := r.Validate(); err != nil || len(r.Targets.To) != 100 {
		t.Fatal(err)
	}
	r.Targets.To = append(r.Targets.To, "mem_"+strings.Repeat("a", 70))
	if err := r.Validate(); err != nil || len(r.Targets.To) != 101 {
		t.Fatal("Pixiu should decide the recipient limit", err)
	}
}
