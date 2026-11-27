package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func (a *App) initObservations() {
	a.rec = newRecorder(a.stateDir)
	a.allowed = make(map[string]bool)
	for _, site := range a.sites {
		if site.ID != "demo-lab" {
			if h := hostFrom(site.URL); h != "" {
				a.allowed[h] = true
			}
		}
	}
	a.rules = RuleSet{Schema: ruleSchema, Version: 1, Rules: []Rule{}}
	if raw, e := os.ReadFile(filepath.Join(a.stateDir, "observer-rules.json")); e == nil {
		if rs, e := validateRules(raw, a.allowed); e == nil {
			a.rules = rs
		}
	}
	a.watches = map[string]chan struct{}{}
	a.lastBrowserURL = map[string]string{}
}
func (a *App) makeObserverScript() string {
	a.mu.Lock()
	rs := a.rules
	a.mu.Unlock()
	allowedMap := a.allowedSnapshot()
	hosts := make([]string, 0, len(allowedMap)+2)
	for host := range allowedMap {
		hosts = append(hosts, host)
		if !strings.HasPrefix(host, "www.") {
			hosts = append(hosts, "www."+host)
		}
	}
	hosts = append(hosts, "127.0.0.1")
	sort.Strings(hosts)
	allowed, _ := json.Marshal(hosts)
	sessionID, _ := json.Marshal(a.rec.info()["latest"])
	rules, _ := json.Marshal(rs.Rules)
	src, _ := webFiles.ReadFile("web/observer.js")
	s := strings.ReplaceAll(string(src), "__SITE_CYCLER_ALLOWED_HOSTS__", string(allowed))
	s = strings.ReplaceAll(s, "__SITE_CYCLER_RULES__", string(rules))
	s = strings.ReplaceAll(s, "__SITE_CYCLER_SESSION__", string(sessionID))
	return strings.ReplaceAll(s, "__SITE_CYCLER_LOCAL_PORT__", fmt.Sprint(a.port))
}
func (a *App) enableWatcher(t devTarget, script string) {
	a.watchMu.Lock()
	if _, exists := a.watches[t.ID]; exists {
		a.watchMu.Unlock()
		return
	}
	done := make(chan struct{})
	a.watches[t.ID] = done
	a.watchMu.Unlock()
	ready := make(chan bool, 1)
	go func() {
		_ = a.browser.KeepInjected(t, script, done, ready, func(event json.RawMessage) {
			if !a.rec.active() {
				return
			}
			var info struct {
				URL  string `json:"url"`
				Type string `json:"type"`
			}
			if json.Unmarshal(event, &info) != nil || !allowedHost(info.URL, a.allowedSnapshot(), a.port) {
				return
			}
			_ = a.rec.add(hostFrom(info.URL), info.URL, t.ID, "streamed-"+info.Type, event)
		})
		a.watchMu.Lock()
		if current, ok := a.watches[t.ID]; ok && current == done {
			delete(a.watches, t.ID)
		}
		a.watchMu.Unlock()
	}()
	// In particular, wait until new-document injection is registered before
	// sending the managed tab to its destination. Otherwise early clicks can
	// happen before the observer is installed.
	select {
	case <-ready:
	case <-time.After(1800 * time.Millisecond):
	}
}
func (a *App) prepareManagedTab() {
	if !a.rec.active() {
		return
	}
	targets, e := a.browser.ObserveTargets()
	if e != nil {
		return
	}
	script := a.makeObserverScript()
	for _, t := range targets {
		if t.ID == a.browser.Target && t.WS != "" {
			a.enableWatcher(t, script)
			return
		}
	}
}
func (a *App) resetWatchers() {
	a.watchMu.Lock()
	defer a.watchMu.Unlock()
	for id, done := range a.watches {
		close(done)
		delete(a.watches, id)
	}
}
func (a *App) observerLoop() {
	t := time.NewTicker(2500 * time.Millisecond)
	defer t.Stop()
	for range t.C {
		if a.rec.active() {
			a.pollObservations(false)
		}
	}
}
func (a *App) pollObservations(force bool) {
	a.pollMu.Lock()
	defer a.pollMu.Unlock()
	if !a.rec.active() {
		return
	}
	targets, e := a.browser.ObserveTargets()
	if e != nil {
		return
	}
	script := a.makeObserverScript()
	for _, t := range targets {
		if t.Type != "page" || t.WS == "" || !allowedHost(t.URL, a.allowedSnapshot(), a.port) {
			continue
		}
		a.enableWatcher(t, script)
		pkt, e := a.browser.Probe(t, script)
		if e != nil {
			_ = a.rec.add(hostFrom(t.URL), t.URL, t.ID, "capture-error", map[string]string{"error": e.Error()})
			continue
		}
		if !pkt.Allowed || !allowedHost(pkt.URL, a.allowedSnapshot(), a.port) {
			continue
		}
		domain := hostFrom(pkt.URL)
		a.watchMu.Lock()
		lastURL := a.lastBrowserURL[t.ID]
		a.lastBrowserURL[t.ID] = pkt.URL
		a.watchMu.Unlock()
		if lastURL != pkt.URL {
			_ = a.rec.add(domain, pkt.URL, t.ID, "navigation", map[string]any{"from": cleanURL(lastURL), "to": cleanURL(pkt.URL), "title": pkt.Title})
		}
		for _, ev := range pkt.Events {
			_ = a.rec.add(domain, pkt.URL, t.ID, "page-event", ev)
		}
		if pkt.Overflow > 0 || pkt.Suppressed > 0 {
			_ = a.rec.add(domain, pkt.URL, t.ID, "observer-counters", map[string]int{"overflowLost": pkt.Overflow, "noiseSuppressed": pkt.Suppressed})
		}
		if len(pkt.Snapshot) > 4 && string(pkt.Snapshot) != "null" {
			// Snapshots capture the rendered HTML and its current DOM, not network
			// response bodies. They are stored as gzip JSON, without semantic pruning.
			_, _ = a.rec.snapshot(domain, pkt.URL, t.ID, pkt.Snapshot, force)
			var info SnapshotSummary
			if json.Unmarshal(pkt.Snapshot, &info) == nil && a.rec.shouldScreenshot(t.ID, force) {
				if png, er := a.browser.Shot(t); er == nil {
					if masked, maskErr := maskScreenshot(png, info); maskErr == nil {
						png = masked
					} else {
						continue
					} // fail closed if a requested mask cannot be applied
					_ = a.rec.screenshot(domain, pkt.URL, t.ID, png)
				}
			}
		}
	}
}
func (a *App) readRuleSet(rs RuleSet) error {
	if e := storeRules(a.stateDir, rs); e != nil {
		return e
	}
	a.mu.Lock()
	a.rules = rs
	a.mu.Unlock()
	a.resetWatchers()
	return nil
}
func domainForURL(raw string) string {
	u, e := url.Parse(raw)
	if e != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}
