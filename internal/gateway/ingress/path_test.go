package ingress

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestValidatePath(t *testing.T) {
	for target, want := range map[string]bool{
		"/": true, "/a/": true, "/a/%E2%98%83?x=%2F": true, "/a/100%25": true,
		"/a//b": false, "/a/%2Fb": false, "/a/%5cb": false, "/a/../b": false,
		"/a/%2e%2e/b": false, "/a/%252Fb": false,
	} {
		r := httptest.NewRequest(http.MethodGet, target, nil)
		if got := ValidatePath(r); got != want {
			t.Errorf("ValidatePath(%q) = %v, want %v", target, got, want)
		}
	}
}
