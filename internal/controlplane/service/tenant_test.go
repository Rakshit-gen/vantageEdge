package service

import (
	"encoding/json"
	"strings"
	"testing"
)

// A suspended tenant must not be able to reactivate itself through
// PUT /tenants/me, so a "status" in the body has to be dropped on decode.
func TestUpdateTenantRequestIgnoresStatus(t *testing.T) {
	var req UpdateTenantRequest
	if err := json.Unmarshal([]byte(`{"name":"acme","status":"active"}`), &req); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(req)
	if strings.Contains(string(out), "status") {
		t.Fatalf("status survived decoding: %s", out)
	}
	if req.Name == nil || *req.Name != "acme" {
		t.Fatalf("name not decoded: %+v", req)
	}
}
