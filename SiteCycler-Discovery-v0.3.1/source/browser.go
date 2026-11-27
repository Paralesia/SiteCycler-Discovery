package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Browser struct {
	mu       sync.Mutex
	Port     int
	Target   string
	Path     string
	Profile  string
	Cmd      *exec.Cmd
	procDone chan error
}
type devTarget struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	URL  string `json:"url"`
	WS   string `json:"webSocketDebuggerUrl"`
}

func chromePath() (string, error) {
	if v := os.Getenv("SITE_CYCLER_CHROME"); v != "" {
		if _, e := os.Stat(v); e == nil {
			return v, nil
		}
	}
	if runtime.GOOS == "windows" {
		for _, v := range []string{
			filepath.Join(os.Getenv("PROGRAMFILES"), "Google", "Chrome", "Application", "chrome.exe"),
			filepath.Join(os.Getenv("PROGRAMFILES(X86)"), "Google", "Chrome", "Application", "chrome.exe"),
			filepath.Join(os.Getenv("LOCALAPPDATA"), "Google", "Chrome", "Application", "chrome.exe"),
			filepath.Join(os.Getenv("PROGRAMFILES"), "Microsoft", "Edge", "Application", "msedge.exe"),
			filepath.Join(os.Getenv("PROGRAMFILES(X86)"), "Microsoft", "Edge", "Application", "msedge.exe"),
		} {
			if _, e := os.Stat(v); e == nil {
				return v, nil
			}
		}
	}
	for _, b := range []string{"google-chrome", "chromium", "chromium-browser", "msedge"} {
		if p, e := exec.LookPath(b); e == nil {
			return p, nil
		}
	}
	return "", errors.New("Chrome or Edge not found (needed only as the website-rendering engine)")
}
func freePort() (int, error) {
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		return 0, e
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// tryAttach uses Chrome's own DevToolsActivePort file rather than guessing
// which port it actually bound. It also supports sessions from older builds.
func (b *Browser) tryAttach(profile string) bool {
	raw, er := os.ReadFile(filepath.Join(profile, "DevToolsActivePort"))
	if er != nil {
		return false
	}
	lines := strings.Split(string(raw), "\n")
	if len(lines) < 1 {
		return false
	}
	port, er := strconv.Atoi(strings.TrimSpace(lines[0]))
	if er != nil || port < 1 || port > 65535 {
		return false
	}
	b.Port = port
	if targets, er := b.targets(); er == nil {
		for _, t := range targets {
			if t.Type == "page" && t.WS != "" {
				b.Target = t.ID
				b.Profile = profile
				return true
			}
		}
	}
	b.Port = 0
	return false
}

func (b *Browser) Start(profile string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.Port > 0 && b.Target != "" {
		return nil
	}
	if b.tryAttach(profile) {
		return nil
	}
	// If this app already launched a Chrome process without a debugger,
	// don't generate an endless succession of windows on each retry.
	if b.Cmd != nil && b.procDone != nil {
		select {
		case <-b.procDone:
			b.Cmd = nil
			b.procDone = nil
		default:
			return errors.New("Chrome is still open, but its debugger is unavailable. Close only the Chrome window opened for Site Cycler, then press Start again. Your saved logins and recordings are preserved.")
		}
	}
	p, e := chromePath()
	if e != nil {
		return e
	}
	if e = os.MkdirAll(profile, 0700); e != nil {
		return e
	}
	// Port 0 tells Chrome to pick a port itself and write the *actual* port
	// in DevToolsActivePort. This avoids port races and Windows startup timing.
	args := []string{"--user-data-dir=" + profile, "--remote-debugging-port=0", "--remote-debugging-address=127.0.0.1",
		"--no-first-run", "--no-default-browser-check", "--new-window", "--window-size=1200,850", "about:blank"}
	if os.Getenv("SITE_CYCLER_HEADLESS") == "1" {
		args = append([]string{"--headless=new", "--disable-gpu", "--no-sandbox"}, args...)
	}
	// Clear stale endpoint information only after establishing no live
	// debugger is answering at that address.
	_ = os.Remove(filepath.Join(profile, "DevToolsActivePort"))
	cmd := exec.Command(p, args...)
	logPath := filepath.Join(filepath.Dir(profile), "browser-startup.log")
	if f, ferr := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600); ferr == nil {
		cmd.Stderr = f
		defer f.Close() // command holds its inherited handle after Start
	}
	if e = cmd.Start(); e != nil {
		return fmt.Errorf("launch browser: %w", e)
	}
	b.Path = p
	b.Profile = profile
	b.Cmd = cmd
	b.procDone = make(chan error, 1)
	go func() { b.procDone <- cmd.Wait() }()
	deadline := time.Now().Add(19 * time.Second)
	for time.Now().Before(deadline) {
		if b.tryAttach(profile) {
			return nil
		}
		select {
		case er := <-b.procDone:
			b.Cmd = nil
			b.procDone = nil
			if er != nil {
				return fmt.Errorf("Chrome exited before enabling observation (%v). Check browser-startup.log in the SiteCyclerDemo data folder", er)
			}
			return errors.New("Chrome handed its window to another running process and did not enable observation. Close the Chrome window belonging to Site Cycler and try again; your saved logins are safe.")
		default:
		}
		time.Sleep(200 * time.Millisecond)
	}
	// Do not claim the browser is connected, and do not spawn more windows
	// until this window has been closed or its endpoint becomes available.
	b.Port = 0
	b.Target = ""
	return errors.New("Chrome opened but its observation connection never became available. Close the Chrome window opened for Site Cycler, then retry. This can happen if its profile is already in use or Chrome blocks debugging; browser-startup.log may show the cause. Your data has not been reset.")
}
func (b *Browser) targets() ([]devTarget, error) {
	c := http.Client{Timeout: 2 * time.Second}
	r, e := c.Get(fmt.Sprintf("http://127.0.0.1:%d/json/list", b.Port))
	if e != nil {
		return nil, e
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return nil, fmt.Errorf("Chrome returned HTTP %d", r.StatusCode)
	}
	var t []devTarget
	return t, json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&t)
}
func (b *Browser) wsURL() (string, error) {
	t, e := b.targets()
	if e != nil {
		return "", e
	}
	for _, x := range t {
		if x.ID == b.Target && x.WS != "" {
			return x.WS, nil
		}
	}
	for _, x := range t {
		if x.Type == "page" && x.WS != "" {
			b.Target = x.ID
			return x.WS, nil
		}
	}
	return "", errors.New("No browser tab available")
}
func (b *Browser) command(method string, params any) (json.RawMessage, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.Port == 0 {
		return nil, errors.New("Browser not running")
	}
	addr, e := b.wsURL()
	if e != nil {
		return nil, e
	}
	ws, e := dialWS(addr)
	if e != nil {
		return nil, e
	}
	defer ws.conn.Close()
	raw, e := json.Marshal(map[string]any{"id": 1, "method": method, "params": params})
	if e != nil {
		return nil, e
	}
	if e = ws.send(raw); e != nil {
		return nil, e
	}
	for n := 0; n < 40; n++ {
		msg, e := ws.receive()
		if e != nil {
			return nil, e
		}
		var env struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(msg, &env) != nil || env.ID != 1 {
			continue
		}
		if env.Error != nil {
			return nil, errors.New(env.Error.Message)
		}
		return env.Result, nil
	}
	return nil, errors.New("No Chrome response")
}
func (b *Browser) Navigate(raw string) error {
	if !validSiteURL(raw) {
		return errors.New("Only HTTP(S) websites can be visited")
	}
	result, e := b.command("Page.navigate", map[string]any{"url": raw})
	if e != nil {
		return e
	}
	var nav struct {
		ErrorText string `json:"errorText"`
	}
	if json.Unmarshal(result, &nav) == nil && nav.ErrorText != "" {
		return errors.New("Navigation: " + nav.ErrorText)
	}
	return nil
}

