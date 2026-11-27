package main

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// The recorder is intentionally independent of the scheduler. Observations are
// evidence, not proof that a claimed action succeeded.
type Rule struct {
	Domain            string `json:"domain"`
	Selector          string `json:"selector"`
	Mode              string `json:"mode"` // watch | noise | redact
	Reason            string `json:"reason,omitempty"`
	SourceObservation string `json:"sourceObservation,omitempty"`
}
type RuleSet struct {
	Schema  string `json:"schema"`
	Version int    `json:"version"`
	Rules   []Rule `json:"rules"`
}

const ruleSchema = "sitecycler.observer-rules/v1"

// A record is one action/mutation/resource/observation summary. Raw page
// snapshots are written separately and referenced from this indexed log.
type Record struct {
	ID         string          `json:"id"`
	At         string          `json:"at"`
	Domain     string          `json:"domain"`
	URL        string          `json:"url"`
	Tab        string          `json:"tab"`
	Type       string          `json:"type"`
	Detail     json.RawMessage `json:"detail,omitempty"`
	Snapshot   string          `json:"snapshot,omitempty"`
	Screenshot string          `json:"screenshot,omitempty"`
}

type LiveRecorder struct {
	mu          sync.Mutex
	root        string
	session     string
	begun       time.Time
	latest      string
	events      int
	snapshots   int
	screenshots int
	bytes       int64
	stopped     bool
	limitHit    bool
	lastHash    map[string]string
	lastShot    map[string]time.Time
	lastSnap    map[string]time.Time
}

// A limit avoids accidental unbounded storage on pages with pathological
// mutation loops. It is intentionally visible in the export and dashboard.
const maxSessionBytes = int64(700 << 20)

func newRecorder(root string) *LiveRecorder {
	r := &LiveRecorder{root: filepath.Join(root, "recordings"), lastHash: map[string]string{}, lastShot: map[string]time.Time{}, lastSnap: map[string]time.Time{}}
	os.MkdirAll(r.root, 0700)
	entries, _ := os.ReadDir(r.root)
	for _, ent := range entries {
		if ent.IsDir() && ent.Name() > r.latest {
			r.latest = ent.Name()
		}
	}
	// The previous process may have been closed or crashed during a sweep.
	// Recover its counters, then wait for the user to resume deliberately.
	if r.latest != "" {
		var previous struct {
			Started     string `json:"started"`
			Events      int    `json:"events"`
			Snapshots   int    `json:"snapshots"`
			Screenshots int    `json:"screenshots"`
			Bytes       int64  `json:"bytes"`
			LimitHit    bool   `json:"truncatedByStorageLimit"`
		}
		raw, e := os.ReadFile(filepath.Join(r.root, r.latest, "manifest.json"))
		if e == nil && json.Unmarshal(raw, &previous) == nil {
			r.session = r.latest
			r.begun, _ = time.Parse(time.RFC3339Nano, previous.Started)
			r.events = previous.Events
			r.snapshots = previous.Snapshots
			r.screenshots = previous.Screenshots
			r.bytes = previous.Bytes
			r.limitHit = previous.LimitHit
			r.stopped = true
		}
	}
	// A New sweep requested before the previous process exited must still
	// start a new archive, not silently append to the old one.
	if _, e := os.Stat(filepath.Join(r.root, "new-session.pending")); e == nil {
		r.session = ""
		r.stopped = true
	}
	return r
}
func (r *LiveRecorder) start() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.session != "" && !r.stopped {
		return nil
	}
	if r.session != "" && r.stopped && !r.limitHit {
		r.stopped = false
		return r.writeManifestLocked()
	}
	r.begun = time.Now()
	r.session = r.begun.Format("20060102-150405") + fmt.Sprintf("-%03d", r.begun.Nanosecond()/1000000)
	r.latest = r.session
	r.stopped = false
	r.limitHit = false
	r.events = 0
	r.snapshots = 0
	r.screenshots = 0
	r.bytes = 0
	r.lastHash = map[string]string{}
	r.lastSnap = map[string]time.Time{}
	r.lastShot = map[string]time.Time{}
	for _, dir := range []string{"", "snapshots", "screenshots"} {
		if err := os.MkdirAll(filepath.Join(r.root, r.session, dir), 0700); err != nil {
			return err
		}
	}
	if e := r.writeManifestLocked(); e != nil {
		return e
	}
	_ = os.Remove(filepath.Join(r.root, "new-session.pending"))
	return nil
}

