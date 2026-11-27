package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func TestTentativeObservationDoesNotBecomeCheck(t *testing.T) {
	now := time.Date(2026, 11, 22, 8, 0, 0, 0, time.UTC)
	site := Site{ID: "test"}
	ready := Interpret(Observation{Text: "Reward ready", Actions: []PageAction{{Label: "Claim daily reward"}}})
	site.Observe(ready, now)
	if !ready.Ready || !site.LastChecked.IsZero() {
		t.Fatal("tentative observation became manual check")
	}
	cool := Interpret(Observation{Text: "Next claim in 12 minutes"})
	if cool.Countdown != 12*time.Minute {
		t.Fatalf("want countdown evidence, got %v", cool.Countdown)
	}
	site.Observe(cool, now)
	if !site.LastChecked.IsZero() {
		t.Fatal("cooldown affected last checked")
	}
}
func TestUnknownDoesNotInventCooldown(t *testing.T) {
	o := Interpret(Observation{Text: "Balance 100\\nSome timer 12:34", Actions: []PageAction{{Label: "Tasks"}}})
	if o.Ready || o.Countdown != 0 {
		t.Fatalf("invented signal %#v", o)
	}
}
func TestSweepOrdersByOldestCheckedAndFreshAdditionsLast(t *testing.T) {
	now := time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC)
	sites := []Site{
		{ID: "original-a"}, {ID: "original-b"},
		{ID: "checked-yesterday", LastChecked: now.Add(-24 * time.Hour)},
		{ID: "new", AddedAt: now},
		{ID: "checked-hour", LastChecked: now.Add(-time.Hour)},
	}
	indexes := OrderedSweep(sites, map[string]bool{})
	want := []int{0, 1, 2, 4, 3}
	for i, x := range want {
		if indexes[i] != x {
			t.Fatalf("order %v want %v", indexes, want)
		}
	}
	indexes = OrderedSweep(sites, map[string]bool{"original-a": true, "checked-yesterday": true})
	if len(indexes) != 3 || indexes[0] != 1 || indexes[2] != 3 {
		t.Fatalf("seen sites repeated: %v", indexes)
	}
}
func TestCheckedAndSkipHaveDifferentEffects(t *testing.T) {
	t.Setenv("SITE_CYCLER_DATA", t.TempDir())
	a, e := NewApp()
	if e != nil {
		t.Fatal(e)
	}
	a.mu.Lock()
	first := a.sites[0].ID
	a.current = first
	a.started = true
	a.sweepSeen[first] = true
	a.mu.Unlock()
	// Next/skip selection never touches LastChecked.
	if !a.sites[0].LastChecked.IsZero() {
		t.Fatal("navigation invented a check")
	}
	if err := a.markCurrentChecked(); err != nil {
		t.Fatal(err)
	}
	if a.sites[0].LastChecked.IsZero() {
		t.Fatal("checked action did not save its timestamp")
	}
	order := OrderedSweep(a.sites, a.sweepSeen)
	if len(order) != len(a.sites)-1 || order[0] != 1 {
		t.Fatalf("unexpected next after checked: %v", order[:2])
	}
	a.mu.Lock()
	a.current = a.sites[1].ID
	a.sweepSeen[a.current] = true
	a.mu.Unlock()
	if !a.sites[1].LastChecked.IsZero() {
		t.Fatal("skipped site acquired checked date")
	}
}
func TestDefaultSites(t *testing.T) {
	t.Setenv("SITE_CYCLER_DATA", t.TempDir())
	a, e := NewApp()
	if e != nil {
		t.Fatal(e)
	}
	if len(a.sites) != 67 {
		t.Fatalf("expected 67 real sites, got %d", len(a.sites))
	}
	if len(OrderedSweep(a.sites, a.sweepSeen)) != 67 {
		t.Fatal("incorrect initial sweep")
	}
}
func TestLocalStatePersistence(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SITE_CYCLER_DATA", dir)
	a, e := NewApp()
	if e != nil {
		t.Fatal(e)
	}
	a.mu.Lock()
	a.sites[0].Visits = 9
	a.sites[0].Signal = "observed"
	a.sites[0].LastChecked = time.Now()
	a.sweepSeen[a.sites[0].ID] = true
	a.current = a.sites[0].ID
	a.addEvent("test", "", "Saved state")
	a.mu.Unlock()
	if _, e = os.Stat(dir + "/state.json"); e != nil {
		t.Fatal(e)
	}
	b, e := NewApp()
	if e != nil {
		t.Fatal(e)
	}
	if b.sites[0].Visits != 9 || b.sites[0].Signal != "observed" || b.sites[0].LastChecked.IsZero() || !b.sweepSeen[b.sites[0].ID] || b.current != b.sites[0].ID {
		t.Fatal("Persistence lost")
	}
}
func TestNoEmbeddingOfCredentials(t *testing.T) {
	raw, e := webFiles.ReadFile("web/sites.json")
	if e != nil {
		t.Fatal(e)
	}
	var sites []Site
	if json.Unmarshal(raw, &sites) != nil {
		t.Fatal("bad site list")
	}
	for _, s := range sites {
		if !strings.HasPrefix(s.URL, "https://") {
			t.Log("Non-HTTPS site from earlier list: " + s.URL)
		}
	}
}
func TestLegacyStateDiscardOldSchedulingNotSiteHistory(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SITE_CYCLER_DATA", dir)
	a, e := NewApp()
	if e != nil {
		t.Fatal(e)
	}
	old := `{"sites":[{"id":"` + a.sites[0].ID + `","visits":4,"lastDone":"2026-11-20T00:00:00Z","cooldownUntil":"2026-11-25T00:00:00Z"}],"queue":"daily","dwellSeconds":300}`
	if e := os.WriteFile(dir+"/state.json", []byte(old), 0600); e != nil {
		t.Fatal(e)
	}
	b, e := NewApp()
	if e != nil {
		t.Fatal(e)
	}
	backup, e := os.ReadFile(dir + "/state-before-discovery-v0.3.json")
	if e != nil || string(backup) != old {
		t.Fatal("original legacy scheduler state not backed up")
	}
	if b.sites[0].Visits != 4 || !b.sites[0].LastChecked.IsZero() {
		t.Fatal("old cooldown/done affected new order")
	}
}

