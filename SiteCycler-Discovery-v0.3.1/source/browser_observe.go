package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

type ProbePacket struct {
	Allowed    bool              `json:"allowed"`
	URL        string            `json:"url"`
	Title      string            `json:"title"`
	At         string            `json:"at"`
	Events     []json.RawMessage `json:"events"`
	Overflow   int               `json:"overflow"`
	Suppressed int               `json:"suppressed"`
	Snapshot   json.RawMessage   `json:"snapshot"`
}
type CaptureMask struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	W      float64 `json:"w"`
	H      float64 `json:"h"`
	Reason string  `json:"reason"`
}
type SnapshotSummary struct {
	HasPasswordField  bool          `json:"hasPasswordField"`
	HasRedactionRules bool          `json:"hasRedactionRules"`
	MaskRects         []CaptureMask `json:"maskRects"`
	Viewport          struct {
		Width  float64 `json:"width"`
		Height float64 `json:"height"`
	} `json:"viewport"`
}

func (b *Browser) commandTarget(t devTarget, method string, params any) (json.RawMessage, error) {
	ws, err := dialWS(t.WS)
	if err != nil {
		return nil, err
	}
	defer ws.conn.Close()
	msg, _ := json.Marshal(map[string]any{"id": 1, "method": method, "params": params})
	if err = ws.send(msg); err != nil {
		return nil, err
	}
	for i := 0; i < 80; i++ {
		raw, er := ws.receive()
		if er != nil {
			return nil, er
		}
		var reply struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &reply) != nil || reply.ID != 1 {
			continue
		}
		if reply.Error != nil {
			return nil, errors.New(reply.Error.Message)
		}
		return reply.Result, nil
	}
	return nil, errors.New("no Chrome response")
}
func (b *Browser) Probe(t devTarget, script string) (ProbePacket, error) {
	raw, e := b.commandTarget(t, "Runtime.evaluate", map[string]any{"expression": script, "returnByValue": true, "awaitPromise": false})
	if e != nil {
		return ProbePacket{}, e
	}
	var res struct {
		Result struct {
			Value ProbePacket `json:"value"`
		} `json:"result"`
		ExceptionDetails any `json:"exceptionDetails"`
	}
	if e = json.Unmarshal(raw, &res); e != nil {
		return ProbePacket{}, e
	}
	if res.ExceptionDetails != nil {
		return ProbePacket{}, errors.New("page observation script threw")
	}
	return res.Result.Value, nil
}
func (b *Browser) Shot(t devTarget) ([]byte, error) {
	raw, e := b.commandTarget(t, "Page.captureScreenshot", map[string]any{"format": "png", "captureBeyondViewport": false, "fromSurface": true})
	if e != nil {
		return nil, e
	}
	var x struct {
		Data string `json:"data"`
	}
	if e = json.Unmarshal(raw, &x); e != nil {
		return nil, e
	}
	if x.Data == "" {
		return nil, errors.New("empty screenshot")
	}
	return base64.StdEncoding.DecodeString(x.Data)
}
func (b *Browser) ObserveTargets() ([]devTarget, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.Port == 0 {
		return nil, nil
	}
	return b.targets()
}
func hostFrom(raw string) string {
	u, e := url.Parse(raw)
	if e != nil {
		return ""
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return ""
	}
	return strings.ToLower(u.Hostname())
}
func allowedHost(raw string, allowed map[string]bool, localPort int) bool {
	u, e := url.Parse(raw)
	if e != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if allowed[host] {
		return true
	}
	if strings.HasPrefix(host, "www.") && allowed[strings.TrimPrefix(host, "www.")] {
		return true
	}
	if host == "127.0.0.1" && u.Port() == fmt.Sprint(localPort) && strings.HasPrefix(u.Path, "/demo/") {
		return true
	}
	return false
}

// Keep a DevTools session attached so new-document observer injection happens
// before page interaction, rather than first appearing at the next 2s poll.
// Chrome may detach from this session; the polling fallback re-injects it.
func (b *Browser) KeepInjected(t devTarget, script string, done <-chan struct{}, ready chan<- bool, onEvent func(json.RawMessage)) error {
	ws, e := dialWS(t.WS)
	if e != nil {
		ready <- false
		return e
	}
	defer ws.conn.Close()
	ws.conn.SetDeadline(time.Time{})
	commands := []map[string]any{
		{"id": 1, "method": "Page.enable"},
		{"id": 2, "method": "Runtime.enable"},
		{"id": 3, "method": "Runtime.addBinding", "params": map[string]any{"name": "__SiteCyclerEvent"}},
		{"id": 4, "method": "Page.addScriptToEvaluateOnNewDocument", "params": map[string]any{"source": script}},
		{"id": 5, "method": "Runtime.evaluate", "params": map[string]any{"expression": script, "returnByValue": false}},
	}
	for _, c := range commands {
		raw, _ := json.Marshal(c)
		if e = ws.send(raw); e != nil {
			ready <- false
			return e
		}
	}
	go func() { <-done; ws.conn.Close() }()
	acknowledged := false
	for {
		raw, er := ws.receive()
		if er != nil {
			if !acknowledged {
				ready <- false
			}
			return er
		}
		if onEvent != nil {
			var streamed struct {
				Method string `json:"method"`
				Params struct {
					Name    string `json:"name"`
					Payload string `json:"payload"`
				} `json:"params"`
			}
			if json.Unmarshal(raw, &streamed) == nil && streamed.Method == "Runtime.bindingCalled" && streamed.Params.Name == "__SiteCyclerEvent" && json.Valid([]byte(streamed.Params.Payload)) {
				onEvent(json.RawMessage(streamed.Params.Payload))
			}
		}
		if !acknowledged {
			var response struct {
				ID    int             `json:"id"`
				Error json.RawMessage `json:"error"`
			}
			if json.Unmarshal(raw, &response) == nil && response.ID == 4 {
				ready <- len(response.Error) == 0
				acknowledged = true
			}
		}
	}
}