// LoadDemo draws local synthetic content directly in Chromium. This avoids any
// website dependency and makes the learning example safe and reproducible.
func (b *Browser) LoadDemo(cooling bool) error {
	if _, e := b.command("Page.navigate", map[string]any{"url": "about:blank"}); e != nil {
		return e
	}
	title, body := "Demo Lab — Ready", `<h1>Demonstration Lab — READY</h1><p>This is synthetic local content, not a real faucet.</p><button>Claim daily reward</button>`
	if cooling {
		title, body = "Demo Lab — Cooling", `<h1>Demonstration Lab — COOLDOWN</h1><p>This is synthetic local content, not a real faucet.</p><p>Next claim in 12 minutes</p><button disabled>Claim daily reward</button>`
	}
	markup := `<!doctype html><html><head><meta charset="utf-8"><title>` + title + `</title><style>body{font:18px system-ui;background:#101d30;color:#f4f7fc;max-width:700px;margin:80px auto}button{background:#80dcc1;border:0;border-radius:12px;padding:16px;font-size:20px}</style></head><body>` + body + `</body></html>`
	js, _ := json.Marshal(markup)
	_, e := b.command("Runtime.evaluate", map[string]any{"expression": "document.open();document.write(" + string(js) + ");document.close();", "returnByValue": true})
	return e
}