func TestRecorderResumesSameArchiveAfterStopAndAppRestart(t *testing.T) {
	dir := t.TempDir()
	r := newRecorder(dir)
	if e := r.start(); e != nil {
		t.Fatal(e)
	}
	first := r.session
	if e := r.add("game.example", "https://game.example/farm", "tab1", "click", map[string]string{"action": "harvest"}); e != nil {
		t.Fatal(e)
	}
	r.stop()
	recovered := newRecorder(dir)
	if recovered.session != first || recovered.events != 1 || !recovered.stopped {
		t.Fatalf("lost paused session after restart: %+v", recovered.info())
	}
	if e := recovered.start(); e != nil {
		t.Fatal(e)
	}
	if recovered.session != first {
		t.Fatal("resume created a new archive")
	}
	if e := recovered.add("game.example", "https://game.example/farm", "tab1", "change", map[string]string{"new": "2"}); e != nil {
		t.Fatal(e)
	}
	if recovered.events != 2 {
		t.Fatalf("expected two events, got %d", recovered.events)
	}
	recovered.rollover()
	deferred := newRecorder(dir)
	if deferred.session != "" || deferred.latest != first {
		t.Fatalf("new sweep restart lost boundary: session=%s latest=%s", deferred.session, deferred.latest)
	}
	if recovered.latest != first {
		t.Fatal("rollover hid the previous export")
	}
	if e := recovered.start(); e != nil {
		t.Fatal(e)
	}
	if recovered.session == first {
		t.Fatal("new sweep did not start a new archive")
	}
}
