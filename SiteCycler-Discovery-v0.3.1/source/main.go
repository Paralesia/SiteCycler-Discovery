package main

import (
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed web/*
var webFiles embed.FS

type Event struct {
	At      time.Time `json:"at"`
	Type    string    `json:"type"`
	Site    string    `json:"site,omitempty"`
	Message string    `json:"message"`
}
type Saved struct {
	Sites  []Site  `json:"sites"`
	Events []Event `json:"events"`
	// Legacy queue/dwell fields in old state.json are ignored on purpose.
	SweepSeen    []string  `json:"sweepSeen,omitempty"`
	Current      string    `json:"current,omitempty"`
	SweepStarted time.Time `json:"sweepStarted,omitempty"`
}
type App struct {
	mu             sync.Mutex
	browser        Browser
	sites          []Site
	events         []Event
	current        string
	started        bool
	busy           bool
	sweepSeen      map[string]bool
	sweepStarted   time.Time
	errorMsg       string
	stateDir       string
	rec            *LiveRecorder
	allowed        map[string]bool
	allowMu        sync.RWMutex
	rules          RuleSet
	watchMu        sync.Mutex
	pollMu         sync.Mutex
	watches        map[string]chan struct{}
	lastBrowserURL map[string]string
	port           int
	token          string
	exiting        atomic.Bool
	exitOnce       sync.Once
}

func dataPath() string {
	if override := os.Getenv("SITE_CYCLER_DATA"); override != "" {
		return override
	}
	dir, _ := os.UserConfigDir()
	if os.Getenv("LOCALAPPDATA") != "" {
		dir = os.Getenv("LOCALAPPDATA")
	}
	if dir == "" {
		dir = "."
	}
	return filepath.Join(dir, "SiteCyclerDemo")
}
func NewApp() (a *App, e error) {
	dir := dataPath()
	if e = os.MkdirAll(dir, 0700); e != nil {
		return nil, e
	}
	raw, e := webFiles.ReadFile("web/sites.json")
	if e != nil {
		return nil, e
	}
	var sites []Site
	if e = json.Unmarshal(raw, &sites); e != nil {
		return nil, e
	}
	a = &App{sites: sites, sweepSeen: map[string]bool{}, stateDir: dir}
	savedRaw, er := os.ReadFile(filepath.Join(dir, "state.json"))
	upgradingLegacy := er == nil && strings.Contains(string(savedRaw), `"queue"`)
	// Keep one local, untouched copy of the old scheduler state before the
	// first v0.3 save drops obsolete daily/cooldown fields.
	if upgradingLegacy {
		backup := filepath.Join(dir, "state-before-discovery-v0.3.json")
		if _, statErr := os.Stat(backup); os.IsNotExist(statErr) {
			_ = os.WriteFile(backup, savedRaw, 0600)
		}
	}
	if er == nil {
		var saved Saved
		if json.Unmarshal(savedRaw, &saved) == nil {
			index := map[string]Site{}
			for _, s := range saved.Sites {
				index[s.ID] = s
			}
			for i := range a.sites {
				if old, ok := index[a.sites[i].ID]; ok {
					a.sites[i].Visits = old.Visits
					a.sites[i].LastVisit = old.LastVisit
					a.sites[i].LastChecked = old.LastChecked
					a.sites[i].AddedAt = old.AddedAt
					a.sites[i].LastObserved = old.LastObserved
					a.sites[i].Ready = old.Ready
					a.sites[i].ReadyLabel = old.ReadyLabel
					a.sites[i].Signal = old.Signal
					a.sites[i].Confidence = old.Confidence
					a.sites[i].Evidence = old.Evidence
				}
			}
			// Site additions are genuine persistent allowlist entries, not just
			// cached visit state. Validate them before reinstating any host.
			knownIDs := map[string]bool{}
			for _, site := range a.sites {
				knownIDs[site.ID] = true
			}
			for _, extra := range saved.Sites {
				if !strings.HasPrefix(extra.ID, "custom-") || knownIDs[extra.ID] {
					continue
				}
				canonical, err := normalizeUserSiteURL(extra.URL)
				if err != nil {
					continue
				}
				if len(a.sites) >= 500 {
					break
				}
				extra.URL = canonical
				if extra.Name == "" {
					extra.Name = hostFrom(extra.URL)
				}
				// Pre-v0.3 additions lacked an addition timestamp. Treat
				// them as newer than the original seeded sites, not as
				// ancient unseen records that jump to the front.
				if extra.AddedAt.IsZero() {
					extra.AddedAt = time.Now()
				}
				a.sites = append(a.sites, extra)
				knownIDs[extra.ID] = true
			}

			a.events = saved.Events
			if len(a.events) > 80 {
				a.events = a.events[len(a.events)-80:]
			}
			a.current = saved.Current
			a.sweepStarted = saved.SweepStarted
			known := map[string]bool{}
			for _, site := range a.sites {
				known[site.ID] = true
			}
			for _, id := range saved.SweepSeen {
				if known[id] {
					a.sweepSeen[id] = true
				}
			}
		}
	}
	a.initObservations()
	// This release starts a clean discovery archive on first upgrade, rather
	// than appending discovery evidence to an old recovery-mode recording.
	if upgradingLegacy {
		a.rec.rollover()
	}
	secret := make([]byte, 24)
	rand.Read(secret)
	a.token = hex.EncodeToString(secret)
	return a, nil
}
func (a *App) persist() {
	// Caller holds the mutex. Local state excludes cookies and page HTML.
	sites := make([]Site, 0, len(a.sites))
	sites = append(sites, a.sites...)
	seen := make([]string, 0, len(a.sweepSeen))
	for _, s := range sites {
		if a.sweepSeen[s.ID] {
			seen = append(seen, s.ID)
		}
	}
	content, _ := json.MarshalIndent(Saved{Sites: sites, Events: a.events, SweepSeen: seen, SweepStarted: a.sweepStarted, Current: a.current}, "", "  ")
	path := filepath.Join(a.stateDir, "state.json")
	temp := path + ".tmp"
	if e := os.WriteFile(temp, content, 0600); e == nil {
		os.Rename(temp, path)
	}
}
func (a *App) addEvent(typ, site, msg string) {
	a.events = append(a.events, Event{At: time.Now(), Type: typ, Site: site, Message: msg})
	if len(a.events) > 80 {
		a.events = a.events[len(a.events)-80:]
	}
	a.persist()
}
func (a *App) currentSite() int {
	for i := range a.sites {
		if a.sites[i].ID == a.current {
			return i
		}
	}
	return -1
}
func (a *App) state() any {
	a.mu.Lock()
	defer a.mu.Unlock()
	type Candidate struct {
		ID          string    `json:"id"`
		Name        string    `json:"name"`
		URL         string    `json:"url"`
		LastChecked time.Time `json:"lastChecked,omitempty"`
		AddedAt     time.Time `json:"addedAt,omitempty"`
		OrderReason string    `json:"orderReason"`
		Seen        bool      `json:"seen"`
	}
	indices := OrderedSweep(a.sites, a.sweepSeen)
	candidates := make([]Candidate, 0, len(a.sites))
	for _, i := range indices {
		site := a.sites[i]
		reason := "Never checked — original list"
		if !site.LastChecked.IsZero() {
			reason = "Last checked " + site.LastChecked.Local().Format("02 Jan, 15:04")
		}
		if site.LastChecked.IsZero() && !site.AddedAt.IsZero() {
			reason = "Newly added · awaiting first check"
		}
		candidates = append(candidates, Candidate{ID: site.ID, Name: site.Name, URL: site.URL, LastChecked: site.LastChecked, AddedAt: site.AddedAt, OrderReason: reason})
	}
	// Show the remainder of the current sweep, followed by already-visited
	// entries for transparency, without making them eligible again.
	for _, site := range a.sites {
		if !a.sweepSeen[site.ID] {
			continue
		}
		candidates = append(candidates, Candidate{ID: site.ID, Name: site.Name, URL: site.URL, LastChecked: site.LastChecked, AddedAt: site.AddedAt, OrderReason: "Visited in this sweep", Seen: true})
	}
	curr := (*Site)(nil)
	if i := a.currentSite(); i >= 0 {
		c := a.sites[i]
		curr = &c
	}
	events := append([]Event{}, a.events...)
	if len(events) > 12 {
		events = events[len(events)-12:]
	}
	total := len(a.sites)
	done := len(a.sweepSeen)
	if done > total {
		done = total
	}
	return map[string]any{"started": a.started, "busy": a.busy, "current": curr, "candidates": candidates, "events": events, "error": a.errorMsg, "totalSites": total, "sweepCount": done, "remaining": total - done, "sweepComplete": done >= total && total > 0, "browser": a.browser.Path != "", "instance": fmt.Sprintf("%x", sha256.Sum256([]byte(a.token)))[:16], "learning": "Discovery recording; no prioritization or automated gameplay inference", "dataLocation": a.stateDir, "recorder": a.rec.info(), "ruleCount": len(a.rules.Rules)}
}
func (a *App) selectNext() error {
	a.mu.Lock()
	if a.busy {
		a.mu.Unlock()
		return errors.New("Navigation already running")
	}
	indices := OrderedSweep(a.sites, a.sweepSeen)
	if len(indices) == 0 {
		a.started = false
		a.current = ""
		a.errorMsg = ""
		a.addEvent("sweep-complete", "", "All websites visited once. Recording finalized; export before New sweep.")
		a.mu.Unlock()
		a.rec.stop()
		return nil
	}
	idx := indices[0]
	a.busy = true
	a.errorMsg = ""
	a.started = true
	a.current = a.sites[idx].ID
	site := a.sites[idx]
	if a.sweepStarted.IsZero() {
		a.sweepStarted = time.Now()
	}
	a.addEvent("navigate-request", site.Name, "Discovery sweep: oldest checked remaining site")
	a.mu.Unlock()
	go a.performNavigate(site.URL, site.ID)
	return nil
}
func (a *App) performNavigate(raw, id string) {
	profile := filepath.Join(a.stateDir, "chrome-profile")
	err := a.browser.Start(profile)
	if err == nil {
		a.prepareManagedTab()
		err = a.browser.Navigate(raw)
	}
	a.mu.Lock()
	a.busy = false
	if err != nil {
		a.errorMsg = err.Error()
		a.started = false
		a.current = ""
		a.addEvent("error", id, err.Error())
	} else if idx := a.currentSite(); idx >= 0 && a.sites[idx].ID == id {
		a.sites[idx].Visits++
		a.sites[idx].LastVisit = time.Now()
		a.sweepSeen[id] = true
		a.addEvent("navigate", a.sites[idx].Name, "Browser navigation accepted; not evidence of completing the activity")
	}
	a.mu.Unlock()
	if err == nil {
		time.Sleep(2500 * time.Millisecond)
		a.doCapture(id)
		// SPAs often render after the initial page load. Resample quietly.
		go func() {
			for _, delay := range []time.Duration{6 * time.Second, 11 * time.Second} {
				time.Sleep(delay)
				a.mu.Lock()
				same := a.current == id && a.started
				a.mu.Unlock()
				if !same {
					return
				}
				a.doCapture(id)
			}
		}()
	}
}

// Resume the page after an app restart or a recording pause. If the managed
// browser is already alive, don't destroy the user's current subpage.
func (a *App) resumeCurrent(raw, id string) {
	err := a.browser.Start(filepath.Join(a.stateDir, "chrome-profile"))
	if err == nil {
		// A freshly spawned browser starts at about:blank, while a resumed
		// browser may already be on a deep subpage. Only navigate when no
		// allowed website is open, preserving user exploration if possible.
		targets, targetErr := a.browser.ObserveTargets()
		openAllowed := false
		if targetErr == nil {
			for _, target := range targets {
				if target.Type == "page" && allowedHost(target.URL, a.allowedSnapshot(), a.port) &&
					!strings.HasPrefix(target.URL, "http://127.0.0.1:") {
					openAllowed = true
					break
				}
			}
		}
		if !openAllowed {
			a.prepareManagedTab()
			err = a.browser.Navigate(raw)
		}
	}
	a.mu.Lock()
	a.busy = false
	if err != nil {
		a.started = false
		a.errorMsg = err.Error()
		a.addEvent("error", id, "Could not resume browser: "+err.Error())
	} else {
		a.errorMsg = ""
	}
	a.mu.Unlock()
	if err == nil {
		a.pollObservations(true)
	}
}

func (a *App) doCapture(id string) {
	obs, e := a.browser.Capture()
	if e != nil {
		a.mu.Lock()
		a.errorMsg = "Observation: " + e.Error()
		a.addEvent("error", id, a.errorMsg)
		a.mu.Unlock()
		return
	}
	i := Interpret(obs)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.current != id {
		return
	} // Ignore stale capture following navigation.
	index := a.currentSite()
	if index < 0 {
		return
	}
	previous := a.sites[index].Signal
	a.sites[index].Observe(i, time.Now())
	a.errorMsg = ""
	if previous != i.Signal {
		a.addEvent("observe", a.sites[index].Name, i.Signal+" [url="+obs.URL+", actions="+strconv.Itoa(len(obs.Actions))+"]")
	} else {
		a.persist()
	}
}

// normalizeUserSiteURL validates user-added allowlist entries. Do not allow
// private/local addresses, browser schemes or embedded credentials. Existing
// built-in entries retain their original navigation URLs.
func normalizeUserSiteURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("Enter a website URL")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "", errors.New("Use a full http(s) website address")
	}
	if u.User != nil {
		return "", errors.New("Do not add URLs containing login credentials")
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || !strings.Contains(host, ".") || net.ParseIP(host) != nil {
		return "", errors.New("Only public website hostnames can be added")
	}
	if strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".internal") || strings.HasSuffix(host, ".test") || strings.HasSuffix(host, ".invalid") {
		return "", errors.New("Local and internal hostnames cannot be added")
	}
	if len(raw) > 2048 || len(host) > 253 {
		return "", errors.New("Website address too long")
	}
	u.Fragment = strings.TrimSpace(u.Fragment)
	// Do not silently store login, invite or authentication parameters.
	for k := range u.Query() {
		key := strings.ToLower(k)
		if key == "token" || key == "access_token" || key == "refresh_token" || key == "code" || key == "secret" || key == "auth" || key == "session" || key == "key" || key == "signature" {
			return "", errors.New("Remove login tokens and secret query parameters from the URL first")
		}
	}
	if u.Path == "" {
		u.Path = "/"
	}
	return u.String(), nil
}
func (a *App) allowedSnapshot() map[string]bool {
	a.allowMu.RLock()
	defer a.allowMu.RUnlock()
	return a.allowed
}
func (a *App) addUserSite(rawURL, name string) error {
	normalized, err := normalizeUserSiteURL(rawURL)
	if err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if len(name) > 120 {
		return errors.New("Website name too long")
	}
	if name == "" {
		name = hostFrom(normalized)
	}

	sum := sha256.Sum256([]byte(normalized))
	id := fmt.Sprintf("custom-%x", sum[:12])
	// Polling may read the previous map while this call installs the new one.
	// Updating an immutable clone keeps all existing readers race-free.
	a.pollMu.Lock()
	a.mu.Lock()
	if len(a.sites) >= 501 {
		a.mu.Unlock()
		a.pollMu.Unlock()
		return errors.New("Too many website entries")
	}
	for _, site := range a.sites {
		if site.ID == id || site.URL == normalized {
			a.mu.Unlock()
			a.pollMu.Unlock()
			return errors.New("That exact website address is already listed")
		}
	}
	a.sites = append(a.sites, Site{ID: id, URL: normalized, Name: name, AddedAt: time.Now()})
	a.allowMu.Lock()
	updated := make(map[string]bool, len(a.allowed)+1)
	for k, v := range a.allowed {
		updated[k] = v
	}
	updated[hostFrom(normalized)] = true
	a.allowed = updated
	a.allowMu.Unlock()
	a.addEvent("site-added", name, "Added to discovery list (newest until first check) and observer allowlist")
	a.mu.Unlock()
	a.resetWatchers()
	a.pollMu.Unlock()
	return nil
}

// Only an explicit user action changes LastChecked. DOM observations,
// navigating, and skipping must never change it.
func (a *App) markCurrentChecked() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.busy {
		return errors.New("Navigation already running")
	}
	idx := a.currentSite()
	if idx < 0 || !a.started || !a.sweepSeen[a.sites[idx].ID] {
		return errors.New("No successfully opened site to mark checked")
	}
	a.sites[idx].LastChecked = time.Now()
	a.addEvent("manual-checked", a.sites[idx].Name, "User finished checking this website; not proof of any gameplay task or claim")
	return nil
}

func (a *App) action(act string, params map[string]json.RawMessage) error {
	if a.exiting.Load() && act != "quit" {
		return errors.New("Site Cycler is closing")
	}
	switch act {
	case "add_site":
		var rawURL, name string
		if err := json.Unmarshal(params["url"], &rawURL); err != nil {
			return errors.New("Enter a website URL")
		}
		if x := params["name"]; len(x) > 0 {
			if e := json.Unmarshal(x, &name); e != nil {
				return errors.New("Invalid website name")
			}
		}
		return a.addUserSite(rawURL, name)
	case "new_sweep":
		a.pollObservations(true)
		a.mu.Lock()
		if a.busy {
			a.mu.Unlock()
			return errors.New("Navigation already running")
		}
		a.sweepSeen = map[string]bool{}
		a.sweepStarted = time.Now()
		a.current = ""
		a.started = false
		a.errorMsg = ""
		a.addEvent("sweep-new", "", "Reset once-per-site progress, retained check history; new recording begins on Start")
		a.mu.Unlock()
		a.rec.rollover()
		a.resetWatchers()
		return nil
	case "start":
		if e := a.rec.start(); e != nil {
			return e
		}
		a.mu.Lock()
		idx := a.currentSite()
		// Continue exploring a previously opened website after Pause or
		// application restart instead of accidentally advancing the sweep.
		canResume := idx >= 0 && a.sweepSeen[a.current] && len(a.sweepSeen) < len(a.sites)
		if canResume {
			if a.busy {
				a.mu.Unlock()
				return errors.New("Navigation already running")
			}
			a.started = true
			a.busy = true
			site := a.sites[idx]
			a.addEvent("resume", site.Name, "Resuming current website without changing checked order")
			a.mu.Unlock()
			go a.resumeCurrent(site.URL, site.ID)
			return nil
		}
		a.mu.Unlock()
		return a.selectNext()
	case "next", "skip":
		a.pollObservations(true)
		if e := a.rec.start(); e != nil {
			return e
		}
		a.mu.Lock()
		if a.busy {
			a.mu.Unlock()
			return errors.New("Navigation already running")
		}
		if idx := a.currentSite(); idx >= 0 && a.started {
			// A skip does not mean any activity was completed or even checked.
			a.addEvent("skip", a.sites[idx].Name, "Moved on without marking the site checked")
		}
		a.mu.Unlock()
		return a.selectNext()
	case "checked":
		a.pollObservations(true)
		if e := a.rec.start(); e != nil {
			return e
		}
		if e := a.markCurrentChecked(); e != nil {
			return e
		}
		return a.selectNext()
	case "capture":
		a.mu.Lock()
		id := a.current
		a.mu.Unlock()
		if id == "" {
			return errors.New("No current site")
		}
		go a.doCapture(id)
		go a.pollObservations(true)
		return nil
	case "quit":
		// Exit must answer promptly even if an observation or browser socket
		// is stalled. The shutdown worker has its own bounded time limit.
		a.exitOnce.Do(func() {
			a.exiting.Store(true)
			go a.shutdown()
		})
		return nil
	case "stop":
		a.pollObservations(true)
		a.rec.stop()
		a.resetWatchers()
		a.mu.Lock()
		a.started = false
		a.addEvent("session", "", "Stopped discovery recording; browser stays open. Sweep position saved")
		a.mu.Unlock()
		return nil
	default:
		return errors.New("Unsupported action")
	}
}

// The dashboard receives confirmation before server shutdown begins.
func (a *App) shutdown() {
	time.Sleep(850 * time.Millisecond)
	watchdog := time.AfterFunc(8*time.Second, func() {
		log.Print("shutdown deadline reached; terminating process")
		os.Exit(0)
	})
	defer watchdog.Stop()
	done := make(chan struct{})
	go func() { defer close(done); a.pollObservations(true) }()
	select {
	case <-done:
	case <-time.After(1900 * time.Millisecond):
		log.Print("final capture timed out; retaining previously saved evidence")
	}
	a.rec.stop()
	a.resetWatchers()
	a.mu.Lock()
	a.started = false
	a.addEvent("session", "", "Application exited by user")
	a.mu.Unlock()
	a.browser.Stop()
	closeDashboardWindows()
	os.Exit(0)
}

// Stable address means dashboards left open after a restart can reconnect.
func listenDashboard(dataDir string) (net.Listener, error) {
	const minPort, portSpan = 42300, 16000
	h := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(dataDir))))
	port := minPort + (int(h[0])*256+int(h[1]))%portSpan
	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err == nil {
		return listener, nil
	}
	log.Printf("preferred dashboard port %d unavailable (%v); using temporary port", port, err)
	return net.Listen("tcp", "127.0.0.1:0")
}

func startDiagnostics(dir string) {
	f, err := os.OpenFile(filepath.Join(dir, "app-diagnostics.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return
	}
	log.SetOutput(io.MultiWriter(os.Stderr, f))
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	log.Print("--- Site Cycler Discovery v0.3.1 starting ---")
}

func runObserverSafely(a *App) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("observer loop panic: %v\n%s", r, debug.Stack())
		}
	}()
	a.observerLoop()
}

func (a *App) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		b, _ := webFiles.ReadFile("web/index.html")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self'; script-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'")
		b = bytesReplace(b, []byte("__TOKEN__"), []byte(a.token))
		instance := fmt.Sprintf("%x", sha256.Sum256([]byte(a.token)))[:16]
		w.Write(bytesReplace(b, []byte("__INSTANCE__"), []byte(instance)))
	})
	mux.HandleFunc("GET /ui.css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		b, _ := webFiles.ReadFile("web/ui.css")
		w.Write(b)
	})
	mux.HandleFunc("GET /ui.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		b, _ := webFiles.ReadFile("web/ui.js")
		w.Write(b)
	})
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(a.state())
	})
	mux.HandleFunc("POST /api/action", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Site-Cycler-Token") != a.token {
			http.Error(w, "Unauthorized", 403)
			return
		}
		if r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "Expected JSON", 415)
			return
		}
		defer r.Body.Close()
		var req struct {
			Type   string                     `json:"type"`
			Params map[string]json.RawMessage `json:"params"`
		}
		if e := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&req); e != nil {
			http.Error(w, "Bad JSON", 400)
			return
		}
		if e := a.action(req.Type, req.Params); e != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(map[string]string{"error": e.Error()})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"ok":true}`))
	})
	mux.HandleFunc("GET /api/export", func(w http.ResponseWriter, r *http.Request) {
		// Export intentionally excludes browser profile, login state, cookies and full page text.
		if r.URL.Query().Get("token") != a.token {
			http.Error(w, "Forbidden", 403)
			return
		}
		a.mu.Lock()
		sites := append([]Site{}, a.sites...)
		events := append([]Event{}, a.events...)
		a.mu.Unlock()
		w.Header().Set("Content-Disposition", "attachment; filename=site-cycler-evidence.json")
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"sites": sites, "events": events})
	})
	mux.HandleFunc("GET /api/export-session", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("token") != a.token {
			http.Error(w, "Forbidden", 403)
			return
		}
		if a.rec.info()["latest"] == "" {
			http.Error(w, "No recorded session", 404)
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", "attachment; filename=site-cycler-discovery-session.zip")
		a.mu.Lock()
		rs := a.rules
		a.mu.Unlock()
		if e := a.rec.export(w, rs); e != nil {
			log.Print("export session: ", e)
		}
	})
	mux.HandleFunc("POST /api/import-rules", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Site-Cycler-Token") != a.token {
			http.Error(w, "Forbidden", 403)
			return
		}
		raw, e := io.ReadAll(io.LimitReader(r.Body, 512<<10+1))
		if e != nil {
			http.Error(w, "Invalid input", 400)
			return
		}
		rs, e := validateRules(raw, a.allowedSnapshot())
		if e != nil {
			http.Error(w, e.Error(), 400)
			return
		}
		if e = a.readRuleSet(rs); e != nil {
			http.Error(w, "Unable to save rules", 500)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"ok":true}`)
	})
	mux.HandleFunc("GET /demo/ready", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, `<!doctype html><html><head><title>Demo Lab — Ready</title><style>body{font:18px system-ui;background:#101d30;color:#f4f7fc;max-width:700px;margin:80px auto}button{background:#80dcc1;border:0;border-radius:12px;padding:16px;font-size:20px}</style></head><body><h1>Demonstration Lab — READY</h1><p>This is synthetic local content, not a real faucet.</p><p>Possible action detected from page:</p><button>Claim daily reward</button><p>The observer will notice this enabled button. It will NOT click it.</p></body></html>`)
	})
	mux.HandleFunc("GET /demo/cooling", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, `<!doctype html><html><head><title>Demo Lab — Cooling</title><style>body{font:18px system-ui;background:#101d30;color:#f4f7fc;max-width:700px;margin:80px auto}button{border:0;border-radius:12px;padding:16px;font-size:20px}</style></head><body><h1>Demonstration Lab — COOLDOWN</h1><p>This is synthetic local content, not a real faucet.</p><p>Next claim in 12 minutes</p><button disabled>Claim daily reward</button><p>The observer will store a temporary eligibility estimate and lower the site's ranking.</p></body></html>`)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := r.Host; !(strings.HasPrefix(h, "127.0.0.1:") || strings.HasPrefix(h, "localhost:")) {
			http.Error(w, "Localhost only", 403)
			return
		}
		mux.ServeHTTP(w, r)
	})
}
func bytesReplace(hay, old, new []byte) []byte {
	return []byte(strings.ReplaceAll(string(hay), string(old), string(new)))
}
func openDashboard(link string) {
	if os.Getenv("SITE_CYCLER_HEADLESS") == "1" {
		return
	}
	if chrome, e := chromePath(); e == nil {
		cmd := exec.Command(chrome, "--app="+link, "--window-size=560,860")
		if cmd.Start() == nil {
			return
		}
	}
	switch os.Getenv("OS") {
	case "Windows_NT":
		exec.Command("rundll32", "url.dll,FileProtocolHandler", link).Start()
	default:
		exec.Command("xdg-open", link).Start()
	}
}
func main() {
	_ = os.MkdirAll(dataPath(), 0700)
	startDiagnostics(dataPath())
	a, e := NewApp()
	if e != nil {
		log.Fatal(e)
	}
	if e := guardSingleInstance(a.stateDir); e != nil {
		log.Print(e)
		fmt.Println("Another Site Cycler process may still be running. Close it before launching this version.")
		return
	}
	listener, e := listenDashboard(a.stateDir)
	if e != nil {
		log.Fatal(e)
	}
	portString := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	a.port, _ = strconv.Atoi(portString)
	url := "http://127.0.0.1:" + portString + "/"
	fmt.Println("Site Cycler Discovery is running at " + url)
	fmt.Println("Local data directory: " + a.stateDir)
	go runObserverSafely(a)
	go func() { time.Sleep(400 * time.Millisecond); openDashboard(url) }()
	if e = http.Serve(listener, a.routes()); e != nil {
		log.Fatal(e)
	}
}
