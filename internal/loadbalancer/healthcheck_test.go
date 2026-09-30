package loadbalancer

import (
	"testing"

	"github.com/vantageedge/backend/internal/models"
)

func TestHealthCheckURL(t *testing.T) {
	for _, tt := range []struct{ url, path, want string }{
		{"https://api.example.com", "/health", "https://api.example.com/health"},
		{"https://api.example.com/", "/health", "https://api.example.com/health"},
		{"https://api.example.com/", "health", "https://api.example.com/health"},
	} {
		if got := healthCheckURL(&models.Origin{URL: tt.url, HealthCheckPath: tt.path}); got != tt.want {
			t.Errorf("healthCheckURL(%q, %q) = %q, want %q", tt.url, tt.path, got, tt.want)
		}
	}
}
