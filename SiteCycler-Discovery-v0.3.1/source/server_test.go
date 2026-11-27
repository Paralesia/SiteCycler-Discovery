package main

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDashboardRuleImportAndSessionExportEndpoints(t *testing.T) {
	t.Setenv("SITE_CYCLER_DATA", t.TempDir())
	a, e := NewApp()
	if e != nil {
		t.Fatal(e)
	}
	a.port = 19595
	handler := a.routes()
	req := httptest.NewRequest("GET", "http://127.0.0.1:19595/", nil)
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "DISCOVERY SESSION RECORDER") || !strings.Contains(res.Body.String(), "DO ONCE → NEXT") || strings.Contains(res.Body.String(), "data-queue") {
		t.Fatalf("dashboard failure: %d", res.Code)
	}
	rule := `{"schema":"sitecycler.observer-rules/v1","version":1,"rules":[{"domain":"nocid.fun","selector":"#example","mode":"watch","sourceObservation":"ev-42"}]}`
	req = httptest.NewRequest("POST", "http://127.0.0.1:19595/api/import-rules", strings.NewReader(rule))
	req.Header.Set("X-Site-Cycler-Token", a.token)
	res = httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("rules import rejected: %d: %s", res.Code, res.Body.String())
	}
	stored, e := os.ReadFile(filepath.Join(a.stateDir, "observer-rules.json"))
	if e != nil || !bytes.Contains(stored, []byte("ev-42")) {
		t.Fatal("rules were not saved")
	}
	if e = a.rec.start(); e != nil {
		t.Fatal(e)
	}
	_ = a.rec.add("nocid.fun", "https://nocid.fun/faucet", "tab-1", "navigate", map[string]string{"action": "opened"})
	req = httptest.NewRequest("GET", "http://127.0.0.1:19595/api/export-session?token="+a.token, nil)
	res = httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("export rejected: %d %s", res.Code, res.Body.String())
	}
	z, e := zip.NewReader(bytes.NewReader(res.Body.Bytes()), int64(res.Body.Len()))
	if e != nil {
		t.Fatal(e)
	}
	found := map[string]bool{}
	for _, file := range z.File {
		found[file.Name] = true
		if file.Name == "observer-rules.json" {
			r, e := file.Open()
			if e != nil {
				t.Fatal(e)
			}
			raw, _ := io.ReadAll(r)
			r.Close()
			if !bytes.Contains(raw, []byte("#example")) {
				t.Fatal("annotations missing in export")
			}
		}
	}
	if !found["manifest.json"] || !found["READ-ME-FIRST.txt"] || !found["observer-rules.json"] {
		t.Fatalf("archive incomplete: %+v", found)
	}
	req = httptest.NewRequest("GET", "http://127.0.0.1:19595/api/export-session?token=wrong", nil)
	res = httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	if res.Code != http.StatusForbidden {
		t.Fatal("unauthenticated archive export allowed")
	}
}
