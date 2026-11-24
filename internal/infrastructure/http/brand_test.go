package http

import (
	"encoding/xml"
	"io"
	nethttp "net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestFavicon_ServedAsSVGWithCaching(t *testing.T) {
	h, _ := newTestServer(t)
	rec := httptest.NewRecorder()
	h.handleFavicon(rec, httptest.NewRequest("GET", "/favicon.svg", nil))

	if rec.Code != nethttp.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/svg+xml" {
		t.Errorf("content-type = %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "max-age") {
		t.Errorf("cache-control = %q; a static asset should be cacheable", cc)
	}
	if !strings.Contains(rec.Body.String(), "<svg") {
		t.Errorf("body is not an SVG: %.80s", rec.Body.String())
	}
}

func TestFavicon_RouteIsRegisteredOnTheRealServer(t *testing.T) {
	// Start the real server (the mux is built inside Start) and fetch the logo.
	srv := newRunningServer(t)
	resp, err := nethttp.Get(srv + "/favicon.svg")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/svg+xml" || !strings.Contains(string(body), "<svg") {
		t.Errorf("status=%d type=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
}

func TestDashboard_ReferencesTheLogo(t *testing.T) {
	h, _ := newTestServer(t)
	rec := httptest.NewRecorder()
	h.handleDashboard(rec, httptest.NewRequest("GET", "/", nil))
	body := rec.Body.String()
	for _, want := range []string{`rel="icon"`, `href="/favicon.svg"`, `src="/favicon.svg"`, `alt="nora"`} {
		if !strings.Contains(body, want) {
			t.Errorf("dashboard missing %q", want)
		}
	}
}

// The logo files are shipped in the README and the dashboard, so keep them
// well-formed, self-contained and free of anything active.
func TestLogoAssets_AreWellFormedAndInert(t *testing.T) {
	files := []string{
		filepath.Join("public", "favicon.svg"),
		filepath.Join("..", "..", "..", "docs", "assets", "logo.svg"),
		filepath.Join("..", "..", "..", "docs", "assets", "logo-mark.svg"),
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}

		var root struct {
			XMLName xml.Name
			ViewBox string `xml:"viewBox,attr"`
			Title   string `xml:"title"`
		}
		if err := xml.Unmarshal(raw, &root); err != nil || root.XMLName.Local != "svg" {
			t.Errorf("%s: not well-formed SVG: %v", f, err)
			continue
		}
		if root.ViewBox == "" {
			t.Errorf("%s: no viewBox, it would not scale", f)
		}
		if root.Title != "nora" {
			t.Errorf("%s: missing accessible <title>nora</title>", f)
		}

		s := strings.ToLower(string(raw))
		for _, bad := range []string{"<script", "onload=", "onclick=", "<image", "<foreignobject", "javascript:", "<style", "@import"} {
			if strings.Contains(s, bad) {
				t.Errorf("%s contains %q", f, bad)
			}
		}
		// no external references: the only URL allowed is the SVG namespace
		for _, u := range regexp.MustCompile(`https?://[^"')\s]+`).FindAllString(string(raw), -1) {
			if u != "http://www.w3.org/2000/svg" {
				t.Errorf("%s references external resource %s", f, u)
			}
		}
		// every url(#id) must point at a defined id
		for _, m := range regexp.MustCompile(`url\(#([^)]+)\)`).FindAllStringSubmatch(string(raw), -1) {
			if !strings.Contains(string(raw), `id="`+m[1]+`"`) {
				t.Errorf("%s uses url(#%s) but no such id exists", f, m[1])
			}
		}
	}
}

func TestLogoIsReferencedByTheREADME(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`src="(docs/assets/[^"]+\.svg)"`).FindStringSubmatch(string(raw))
	if m == nil {
		t.Fatal("README does not show the logo")
	}
	if _, err := os.Stat(filepath.Join("..", "..", "..", m[1])); err != nil {
		t.Errorf("README points at %s which does not exist: %v", m[1], err)
	}
}

// The wordmark gradient is used inside a translated <g>, and userSpaceOnUse
// coordinates are interpreted in that local space. It once spanned the
// untranslated range, so the last letters never reached the end colour (the blue
// never showed). It must reach the last letter's right edge, local x = 246+.
func TestWordmarkGradientCoversTheWholeWord(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "assets", "logo.svg"))
	if err != nil {
		t.Fatal(err)
	}
	grad := regexp.MustCompile(`(?s)<linearGradient id="word"([^>]*)>`).FindStringSubmatch(string(raw))
	if grad == nil {
		t.Fatal("no wordmark gradient")
	}
	attr := func(name string) float64 {
		m := regexp.MustCompile(name + `="([0-9.]+)"`).FindStringSubmatch(grad[1])
		if m == nil {
			t.Fatalf("gradient has no %s", name)
		}
		v, _ := strconv.ParseFloat(m[1], 64)
		return v
	}
	if x1, x2 := attr("x1"), attr("x2"); x1 > 10 || x2 < 246 || x2 > 300 {
		t.Errorf("gradient runs %v..%v; it must span the word's local x-range (0..~252) so the end colour is reached", x1, x2)
	}
}