func (b *Browser) Capture() (Observation, error) {
	const expr = `(()=>{const tidy=x=>String(x||'').trim().replace(/\s+/g,' ').slice(0,100);const els=[...document.querySelectorAll('button,a,[role="button"],input[type="submit"],input[type="button"]')].slice(0,180);const actions=els.map(e=>({label:tidy(e.innerText||e.value||e.getAttribute('aria-label')||e.title),disabled:!!(e.disabled||e.getAttribute('aria-disabled')==='true')})).filter(x=>x.label).slice(0,65);return {title:document.title||'',url:location.href,text:(document.body?.innerText||'').slice(0,12000),actions};})()`
	result, e := b.command("Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true, "awaitPromise": false})
	if e != nil {
		return Observation{}, e
	}
	var r struct {
		Result struct {
			Value       Observation `json:"value"`
			Description string      `json:"description"`
		} `json:"result"`
		ExceptionDetails any `json:"exceptionDetails"`
	}
	if e = json.Unmarshal(result, &r); e != nil {
		return Observation{}, e
	}
	if r.ExceptionDetails != nil {
		return Observation{}, errors.New("Browser observation script failed")
	}
	if r.Result.Value.URL == "" {
		return Observation{}, errors.New("Website not ready to inspect")
	}
	return r.Result.Value, nil
}

// Stop asks Chrome to shut down cleanly; its login profile stays on disk.
func (b *Browser) Stop() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.Port <= 0 {
		return
	}
	client := http.Client{Timeout: 2 * time.Second}
	r, e := client.Get(fmt.Sprintf("http://127.0.0.1:%d/json/version", b.Port))
	if e == nil {
		var v struct {
			WS string `json:"webSocketDebuggerUrl"`
		}
		_ = json.NewDecoder(r.Body).Decode(&v)
		r.Body.Close()
		if v.WS != "" {
			if ws, e := dialWS(v.WS); e == nil {
				msg, _ := json.Marshal(map[string]any{"id": 2, "method": "Browser.close"})
				_ = ws.send(msg)
				ws.conn.Close()
				time.Sleep(500 * time.Millisecond)
			}
		}
	}
	b.Port = 0
	b.Target = ""
}

// Tiny RFC6455 websocket client for Chromium DevTools Protocol; no external runtime/dependencies.
type tinyWS struct {
	conn net.Conn
	rd   *bufio.Reader
}

