package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
)

func TestResolveSubfolderRejectsTraversal(t *testing.T) {
	base := t.TempDir()

	invalidCases := []string{
		"",
		".",
		"..",
		"../etc",
		"../../etc/passwd",
		"/etc",
		`..\secret`,
		"nested/dir",
		`nested\dir`,
	}

	for _, tc := range invalidCases {
		if _, err := resolveSubfolder(base, tc); err == nil {
			t.Errorf("expected resolveSubfolder(%q, %q) to fail, but it succeeded", base, tc)
		}
	}

	got, err := resolveSubfolder(base, "bikol")
	if err != nil {
		t.Fatalf("expected valid subfolder to succeed, got error: %v", err)
	}
	want := filepath.Join(base, "bikol")
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestSearchHandlerSecurityAndOutput(t *testing.T) {
	base := t.TempDir()
	dictDir := filepath.Join(base, "bikol")
	if err := os.MkdirAll(dictDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Includes '%' and HTML characters to verify format-string & HTML escaping safety.
	sampleHTML := `<table><tr><td>hello</td><td>100% &lt;good&gt; &amp; safe</td></tr></table>`
	if err := os.WriteFile(filepath.Join(dictDir, "entry.html"), []byte(sampleHTML), 0o644); err != nil {
		t.Fatal(err)
	}

	handler := newSearchHandler(base, otel.Tracer("test"), nil)

	t.Run("valid query escapes html and preserves percent", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/?f=bikol&q=hello", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("got status %d, want %d", rec.Code, http.StatusOK)
		}
		body := rec.Body.String()
		if strings.Contains(body, "%!") {
			t.Fatalf("unexpected fmt format-string artifact in body: %q", body)
		}
		if !strings.Contains(body, "100% &lt;good&gt; &amp; safe") {
			t.Fatalf("unexpected body: %q", body)
		}
	})

	t.Run("path traversal returns 400", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/?f="+url.QueryEscape("../../etc")+"&q=root", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("got status %d, want %d", rec.Code, http.StatusBadRequest)
		}
	})

	t.Run("missing folder returns 404", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/?f=nonexistent&q=hello", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Fatalf("got status %d, want %d", rec.Code, http.StatusNotFound)
		}
	})
}
