package service

import (
	"testing"

	"github.com/google/uuid"
)

func TestTenantSubdomain(t *testing.T) {
	id := uuid.MustParse("12345678-0000-0000-0000-000000000000")
	for in, want := range map[string]string{
		"John.Doe@x.com": "john-doe-12345678",
		"a+tag_1@x.com":  "a-tag-1-12345678",
		"héllo@x.com":    "h-llo-12345678",
		"+@x.com":        "tenant-12345678",
	} {
		if got := tenantSubdomain(in, id); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}
