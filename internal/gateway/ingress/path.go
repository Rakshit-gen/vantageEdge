package ingress

import (
	"net/http"
	"net/url"
	"strings"
)

// ValidatePath rejects ambiguous separators and dot segments before either
// ServeMux or the upstream can normalize them into a different route.
func ValidatePath(r *http.Request) bool {
	escaped := r.URL.EscapedPath()
	if !strings.HasPrefix(escaped, "/") || strings.Contains(escaped, "//") {
		return false
	}
	for _, segment := range strings.Split(escaped[1:], "/") {
		decoded, err := url.PathUnescape(segment)
		if err != nil || decoded == "." || decoded == ".." || strings.ContainsAny(decoded, "/\\") {
			return false
		}
		// Valid nested escapes can be decoded a second time upstream.
		for i := 0; i+2 < len(decoded); i++ {
			if decoded[i] == '%' && hexDigit(decoded[i+1]) && hexDigit(decoded[i+2]) {
				return false
			}
		}
	}
	return true
}

func hexDigit(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F'
}
