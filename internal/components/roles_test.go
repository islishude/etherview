package components

import (
	"slices"
	"strings"
	"testing"
)

func TestParseRoles(t *testing.T) {
	t.Parallel()
	got, err := ParseRoles([]string{"trace,api", "api"})
	if err != nil {
		t.Fatal(err)
	}
	want := Roles{"api", "trace"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	all, err := ParseRoles([]string{"all"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(all, Roles{"api", "sync", "enrich", "trace", "metadata", "maintenance", "verification"}) {
		t.Fatalf("all expanded to %v", all)
	}
	if _, err := ParseRoles([]string{"api", "unknown"}); err == nil {
		t.Fatal("expected unknown role error")
	}
	if _, err := ParseRoles([]string{"verify"}); err == nil ||
		!strings.Contains(err.Error(), "use the verification role") {
		t.Fatalf("removed verify role error = %v", err)
	}
}
