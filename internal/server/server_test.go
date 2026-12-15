package server

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestServerEndpointsSmoke(t *testing.T) {
	srv := New("")
	url, err := srv.Start("127.0.0.1:0")
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer srv.Close()

	// 1. Embedded frontend index.html served cleanly
	resp, err := http.Get(url + "/")
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /, got %d", resp.StatusCode)
	}

	// 2. /api/env returns valid JSON
	envResp, err := http.Get(url + "/api/env")
	if err != nil {
		t.Fatalf("GET /api/env failed: %v", err)
	}
	defer envResp.Body.Close()
	if envResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /api/env, got %d", envResp.StatusCode)
	}
	var envBody map[string]any
	if err := json.NewDecoder(envResp.Body).Decode(&envBody); err != nil {
		t.Fatalf("decode /api/env failed: %v", err)
	}
	if _, exists := envBody["ok"]; !exists {
		t.Fatalf("expected 'ok' field in /api/env response: %+v", envBody)
	}

	// 3. /api/report returns initial idle state
	repResp, err := http.Get(url + "/api/report")
	if err != nil {
		t.Fatalf("GET /api/report failed: %v", err)
	}
	defer repResp.Body.Close()
	if repResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /api/report, got %d", repResp.StatusCode)
	}
}