func dialWS(raw string) (*tinyWS, error) {
	u, e := url.Parse(raw)
	if e != nil {
		return nil, e
	}
	if u.Scheme != "ws" {
		return nil, errors.New("Unsupported Chrome debugger transport")
	}
	conn, e := net.DialTimeout("tcp", u.Host, 3*time.Second)
	if e != nil {
		return nil, e
	}
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	keyBytes := make([]byte, 16)
	if _, e = rand.Read(keyBytes); e != nil {
		conn.Close()
		return nil, e
	}
	key := base64.StdEncoding.EncodeToString(keyBytes)
	path := u.RequestURI()
	if path == "" {
		path = "/"
	}
	request := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: %s\r\n\r\n", path, u.Host, key)
	if _, e = io.WriteString(conn, request); e != nil {
		conn.Close()
		return nil, e
	}
	rd := bufio.NewReader(conn)
	response, e := http.ReadResponse(rd, &http.Request{Method: "GET"})
	if e != nil {
		conn.Close()
		return nil, e
	}
	if response.StatusCode != 101 {
		conn.Close()
		return nil, fmt.Errorf("Chrome WebSocket handshake returned %d", response.StatusCode)
	}
	magic := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	expected := base64.StdEncoding.EncodeToString(magic[:])
	if response.Header.Get("Sec-WebSocket-Accept") != expected {
		conn.Close()
		return nil, errors.New("Chrome WebSocket handshake invalid")
	}
	return &tinyWS{conn: conn, rd: rd}, nil
}
func (w *tinyWS) send(payload []byte) error { return w.frame(1, payload) }
func (w *tinyWS) frame(op byte, payload []byte) error {
	var out bytes.Buffer
	out.WriteByte(0x80 | op)
	n := len(payload)
	if n < 126 {
		out.WriteByte(0x80 | byte(n))
	} else if n < 65536 {
		out.WriteByte(0x80 | 126)
		binary.Write(&out, binary.BigEndian, uint16(n))
	} else {
		out.WriteByte(0x80 | 127)
		binary.Write(&out, binary.BigEndian, uint64(n))
	}
	mask := make([]byte, 4)
	if _, e := rand.Read(mask); e != nil {
		return e
	}
	out.Write(mask)
	for i, b := range payload {
		out.WriteByte(b ^ mask[i%4])
	}
	_, e := w.conn.Write(out.Bytes())
	return e
}
func (w *tinyWS) receive() ([]byte, error) {
	var whole []byte
	for {
		a, e := w.rd.ReadByte()
		if e != nil {
			return nil, e
		}
		b, e := w.rd.ReadByte()
		if e != nil {
			return nil, e
		}
		n := uint64(b & 0x7f)
		if n == 126 {
			var x uint16
			if e = binary.Read(w.rd, binary.BigEndian, &x); e != nil {
				return nil, e
			}
			n = uint64(x)
		}
		if n == 127 {
			if e = binary.Read(w.rd, binary.BigEndian, &n); e != nil {
				return nil, e
			}
		}
		if n > 32<<20 {
			return nil, errors.New("Chrome response too large")
		}
		mask := []byte(nil)
		if b&0x80 != 0 {
			mask = make([]byte, 4)
			if _, e = io.ReadFull(w.rd, mask); e != nil {
				return nil, e
			}
		}
		chunk := make([]byte, int(n))
		if _, e = io.ReadFull(w.rd, chunk); e != nil {
			return nil, e
		}
		if len(mask) > 0 {
			for i := range chunk {
				chunk[i] ^= mask[i%4]
			}
		}
		switch a & 0x0f {
		case 8:
			return nil, io.EOF
		case 9:
			if e = w.frame(10, chunk); e != nil {
				return nil, e
			}
			continue
		case 1, 2, 0:
			whole = append(whole, chunk...)
			if a&0x80 != 0 {
				return whole, nil
			}
		}
	}
}
