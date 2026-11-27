package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type Site struct {
	ID           string    `json:"id"`
	URL          string    `json:"url"`
	Name         string    `json:"name"`
	Kind         string    `json:"kind"`
	Visits       int       `json:"visits"`
	LastVisit    time.Time `json:"lastVisit,omitempty"`
	LastChecked  time.Time `json:"lastChecked,omitempty"`
	AddedAt      time.Time `json:"addedAt,omitempty"`
	LastObserved time.Time `json:"lastObserved,omitempty"`
	Ready        bool      `json:"ready"`
	ReadyLabel   string    `json:"readyLabel,omitempty"`
	Signal       string    `json:"signal,omitempty"`
	Confidence   string    `json:"confidence,omitempty"`
	Evidence     []string  `json:"evidence,omitempty"`
}

type Observation struct {
	URL     string       `json:"url"`
	Title   string       `json:"title"`
	Text    string       `json:"text"`
	Actions []PageAction `json:"actions"`
}
type PageAction struct {
	Label    string `json:"label"`
	Disabled bool   `json:"disabled"`
}
type Interpretation struct {
	Ready      bool
	ReadyLabel string
	Countdown  time.Duration
	Signal     string
	Confidence string
	Evidence   []string
}

var reClock = regexp.MustCompile(`(?i)\b(\d{1,2}):(\d{2})(?::(\d{2}))?\b`)
var reMin = regexp.MustCompile(`(?i)\b(\d{1,3})\s*(?:minutes?|mins?|m)\s*(?:(?:and|,|\s)+\s*(\d{1,2})\s*(?:seconds?|secs?|s))?`)
var reSec = regexp.MustCompile(`(?i)\b(\d{1,4})\s*(?:seconds?|secs?)\b`)
var reReady = regexp.MustCompile(`(?i)\b(claim|collect|check\s?in|daily\s?(?:reward|check)|redeem|harvest)\b`)
var reContext = regexp.MustCompile(`(?i)\b(next\s+(?:claim|faucet|reward|check)|claim\s+(?:again|available)|cooldown|available\s+in|wait\s+(?:for|another)|try\s+again\s+in|ready\s+in)\b`)

// Interpret is conservative: visible buttons are opportunities, not proof of eligibility or a claim.
func Interpret(o Observation) Interpretation {
	r := Interpretation{Confidence: "unknown"}
	for _, a := range o.Actions {
		if !a.Disabled && reReady.MatchString(a.Label) {
			r.Ready = true
			r.ReadyLabel = strings.TrimSpace(a.Label)
			r.Signal = "Possible action visible: " + r.ReadyLabel
			r.Confidence = "low"
			r.Evidence = append(r.Evidence, "Enabled action: "+r.ReadyLabel)
			break
		}
	}
	lines := strings.Split(strings.ReplaceAll(o.Text, "\r", ""), "\n")
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if len(line) > 180 {
			line = line[:180]
		}
		if !reContext.MatchString(line) {
			continue
		}
		area := line
		if i+1 < len(lines) {
			area += " " + strings.TrimSpace(lines[i+1])
		}
		d, ok := findDuration(area)
		if !ok && i > 0 {
			d, ok = findDuration(strings.TrimSpace(lines[i-1]) + " " + area)
		}
		if ok && d > 0 && d < 48*time.Hour {
			r.Countdown = d
			r.Signal = "Explicit cooldown text: " + line
			r.Confidence = "medium"
			r.Evidence = append(r.Evidence, strings.TrimSpace(area))
			// An enabled claim button alongside countdown may belong to another activity.
			// Preserve evidence, but do not claim all actions are blocked.
			break
		}
	}
	if r.Signal == "" {
		r.Signal = "No recognized action/timer; mechanics unknown"
	}
	if len(r.Evidence) > 3 {
		r.Evidence = r.Evidence[:3]
	}
	return r
}
func findDuration(s string) (time.Duration, bool) {
	if m := reClock.FindStringSubmatch(s); m != nil {
		a, _ := strconv.Atoi(m[1])
		b, _ := strconv.Atoi(m[2])
		c := 0
		if m[3] != "" {
			c, _ = strconv.Atoi(m[3])
			return time.Duration(a*3600+b*60+c) * time.Second, true
		}
		// MM:SS by default; no unsourced assumptions about hours.
		return time.Duration(a*60+b) * time.Second, true
	}
	if m := reMin.FindStringSubmatch(s); m != nil {
		a, _ := strconv.Atoi(m[1])
		b, _ := strconv.Atoi(m[2])
		return time.Duration(a*60+b) * time.Second, true
	}
	if m := reSec.FindStringSubmatch(s); m != nil {
		a, _ := strconv.Atoi(m[1])
		return time.Duration(a) * time.Second, true
	}
	return 0, false
}

// Observe stores tentative *evidence*, never an assumed completion or a
// scheduling cooldown. Our discovery tour is independent of website mechanics.
func (s *Site) Observe(i Interpretation, at time.Time) {
	s.LastObserved = at
	s.Ready = i.Ready
	s.ReadyLabel = i.ReadyLabel
	s.Signal = i.Signal
	s.Confidence = i.Confidence
	s.Evidence = i.Evidence
}

// CheckOrder is the only sort key for the human-controlled discovery sweep.
// Existing sites without an explicit check are oldest. A new site's addition
// time acts as an ordering placeholder, *not* a claim it was inspected.
func (s Site) CheckOrder() time.Time {
	if !s.LastChecked.IsZero() {
		return s.LastChecked
	}
	return s.AddedAt
}

// OrderedSweep returns all not-yet-visited sites, oldest checked first.
// Ties preserve the bundled/user-added list order, not alphabetical order.
func OrderedSweep(sites []Site, seen map[string]bool) []int {
	result := make([]int, 0, len(sites))
	for i, s := range sites {
		if s.ID == "demo-lab" || seen[s.ID] {
			continue
		}
		result = append(result, i)
	}
	sort.SliceStable(result, func(a, b int) bool {
		x, y := sites[result[a]].CheckOrder(), sites[result[b]].CheckOrder()
		if x.Equal(y) {
			return result[a] < result[b]
		}
		if x.IsZero() {
			return true
		}
		if y.IsZero() {
			return false
		}
		return x.Before(y)
	})
	return result
}

func validSiteURL(raw string) bool {
	u, e := url.Parse(raw)
	return e == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != ""
}
func requireJSON[T any](s string) (T, error) {
	var v T
	e := json.Unmarshal([]byte(s), &v)
	return v, e
}
func (s Site) Display() string { return fmt.Sprintf("%s — %s", s.Name, s.URL) }
