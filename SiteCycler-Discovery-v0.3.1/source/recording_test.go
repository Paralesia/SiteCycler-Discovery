package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAllowlistNotGlobalBrowserCapture(t *testing.T) {
	allowed := map[string]bool{"nocid.fun": true, "beemining.online": true}
	cases := []struct {
		url  string
		want bool
	}{
		{"https://nocid.fun/earn/faucet", true}, {"https://www.nocid.fun/game", true},
		{"https://faucetpay.io/", false}, {"https://zero.com/", false},
		{"https://evilnocid.fun/", false}, {"https://nocid.fun.evil.example/", false},
		{"file:///C:/Users/user/pass.txt", false}, {"http://127.0.0.1:10000/demo/ready", true},
		{"http://127.0.0.1:10001/demo/ready", false}, {"http://127.0.0.1:10000/private", false},
	}
	for _, c := range cases {
		if got := allowedHost(c.url, allowed, 10000); got != c.want {
			t.Errorf("allowedHost(%q) = %v want %v", c.url, got, c.want)
		}
	}
}
func TestRulesValidateAndPersist(t *testing.T) {
	allowed := map[string]bool{"nocid.fun": true}
	raw := []byte(`{"schema":"sitecycler.observer-rules/v1","version":1,"rules":[{"domain":"nocid.fun","selector":"#reward-ready","mode":"watch","reason":"Known state indicator"},{"domain":"nocid.fun","selector":"div.spin","mode":"noise"}]}`)
	rs, e := validateRules(raw, allowed)
	if e != nil {
		t.Fatal(e)
	}
	path := t.TempDir()
	if e = storeRules(path, rs); e != nil {
		t.Fatal(e)
	}
	content, e := os.ReadFile(filepath.Join(path, "observer-rules.json"))
	if e != nil {
		t.Fatal(e)
	}
	if !bytes.Contains(content, []byte("reward-ready")) {
		t.Fatal("rule lost")
	}
	for _, bad := range []string{
		`{"schema":"sitecycler.observer-rules/v1","rules":[{"domain":"evil.com","selector":"#test","mode":"watch"}]}`,
		`{"schema":"sitecycler.observer-rules/v1","rules":[{"domain":"nocid.fun","selector":"#test","mode":"exec"}]}`,
	} {
		if _, e = validateRules([]byte(bad), allowed); e == nil {
			t.Errorf("unsafe rule accepted %s", bad)
		}
	}
}
func TestFullSessionExportAndLocalSecretRedaction(t *testing.T) {
	root := t.TempDir()
	r := newRecorder(root)
	if e := r.start(); e != nil {
		t.Fatal(e)
	}
	if e := r.add("nocid.fun", "https://nocid.fun/x?token=should-not-appear", "tab1", "page-event", map[string]any{"action": "Harvest", "value": "private key: ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789abcdefghijklmno"}); e != nil {
		t.Fatal(e)
	}
	_, e := r.snapshot("nocid.fun", "https://nocid.fun/farm", "tab1", map[string]string{"html": "<div id='water'>Ready</div>"}, true)
	if e != nil {
		t.Fatal(e)
	}
	r.stop()
	var out bytes.Buffer
	if e = r.export(&out, RuleSet{Schema: ruleSchema, Version: 1}); e != nil {
		t.Fatal(e)
	}
	z, e := zip.NewReader(bytes.NewReader(out.Bytes()), int64(out.Len()))
	if e != nil {
		t.Fatal(e)
	}
	found := map[string]bool{}
	for _, f := range z.File {
		found[f.Name] = true
		rc, e := f.Open()
		if e != nil {
			t.Fatal(e)
		}
		b, e := io.ReadAll(rc)
		rc.Close()
		if e != nil {
			t.Fatal(e)
		}
		if bytes.Contains(b, []byte("should-not-appear")) {
			t.Fatal("URL token persisted")
		}
		if f.Name == "events.ndjson" && bytes.Contains(b, []byte("ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789abcdefghijklmno")) {
			t.Fatal("key persisted")
		}
		if strings.HasPrefix(f.Name, "snapshots/") && strings.HasSuffix(f.Name, ".json") {
			if !bytes.Contains(b, []byte("id='water'")) {
				t.Fatal("snapshot content gone")
			}
		}
	}
	if !found["manifest.json"] || !found["events.ndjson"] || !found["observer-rules.json"] {
		t.Fatalf("missing archive parts: %v", found)
	}
}
func TestBrowserObservedInteractionsAndDOMChanges(t *testing.T) {
	if testing.Short() {
		t.Skip("real Chromium test")
	}
	path, e := exec.LookPath("chromium")
	if e != nil {
		t.Skip("Chromium unavailable")
	}
	t.Setenv("SITE_CYCLER_CHROME", path)
	t.Setenv("SITE_CYCLER_HEADLESS", "1")
	t.Setenv("SITE_CYCLER_DATA", t.TempDir())
	a, e := NewApp()
	if e != nil {
		t.Fatal(e)
	}
	if e = a.rec.start(); e != nil {
		t.Fatal(e)
	}
	if e = a.browser.Start(filepath.Join(a.stateDir, "chrome-profile")); e != nil {
		t.Fatal(e)
	}
	defer a.browser.Stop()
	if e = a.browser.LoadDemo(false); e != nil {
		t.Fatal(e)
	}
	targets, e := a.browser.ObserveTargets()
	if e != nil {
		t.Fatal(e)
	}
	var current devTarget
	for _, x := range targets {
		if x.Type == "page" {
			current = x
			break
		}
	}
	if current.ID == "" {
		t.Fatalf("no test target: %+v", targets)
	}
	// The isolated container blocks HTTP loopback navigation in Chromium, so
	// use an about:blank synthetic page and a TEST-ONLY script override. The
	// shipping script still enforces its allowlist; that is tested separately.
	script := a.makeObserverScript()
	prefix := "const allowed=()=>"
	i := strings.Index(script, prefix)
	if i < 0 {
		t.Fatal("script missing allowlist")
	}
	j := strings.Index(script[i:], ";\n")
	if j < 0 {
		t.Fatal("script missing allowed function")
	}
	script = script[:i] + "const allowed=()=>true" + script[i+j:]
	pkt, e := a.browser.Probe(current, script)
	if e != nil {
		t.Fatal(e)
	}
	if !pkt.Allowed {
		t.Fatal("probe did not attach")
	}
	if len(pkt.Snapshot) > 4 && string(pkt.Snapshot) != "null" {
		if _, e = a.rec.snapshot("demo", "about:blank", current.ID, pkt.Snapshot, true); e != nil {
			t.Fatal(e)
		}
	}
	ready := make(chan bool, 1)
	streamed := make(chan json.RawMessage, 10)
	done := make(chan struct{})
	go a.browser.KeepInjected(current, script, done, ready, func(ev json.RawMessage) { streamed <- ev })
	defer close(done)
	select {
	case ok := <-ready:
		if !ok {
			t.Fatal("DevTools observer injection was not registered")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("DevTools injector timed out")
	}
	if _, e = a.browser.commandTarget(current, "Runtime.evaluate", map[string]any{"expression": `document.querySelector('button').click();document.body.insertAdjacentHTML('beforeend','<p id="changed">Harvest ready</p>')`, "returnByValue": true}); e != nil {
		t.Fatal(e)
	}
	// The CDP streaming path is best-effort. Polling retains the complete event
	// queue even if Chrome routes the binding notification to another session.
	select {
	case ev := <-streamed:
		_ = a.rec.add("demo", "about:blank", current.ID, "streamed-interaction", ev)
	case <-time.After(150 * time.Millisecond):
	}
	time.Sleep(250 * time.Millisecond)
	pkt, e = a.browser.Probe(current, script)
	if e != nil {
		t.Fatal(e)
	}
	if len(pkt.Events) == 0 {
		t.Fatal("no in-page events recorded")
	}
	_ = a.rec.add("demo", "about:blank", current.ID, "page-event", pkt.Events)
	if len(pkt.Snapshot) > 0 && string(pkt.Snapshot) != "null" {
		_, e = a.rec.snapshot("demo", "about:blank", current.ID, pkt.Snapshot, true)
		if e != nil {
			t.Fatal(e)
		}
	}
	png, e := a.browser.Shot(current)
	if e != nil {
		t.Fatal(e)
	}
	if e = a.rec.screenshot("demo", "about:blank", current.ID, png); e != nil {
		t.Fatal(e)
	}
	raw, e := os.ReadFile(filepath.Join(a.rec.root, a.rec.latest, "events.ndjson"))
	if e != nil {
		t.Fatal(e)
	}
	if !bytes.Contains(raw, []byte("interaction")) {
		t.Fatalf("click not captured: %s", raw)
	}
	if !bytes.Contains(raw, []byte("mutation")) {
		t.Fatalf("DOM change not captured: %s", raw)
	}
	if !bytes.Contains(raw, []byte("snapshot")) {
		t.Fatalf("snapshot absent: %s", raw)
	}
	if a.rec.info()["screenshots"].(int) < 1 {
		t.Fatal("screenshot not captured")
	}
	// Exercise the annotation format against real Chromium DOM evidence.
	_, e = a.browser.commandTarget(current, "Runtime.evaluate", map[string]any{"expression": `window.__SiteCyclerProbe.setRules([{selector:'#changed',mode:'noise'}]);window.__SiteCyclerProbe.flush();document.querySelector('#changed').textContent='NOISE CHANGED'`, "returnByValue": true})
	if e != nil {
		t.Fatal(e)
	}
	time.Sleep(80 * time.Millisecond)
	filtered, e := a.browser.Probe(current, "window.__SiteCyclerProbe.flush()")
	if e != nil {
		t.Fatal(e)
	}
	if filtered.Suppressed == 0 {
		t.Fatalf("noise rule did not suppress DOM mutation: %+v", filtered)
	}
	_, e = a.browser.commandTarget(current, "Runtime.evaluate", map[string]any{"expression": `window.__SiteCyclerProbe.setRules([{selector:'#changed',mode:'redact'}]);document.querySelector('#changed').textContent='SENSITIVE_TEST_DATA';window.__SiteCyclerProbe.resetSession('rule-test')`, "returnByValue": true})
	if e != nil {
		t.Fatal(e)
	}
	redacted, e := a.browser.Probe(current, "window.__SiteCyclerProbe.flush()")
	if e != nil {
		t.Fatal(e)
	}
	if len(redacted.Snapshot) < 10 {
		t.Fatal("redaction rule snapshot missing")
	}
	if bytes.Contains(redacted.Snapshot, []byte("SENSITIVE_TEST_DATA")) {
		t.Fatal("redact rule leaked text")
	}
	if !bytes.Contains(redacted.Snapshot, []byte("WITHHELD BY OBSERVER RULE")) {
		t.Fatal("redaction placeholder absent")
	}
	var exported bytes.Buffer
	if e = a.rec.export(&exported, a.rules); e != nil {
		t.Fatal(e)
	}
	if _, e = zip.NewReader(bytes.NewReader(exported.Bytes()), int64(exported.Len())); e != nil {
		t.Fatal(e)
	}
}
func TestJSONRawRecord(t *testing.T) {
	x := Record{Detail: json.RawMessage(`{"source":"button"}`)}
	b, _ := json.Marshal(x)
	if !strings.Contains(string(b), `"source":"button"`) {
		t.Fatal("raw details encoded incorrectly")
	}
}
