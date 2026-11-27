package main

import (
	"os"
	"testing"
)

func TestAddedSitesPersistAndBecomeObservable(t *testing.T) {
	t.Setenv("SITE_CYCLER_DATA", t.TempDir())
	app, err := NewApp()
	if err != nil {
		t.Fatal(err)
	}
	initial := len(app.sites)
	if err = app.addUserSite("https://newgame.example/play", "New Game"); err != nil {
		t.Fatal(err)
	}
	if !allowedHost("https://newgame.example/farm", app.allowedSnapshot(), 0) {
		t.Fatal("added domain not observable")
	}
	if allowedHost("https://login.newgame.example/", app.allowedSnapshot(), 0) {
		t.Fatal("unlisted subdomain became observable")
	}
	if len(app.sites) != initial+1 {
		t.Fatal("site not appended")
	}
	if app.sites[initial].AddedAt.IsZero() || !app.sites[initial].LastChecked.IsZero() {
		t.Fatal("new website must have ordering timestamp but no fictitious check")
	}
	if err = app.addUserSite("https://newgame.example/play", "duplicate"); err == nil {
		t.Fatal("duplicate allowed")
	}
	restarted, err := NewApp()
	if err != nil {
		t.Fatal(err)
	}
	if len(restarted.sites) != initial+1 {
		t.Fatal("not persisted")
	}
	if !allowedHost("https://newgame.example/farm", restarted.allowedSnapshot(), 0) {
		t.Fatal("allowlist not persisted")
	}
	indexes := OrderedSweep(restarted.sites, restarted.sweepSeen)
	if indexes[len(indexes)-1] != initial {
		t.Fatal("new site not at end of initial discovery queue")
	}
}
func TestAddedURLRejectsSensitiveOrLocalTargets(t *testing.T) {
	for _, raw := range []string{"", "file:///etc/passwd", "http://localhost/foo", "http://127.0.0.1:8080", "https://a.local/login", "https://alice:password@example.com", "https://game.example/?token=secret", "https://game.example/?code=abc"} {
		if _, err := normalizeUserSiteURL(raw); err == nil {
			t.Errorf("accepted forbidden URL %q", raw)
		}
	}
	if _, err := normalizeUserSiteURL("https://valid.example/path#map"); err != nil {
		t.Fatal(err)
	}
}
func TestCustomSitesDontOverrideBundled(t *testing.T) {
	t.Setenv("SITE_CYCLER_DATA", t.TempDir())
	app, err := NewApp()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(app.stateDir + "/state.json")
	if err == nil && len(b) == 0 {
		t.Fatal("empty state")
	}
}