// New sweep starts a fresh archive on next Start. The previous directory and
// latest export remain available until a new recording actually begins.
func (r *LiveRecorder) rollover() {
	r.stop()
	r.mu.Lock()
	r.session = ""
	r.stopped = true
	_ = os.WriteFile(filepath.Join(r.root, "new-session.pending"), []byte("new sweep starts a fresh archive\n"), 0600)
	r.mu.Unlock()
}
func (r *LiveRecorder) stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.session != "" {
		r.stopped = true
		_ = r.writeManifestLocked()
	}
}
func (r *LiveRecorder) active() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.session != "" && !r.stopped && !r.limitHit
}
func (r *LiveRecorder) info() map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return map[string]any{"active": r.session != "" && !r.stopped && !r.limitHit, "session": r.session, "latest": r.latest, "events": r.events, "snapshots": r.snapshots, "screenshots": r.screenshots, "bytes": r.bytes, "limitHit": r.limitHit, "directory": r.root}
}
func (r *LiveRecorder) writeManifestLocked() error {
	if r.session == "" {
		return nil
	}
	data, _ := json.MarshalIndent(map[string]any{
		"schema": "sitecycler.discovery-session/v1", "session": r.session, "started": r.begun.UTC().Format(time.RFC3339Nano), "updated": time.Now().UTC().Format(time.RFC3339Nano),
		"events": r.events, "snapshots": r.snapshots, "screenshots": r.screenshots, "bytes": r.bytes, "stopped": r.stopped, "truncatedByStorageLimit": r.limitHit,
		"scope": "allowlisted browser tabs only", "capture": "rendered HTML, DOM mutation and interaction events, select screenshots and resource timing metadata",
		"limitations": []string{"no HTTP response bodies, cookies or browser password store", "pages with restricted frames or closed shadow DOM are incomplete", "a session may miss events before recorder injection", "screenshots can include personal information; review before external upload"},
	}, "", "  ")
	return os.WriteFile(filepath.Join(r.root, r.session, "manifest.json"), data, 0600)
}
func (r *LiveRecorder) add(domain, url, tab, kind string, detail any) error {
	b, _ := json.Marshal(detail)
	b = []byte(redactKnownSecrets(string(b)))
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.session == "" || r.stopped || r.limitHit {
		return nil
	}
	rec := Record{ID: fmt.Sprintf("ev-%08d", r.events+1), At: time.Now().UTC().Format(time.RFC3339Nano), Domain: domain, URL: cleanURL(url), Tab: tab, Type: kind, Detail: b}
	line, _ := json.Marshal(rec)
	line = append(line, '\n')
	if r.bytes+int64(len(line)) > maxSessionBytes {
		r.limitHit = true
		return r.writeManifestLocked()
	}
	f, e := os.OpenFile(filepath.Join(r.root, r.session, "events.ndjson"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if e != nil {
		return e
	}
	_, e = f.Write(line)
	er := f.Close()
	if e == nil {
		e = er
	}
	if e != nil {
		return e
	}
	r.events++
	r.bytes += int64(len(line))
	if r.events%40 == 0 {
		return r.writeManifestLocked()
	}
	return nil
}
func (r *LiveRecorder) snapshot(domain, url, tab string, data any, force bool) (string, error) {
	b, e := json.Marshal(data)
	if e != nil {
		return "", e
	}
	b = []byte(redactKnownSecrets(string(b)))
	// Fingerprints are used only to deduplicate identical snapshots. The full
	// source remains available in the gzip file, not merely a semantic summary.
	var temp map[string]json.RawMessage
	_ = json.Unmarshal(b, &temp)
	delete(temp, "at")
	stable, _ := json.Marshal(temp)
	h := sha256.Sum256(stable)
	key := hex.EncodeToString(h[:])
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.session == "" || r.stopped || r.limitHit {
		return "", nil
	}
	if r.lastHash[tab] == key && !force {
		return "", nil
	}
	if !force && now.Sub(r.lastSnap[tab]) < 10*time.Second {
		return "", nil
	}
	if r.bytes+int64(len(b)) > maxSessionBytes {
		r.limitHit = true
		_ = r.writeManifestLocked()
		return "", nil
	}
	path := fmt.Sprintf("snapshots/page-%06d.json.gz", r.snapshots+1)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	_, e = gz.Write(b)
	if e == nil {
		e = gz.Close()
	}
	if e != nil {
		return "", e
	}
	e = os.WriteFile(filepath.Join(r.root, r.session, filepath.FromSlash(path)), buf.Bytes(), 0600)
	if e != nil {
		return "", e
	}
	r.snapshots++
	r.bytes += int64(buf.Len())
	r.lastHash[tab] = key
	r.lastSnap[tab] = now
	meta, _ := json.Marshal(map[string]any{"sha256": key, "uncompressedBytes": len(b), "gzipBytes": buf.Len()})
	rec := Record{ID: fmt.Sprintf("ev-%08d", r.events+1), At: now.UTC().Format(time.RFC3339Nano), Domain: domain, URL: cleanURL(url), Tab: tab, Type: "snapshot", Snapshot: path, Detail: meta}
	line, _ := json.Marshal(rec)
	line = append(line, '\n')
	f, er := os.OpenFile(filepath.Join(r.root, r.session, "events.ndjson"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if er != nil {
		return "", er
	}
	_, er = f.Write(line)
	f.Close()
	if er == nil {
		r.events++
		r.bytes += int64(len(line))
	}
	_ = r.writeManifestLocked()
	return path, er
}
func (r *LiveRecorder) shouldScreenshot(tab string, force bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.session == "" || r.stopped || r.limitHit {
		return false
	}
	return force || time.Since(r.lastShot[tab]) >= 70*time.Second
}
func (r *LiveRecorder) screenshot(domain, url, tab string, png []byte) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.session == "" || r.stopped || r.limitHit {
		return nil
	}
	if len(png) > 6<<20 {
		return errors.New("screenshot exceeds 6 MB cap")
	}
	if r.bytes+int64(len(png)) > maxSessionBytes {
		r.limitHit = true
		return r.writeManifestLocked()
	}
	path := fmt.Sprintf("screenshots/view-%06d.png", r.screenshots+1)
	if e := os.WriteFile(filepath.Join(r.root, r.session, filepath.FromSlash(path)), png, 0600); e != nil {
		return e
	}
	r.screenshots++
	r.bytes += int64(len(png))
	r.lastShot[tab] = time.Now()
	rec := Record{ID: fmt.Sprintf("ev-%08d", r.events+1), At: time.Now().UTC().Format(time.RFC3339Nano), Domain: domain, URL: cleanURL(url), Tab: tab, Type: "screenshot", Screenshot: path}
	line, _ := json.Marshal(rec)
	line = append(line, '\n')
	f, e := os.OpenFile(filepath.Join(r.root, r.session, "events.ndjson"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if e == nil {
		_, e = f.Write(line)
		f.Close()
	}
	if e == nil {
		r.events++
		r.bytes += int64(len(line))
	}
	_ = r.writeManifestLocked()
	return e
}
func (r *LiveRecorder) export(w io.Writer, rules RuleSet) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.latest == "" {
		return errors.New("No session to export yet")
	}
	z := zip.NewWriter(w)
	defer z.Close()
	dir := filepath.Join(r.root, r.latest)
	var paths []string
	e := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			paths = append(paths, p)
		}
		return nil
	})
	if e != nil {
		return e
	}
	sort.Strings(paths)
	for _, p := range paths {
		name, e := filepath.Rel(dir, p)
		if e != nil {
			return e
		}
		if strings.Contains(name, "..") || filepath.IsAbs(name) {
			return errors.New("invalid archive path")
		}
		name = filepath.ToSlash(name)
		// Local disk files use gzip for space efficiency. The exported ZIP
		// contains ordinary readable JSON snapshots so review tools don't
		// need to unpack nested gzip files.
		isSnapshot := strings.HasPrefix(name, "snapshots/") && strings.HasSuffix(name, ".json.gz")
		exportName := name
		if isSnapshot {
			exportName = strings.TrimSuffix(name, ".gz")
		}
		dst, e := z.Create(exportName)
		if e != nil {
			return e
		}
		src, e := os.Open(p)
		if e != nil {
			return e
		}
		if isSnapshot {
			gz, er := gzip.NewReader(src)
			if er != nil {
				src.Close()
				return er
			}
			_, e = io.Copy(dst, gz)
			gz.Close()
		} else if name == "events.ndjson" {
			raw, er := io.ReadAll(src)
			if er != nil {
				src.Close()
				return er
			}
			raw = bytes.ReplaceAll(raw, []byte(".json.gz"), []byte(".json"))
			_, e = dst.Write(raw)
		} else {
			_, e = io.Copy(dst, src)
		}
		src.Close()
		if e != nil {
			return e
		}
	}
	description := `Site Cycler observation session (local export)

manifest.json: session metadata and capture limits
events.ndjson: one JSON object per line, with sequential evidence IDs
snapshots/*.json: rendered page markup, text, forms, controls and evidence context
screenshots/*.png: selected masked viewport images
observer-rules.json: observer annotation rules currently in force

Each event has a target tab ID, time, origin, type and optional snapshot pointer.
Original URLs are allowlist-scoped, with obvious credential query values masked.
This is a deliberately broad discovery archive. REVIEW BEFORE SHARING.
Do not assume that all unknown secrets have been detected automatically.
Source HTML may contain scripts, and screenshots can show private information.
No browser cookies, saved passwords, raw keystrokes or HTTP response bodies.

Possible rules for later imports:
  watch  = mark selector as important in future mutation observations
  noise  = suppress repeated mutations matched by that selector
  redact = mask that selector's value from new snapshots/events/screenshots
Rule import is prospective: it does not retroactively sanitize older sessions.

`
	about, e := z.Create("READ-ME-FIRST.txt")
	if e != nil {
		return e
	}
	if _, e = about.Write([]byte(description)); e != nil {
		return e
	}
	f, e := z.Create("observer-rules.json")
	if e != nil {
		return e
	}
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	return enc.Encode(rules)
}

var volatileQuery = regexp.MustCompile(`(?i)([?&](?:token|access_token|refresh_token|auth|key|secret|signature|session|session_id|code)=)[^&#]+`)

func cleanURL(u string) string { return volatileQuery.ReplaceAllString(u, "${1}[REDACTED]") }

// Minimize catastrophic accidents without imposing broad censorship of normal
// visible game state. This is not a guarantee against unknown secret formats.
var privateKeyHint = regexp.MustCompile(`(?i)((?:private[_ -]?key|wallet[_ -]?secret|seed[_ -]?phrase|recovery[_ -]?phrase|mnemonic)[^\n<>]{0,35}(?:[:=]|>)[ ]*)([A-Za-z0-9+/=_\- ]{24,240})`)
var longHexKey = regexp.MustCompile(`(?i)(0x[0-9a-f]{64})`)

func redactKnownSecrets(s string) string {
	s = privateKeyHint.ReplaceAllString(s, "${1}[WITHHELD_SECRET]")
	return longHexKey.ReplaceAllString(s, "[WITHHELD_64_HEX_KEY]")
}
func validateRules(raw []byte, allowed map[string]bool) (RuleSet, error) {
	var rs RuleSet
	if len(raw) > 512<<10 {
		return rs, errors.New("rule file too large")
	}
	if e := json.Unmarshal(raw, &rs); e != nil {
		return rs, e
	}
	if rs.Schema != ruleSchema {
		return rs, fmt.Errorf("unsupported schema, expected %s", ruleSchema)
	}
	if len(rs.Rules) > 500 {
		return rs, errors.New("maximum 500 observer rules")
	}
	for i, r := range rs.Rules {
		if !allowed[strings.ToLower(r.Domain)] {
			return rs, fmt.Errorf("rule %d: domain not in cycling allowlist", i+1)
		}
		if r.Mode != "watch" && r.Mode != "noise" && r.Mode != "redact" {
			return rs, fmt.Errorf("rule %d: mode must be watch, noise, or redact", i+1)
		}
		if len(r.Selector) < 1 || len(r.Selector) > 300 || strings.ContainsAny(r.Selector, "\n\r\x00") {
			return rs, fmt.Errorf("rule %d: invalid selector", i+1)
		}
	}
	return rs, nil
}
func storeRules(dir string, rs RuleSet) error {
	raw, e := json.MarshalIndent(rs, "", "  ")
	if e != nil {
		return e
	}
	path := filepath.Join(dir, "observer-rules.json")
	if e = os.WriteFile(path+".tmp", raw, 0600); e != nil {
		return e
	}
	return os.Rename(path+".tmp", path)
}
