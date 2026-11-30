package middleware

import (
	"net/http"
	"testing"
)

func TestAdministrativeMethodPolicy(t *testing.T) {
	for _, tc := range []struct {
		role       string
		read, edit bool
	}{
		{"owner", true, true}, {"admin", true, true},
		{"member", true, false}, {"viewer", true, false}, {"unknown", false, false},
	} {
		if allowsAdministrativeMethod(tc.role, http.MethodGet) != tc.read ||
			allowsAdministrativeMethod(tc.role, http.MethodPatch) != tc.edit {
			t.Errorf("unexpected access for %q", tc.role)
		}
	}
}
