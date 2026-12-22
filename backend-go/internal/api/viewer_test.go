package api

import "testing"

func TestViewerWithoutHub(t *testing.T) {
	expect(t, newClient(t).get("/api/viewer"), 200, `{"theme":null}`)
}

func TestViewerWithHubTheme(t *testing.T) {
	expect(t, newClient(t).get("/api/viewer", "X-Hub-Theme", "pastel"), 200, `{"theme":"pastel"}`)
}

func TestViewerIgnoresUnknownTheme(t *testing.T) {
	expect(t, newClient(t).get("/api/viewer", "X-Hub-Theme", "evil<script>"), 200, `{"theme":null}`)
}

func TestThemeFilesAreServed(t *testing.T) {
	c := newClient(t)
	expect(t, c.get("/theme/theme.css"), 200, "")
	expect(t, c.get("/theme/theme-init.js"), 200, "")
	expect(t, c.get("/theme/fonts/nunito-latin.woff2"), 200, "")
}

func TestAppFilesAreRevalidated(t *testing.T) {
	// Without it a browser may reuse an old index.html (without the theme) next to a new style.css after an update
	c := newClient(t)
	for _, p := range []string{"/", "/index.html", "/style.css", "/theme/theme.css"} {
		if got := c.get(p).Header().Get("Cache-Control"); got != "no-cache" {
			t.Errorf("%s: %q", p, got)
		}
	}
}

func TestApiAnswersKeepTheirOwnCaching(t *testing.T) {
	w := newClient(t).get("/api/viewer")
	expect(t, w, 200, "")
	if _, ok := w.Header()["Cache-Control"]; ok {
		t.Error(w.Header())
	}
}
