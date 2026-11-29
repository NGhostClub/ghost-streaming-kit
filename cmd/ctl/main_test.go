package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type call struct {
	Method, Path, Auth, Body string
}

// ctlRun runs the CLI against a stub server that answers every request with reply.
func ctlRun(t *testing.T, code int, reply string, stdin string, args ...string) (calls []call, out, errOut string, rc int) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, call{r.Method, r.URL.Path, r.Header.Get("Authorization"), string(b)})
		w.WriteHeader(code)
		io.WriteString(w, reply)
	}))
	defer srv.Close()
	var so, se bytes.Buffer
	rc = run(append([]string{"-url", srv.URL, "-token", "cs_x"}, args...), strings.NewReader(stdin), &so, &se)
	return calls, so.String(), se.String(), rc
}

func TestStatusIsReadable(t *testing.T) {
	calls, out, _, rc := ctlRun(t, 200, `{"state":"playing","current":{"id":"1","title":"Film","duration_sec":5400},
		"position_sec":3725,"next":{"id":"2","title":"Next"},"queue":[{"title":"Q1"},{"title":"Q2"}]}`, "", "status")
	if rc != 0 || calls[0].Method != "GET" || calls[0].Path != "/status" || calls[0].Auth != "Bearer cs_x" {
		t.Fatalf("rc=%d calls=%+v", rc, calls)
	}
	for _, want := range []string{"state:   playing", "playing: Film  1:02:05 / 1:30:00", "next:    Next", "queue:   Q1, Q2"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestCommandsMapToRequests(t *testing.T) {
	for _, tc := range []struct {
		args         []string
		stdin        string
		method, path string
		body         string
	}{
		{[]string{"skip"}, "", "POST", "/skip", ""},
		{[]string{"queue"}, "", "GET", "/queue", ""},
		{[]string{"queue", "add", "films/a.mkv"}, "", "POST", "/queue", `{"item":"films/a.mkv"}`},
		{[]string{"playlist"}, "", "GET", "/playlist", ""},
		{[]string{"playlist", "set", "a.mkv", "b.mkv"}, "", "PUT", "/playlist", `{"items":["a.mkv","b.mkv"]}`},
		{[]string{"playlist", "set", "-"}, "a.mkv\n\n b.mkv \n", "PUT", "/playlist", `{"items":["a.mkv","b.mkv"]}`},
		{[]string{"credits", "start"}, "", "POST", "/credits", `{"kind":"start"}`},
		{[]string{"token", "list"}, "", "GET", "/tokens", ""},
		{[]string{"token", "create", "bot", "moderator"}, "", "POST", "/tokens", `{"name":"bot","role":"moderator"}`},
		{[]string{"token", "revoke", "bot"}, "", "DELETE", "/tokens/bot", ""},
	} {
		calls, _, errOut, rc := ctlRun(t, 200, `{"ok":true}`, tc.stdin, tc.args...)
		if rc != 0 || len(calls) != 1 {
			t.Errorf("%v: rc=%d calls=%d err=%s", tc.args, rc, len(calls), errOut)
			continue
		}
		c := calls[0]
		if c.Method != tc.method || c.Path != tc.path || (tc.body != "" && !jsonEqual(c.Body, tc.body)) {
			t.Errorf("%v: got %+v, want %s %s %s", tc.args, c, tc.method, tc.path, tc.body)
		}
	}
}

func jsonEqual(a, b string) bool {
	var x, y any
	return json.Unmarshal([]byte(a), &x) == nil && json.Unmarshal([]byte(b), &y) == nil && jsonString(x) == jsonString(y)
}

func jsonString(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestServerErrorsBecomeExitCode1(t *testing.T) {
	_, _, errOut, rc := ctlRun(t, 409, `{"error":"nothing is playing"}`, "", "skip")
	if rc != 1 || !strings.Contains(errOut, "nothing is playing (409)") {
		t.Fatalf("rc=%d err=%q", rc, errOut)
	}
}

func TestUsageErrors(t *testing.T) {
	var so, se bytes.Buffer
	if rc := run(nil, strings.NewReader(""), &so, &se); rc != 2 {
		t.Fatalf("no args: rc=%d", rc)
	}
	if rc := run([]string{"-url", "http://x", "frobnicate"}, strings.NewReader(""), &so, &se); rc != 1 || !strings.Contains(se.String(), "unknown command") {
		t.Fatalf("unknown command: rc=%d err=%q", rc, se.String())
	}
	if rc := run([]string{"status"}, strings.NewReader(""), &so, &se); rc != 2 {
		t.Fatalf("no socket or url: rc=%d", rc)
	}
}

func TestEventsPrintsEachDataLine(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "event: snapshot\ndata: {\"state\":\"slate\"}\n\n: keep-alive\n\nevent: state\ndata: {\"type\":\"state\"}\n\n")
	}))
	defer srv.Close()
	var so, se bytes.Buffer
	if rc := run([]string{"-url", srv.URL, "events"}, strings.NewReader(""), &so, &se); rc != 0 {
		t.Fatalf("rc=%d err=%s", rc, se.String())
	}
	if got := strings.TrimSpace(so.String()); got != "{\"state\":\"slate\"}\n{\"type\":\"state\"}" {
		t.Fatalf("output = %q", got)
	}
}

func TestExplicitURLBeatsSocketFromTheEnvironment(t *testing.T) {
	t.Setenv("CINEMA_SOCKET", "/nonexistent/control.sock")
	calls, _, errOut, rc := ctlRun(t, 200, `{"ok":true}`, "", "skip")
	if rc != 0 || len(calls) != 1 {
		t.Fatalf("rc=%d calls=%d err=%s: the -url flag must win over $CINEMA_SOCKET", rc, len(calls), errOut)
	}
}
