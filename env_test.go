//   Copyright 2026 Paul Borman
//
//   Licensed under the Apache License, Version 2.0 (the "License");
//   you may not use this file except in compliance with the License.
//   You may obtain a copy of the License at
//
//       http://www.apache.org/licenses/LICENSE-2.0
//
//   Unless required by applicable law or agreed to in writing, software
//   distributed under the License is distributed on an "AS IS" BASIS,
//   WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
//   See the License for the specific language governing permissions and
//   limitations under the License.

package main

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"io/ioutil"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCheckEnvPatterns(t *testing.T) {
	good := []string{"TERM", "LC_*", "*_PROXY", "X?", "[A-Z]*", `A\*`, "*"}
	if err := checkEnvPatterns(good); err != nil {
		t.Errorf("%q: %v", good, err)
	}
	if err := checkEnvPatterns(nil); err != nil {
		t.Errorf("no patterns: %v", err)
	}
	for _, bad := range []string{"", "[A-Z", "A[", `A\`, "[]"} {
		if err := checkEnvPatterns([]string{"TERM", bad}); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

func TestIsEnvName(t *testing.T) {
	for name, want := range map[string]bool{
		"TERM":   true,
		"a.b":    true,
		"":       false,
		"A=B":    false,
		"=":      false,
		"A\000B": false,
	} {
		if got := isEnvName(name); got != want {
			t.Errorf("isEnvName(%q) = %v, want %v", name, got, want)
		}
	}
}

// envHome makes a home directory for the test with an empty ~/.pty, forgets
// the env list of any earlier test, and returns a function that writes
// config.yaml.  Each write gives the file a later modification time than the
// one before, whatever the file system's clock can tell apart.
func envHome(t *testing.T) (write func(text string)) {
	t.Helper()
	t.Cleanup(withTempHome(t))
	forget := func() {
		clientEnv.mu.Lock()
		clientEnv.known = false
		clientEnv.patterns = nil
		clientEnv.mu.Unlock()
	}
	forget()
	t.Cleanup(forget)
	if err := os.MkdirAll(filepath.Dir(configPath()), 0700); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(-time.Hour)
	return func(text string) {
		t.Helper()
		if err := ioutil.WriteFile(configPath(), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		when = when.Add(time.Second)
		if err := os.Chtimes(configPath(), when, when); err != nil {
			t.Fatal(err)
		}
	}
}

// envConfig returns a config.yaml whose env list is patterns.
func envConfig(patterns ...string) string {
	text := "requests:\n  env:\n"
	for _, p := range patterns {
		text += fmt.Sprintf("    - %q\n", p)
	}
	return text
}

func TestEnvListLookup(t *testing.T) {
	write := envHome(t)
	write(envConfig("PTYTEST_TERM", "PTYTEST_LC_*", "PTYTEST_X?", "PTYTEST_BIG", "PTYTEST_NOT_SET"))
	t.Setenv("PTYTEST_TERM", "xterm")
	t.Setenv("PTYTEST_TERMINAL", "no")
	t.Setenv("PTYTEST_TER", "no")
	t.Setenv("PTYTEST_LC_ALL", "C")
	t.Setenv("PTYTEST_LC_", "")
	t.Setenv("PTYTEST_XY", "one")
	t.Setenv("PTYTEST_XYZ", "no")
	t.Setenv("PTYTEST_SECRET", "no")
	t.Setenv("PTYTEST_BIG", strings.Repeat("x", envValueLimit))
	os.Unsetenv("PTYTEST_NOT_SET")
	os.Unsetenv("PTYTEST_NOT_LISTED")

	var l envList
	check := func(name, status, value string) {
		t.Helper()
		gotStatus, gotValue := l.lookup(name)
		if gotStatus != status || gotValue != value {
			t.Errorf("%s: got %s %q, want %s %q", name, gotStatus, gotValue, status, value)
		}
	}
	check("PTYTEST_TERM", statusOK, "xterm")
	// A pattern matches the whole name.
	check("PTYTEST_TERMINAL", statusDenied, "")
	check("PTYTEST_TER", statusDenied, "")
	check("XPTYTEST_TERM", statusDenied, "")
	// As in the shell, * matches nothing as well as something.
	check("PTYTEST_LC_ALL", statusOK, "C")
	check("PTYTEST_LC_", statusOK, "")
	check("PTYTEST_XY", statusOK, "one")
	check("PTYTEST_XYZ", statusDenied, "")
	check("PTYTEST_SECRET", statusDenied, "")
	// Names are matched as they are spelled.
	check("ptytest_term", statusDenied, "")
	check("PTYTEST_NOT_SET", statusUnset, "")
	// Denied does not tell whether the variable is set.
	check("PTYTEST_NOT_LISTED", statusDenied, "")
	check("", statusDenied, "")
	check("PTYTEST_TERM=x", statusDenied, "")
	check("PTYTEST_BIG", statusOK, strings.Repeat("x", envValueLimit))
	t.Setenv("PTYTEST_BIG", strings.Repeat("x", envValueLimit+1))
	check("PTYTEST_BIG", statusDenied, "")
}

// TestEnvListRefresh changes config.yaml under a client and checks that each
// change takes effect at the next lookup.
func TestEnvListRefresh(t *testing.T) {
	write := envHome(t)
	t.Setenv("PTYTEST_A", "a")
	t.Setenv("PTYTEST_B", "b")
	var l envList
	check := func(what string, a, b bool) {
		t.Helper()
		for name, want := range map[string]bool{"PTYTEST_A": a, "PTYTEST_B": b} {
			status, _ := l.lookup(name)
			if got := status == statusOK; got != want {
				t.Errorf("%s: %s is %s", what, name, status)
			}
		}
	}

	check("no file", false, false)
	write(envConfig("PTYTEST_A"))
	check("the file appears", true, false)
	write(envConfig("PTYTEST_B"))
	check("same size, later time", false, true)
	write(envConfig("PTYTEST_A", "PTYTEST_B"))
	check("a name added", true, true)

	// Mistakes leave nothing given out, and mending them puts it back.
	write("requests:\n  env:\n    - PTYTEST_A\n  - PTYTEST_B\n")
	check("bad YAML", false, false)
	write(envConfig("PTYTEST_A"))
	check("mended", true, false)
	write(envConfig("PTYTEST_A", "[A-Z"))
	check("a bad pattern", false, false)
	write("requests:\n  env: PTYTEST_A\n")
	check("not a list", false, false)
	// The rest of the file is not this client's to complain about.
	write("forward: 7\nsequences: no\n" + envConfig("PTYTEST_B"))
	check("the rest of the file is wrong", false, true)
	write("forward:\n  - PTYTEST_A\n")
	check("no env list", false, false)

	// A file that is put in place of the old one, as editors do, with
	// the size and time of the old one, is still a different file.
	write(envConfig("PTYTEST_A"))
	check("before the file is replaced", true, false)
	fi, err := os.Stat(configPath())
	if err != nil {
		t.Fatal(err)
	}
	tmp := configPath() + ".new"
	if err := ioutil.WriteFile(tmp, []byte(envConfig("PTYTEST_B")), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(tmp, fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, configPath()); err != nil {
		t.Fatal(err)
	}
	if now, err := os.Stat(configPath()); err != nil || now.Size() != fi.Size() || !now.ModTime().Equal(fi.ModTime()) {
		t.Fatalf("the new file is not the size and time of the old: %v", err)
	}
	check("replaced by a file of the same size and time", false, true)

	if err := os.Remove(configPath()); err != nil {
		t.Fatal(err)
	}
	check("the file is gone", false, false)

	// A file that has not changed is not read again: the list set here
	// is not the one in the file, and it stays.
	write(envConfig("PTYTEST_A"))
	stamp, err := stampFile(configPath())
	if err != nil {
		t.Fatal(err)
	}
	l.set(stamp, []string{"PTYTEST_B"})
	check("unchanged", false, true)
}

// An envClient is a client of a shell, as a pty built at some protocol
// version would be, whose answers to askEnvMessage the test gives.
type envClient struct {
	t     *testing.T
	w     *MessengerWriter
	conn  net.Conn
	asked chan string // the payload of each askEnvMessage
	acks  chan struct{}
	kinds kindRecorder
}

// attachEnvClient attaches a client at protocol version version to s.  A
// version of 0 is a client from before versions, which never sends one.
func attachEnvClient(t *testing.T, s *Shell, name string, version int) *envClient {
	t.Helper()
	server, client := net.Pipe()
	go s.attach(server)
	ec := &envClient{
		t:     t,
		w:     NewMessengerWriter(client),
		conn:  client,
		asked: make(chan string, 10),
		acks:  make(chan struct{}, 10),
	}
	versions := make(chan struct{}, 1)
	r := NewMessengerReader(client, func(kind messageKind, msg []byte) {
		ec.kinds.add(kind)
		switch kind {
		case versionMessage:
			versions <- struct{}{}
		case askEnvMessage:
			ec.asked <- string(msg)
		case ackMessage:
			ec.acks <- struct{}{}
		}
	})
	go io.Copy(io.Discard, r)
	t.Cleanup(func() { client.Close() })
	select {
	case <-versions:
	case <-time.After(5 * time.Second):
		t.Fatal("no version from the server")
	}
	if version > 0 {
		ec.w.Sendf(versionMessage, "%d", version)
	}
	ec.w.Sendf(ttynameMessage, "%d:%s", 1, name)
	ec.sync()
	return ec
}

// sync waits for the server to have handled everything ec has sent.
func (ec *envClient) sync() {
	ec.t.Helper()
	ec.w.Send(pingMessage, []byte("sync"))
	select {
	case <-ec.acks:
	case <-time.After(5 * time.Second):
		ec.t.Fatal("no ack from the server")
	}
}

// question waits for an askEnvMessage and returns its ID and name.
func (ec *envClient) question() (id, name string) {
	ec.t.Helper()
	select {
	case msg := <-ec.asked:
		id, name, _ = strings.Cut(msg, "\000")
		return id, name
	case <-time.After(5 * time.Second):
		ec.t.Fatal("the client was not asked")
	}
	return "", ""
}

func (ec *envClient) answer(id, status, value string) {
	ec.w.Send(envMessage, []byte(id+"\000"+status+"\000"+value))
}

// client returns the server's Client that was given name.
func (rs *requestShell) client(name string) *Client {
	rs.t.Helper()
	defer rs.mu.Lock("test")()
	for c := range rs.clients {
		if c.Name() == name {
			return c
		}
	}
	rs.t.Fatalf("no client named %s", name)
	return nil
}

func envRequestBytes(name string) string {
	return "\033]7717;pty;client;env;" + name + "\007\033[c"
}

func envReply(status, value string) string {
	return "\033]7717;pty;client;env;" + status + ";" + base64.StdEncoding.EncodeToString([]byte(value)) + "\007"
}

// withEnvTimeout sets how long the server waits for a client's answer.
func withEnvTimeout(t *testing.T, d time.Duration) {
	old := envAnswerTimeout.Swap(int64(d))
	t.Cleanup(func() { envAnswerTimeout.Store(old) })
}

// TestShellRequestEnv is the whole path: a program's request, the server, a
// client that is the code a real one runs (readServer), its config.yaml and
// its environment.
func TestShellRequestEnv(t *testing.T) {
	rs := newRequestShell(t)
	write := envHome(t)
	write(envConfig("PTYTEST_A", "PTYTEST_NOT_SET"))
	t.Setenv("PTYTEST_A", "value of a")
	t.Setenv("PTYTEST_B", "value of b")
	os.Unsetenv("PTYTEST_NOT_SET")

	rs.write(envRequestBytes("PTYTEST_A"))
	rs.expect(envReply(statusNoClient, ""))

	server, client := net.Pipe()
	defer client.Close()
	go rs.attach(server)
	tc := startTestClient(t, client, rs.session)
	tc.sync(t)
	rs.write(envRequestBytes("PTYTEST_A"))
	rs.expect(envReply(statusNoPrimary, ""))

	rs.Take(rs.client("test-tty"), false)
	rs.write(envRequestBytes("PTYTEST_A"))
	rs.expect(envReply(statusOK, "value of a"))
	rs.write(envRequestBytes("PTYTEST_NOT_SET"))
	rs.expect(envReply(statusUnset, ""))
	rs.write(envRequestBytes("PTYTEST_B"))
	rs.expect(envReply(statusDenied, ""))

	// The list is read again when the file changes, without the client
	// attaching again.
	write(envConfig("PTYTEST_?"))
	rs.write(envRequestBytes("PTYTEST_B"))
	rs.expect(envReply(statusOK, "value of b"))
	write("requests:\n  env: [\n")
	rs.write(envRequestBytes("PTYTEST_B"))
	rs.expect(envReply(statusDenied, ""))
	write(envConfig("PTYTEST_A"))

	// A request with no name, or one that cannot be a name, is bad, and
	// the reply says which request it was.
	rs.write("\033]7717;pty;client;env\007\033[c")
	rs.expect(envReply(statusBad, ""))
	rs.write(envRequestBytes(""))
	rs.expect(envReply(statusBad, ""))
	rs.write(envRequestBytes("PTYTEST_A=1"))
	rs.expect(envReply(statusBad, ""))

	// Replies come in the order the requests were made, though the
	// second and fourth need nothing from the client.
	rs.write(envRequestBytes("PTYTEST_A") + aytBEL + "\033[c" + envRequestBytes("PTYTEST_B") + aytBEL + "\033[c")
	rs.expect(envReply(statusOK, "value of a") + aytReplyBEL + envReply(statusDenied, "") + aytReplyBEL)

	// A forwarded variable's value is the forwarder's socket, which the
	// server knows; the client is not asked and its list does not matter.
	forwardersMu.Lock()
	forwarders["PTYTEST_SOCK"] = &forwarder{socket: "/the/forwarder"}
	forwardersMu.Unlock()
	t.Cleanup(func() {
		forwardersMu.Lock()
		delete(forwarders, "PTYTEST_SOCK")
		forwardersMu.Unlock()
	})
	t.Setenv("PTYTEST_SOCK", "/the/client's")
	rs.write(envRequestBytes("PTYTEST_SOCK"))
	rs.expect(envReply(statusOK, "/the/forwarder"))

	if out := tc.output(); strings.Contains(out, "Got message") || strings.Contains(out, "UNSUPPORTED") {
		t.Errorf("client output %q", out)
	}
	rs.exit()
	if got := rs.record(); got != "" {
		t.Errorf("recorded %q", got)
	}
}

// A client from before versionEnv is not asked, and the program is told at
// once that there is no answer.
func TestShellRequestEnvOldClient(t *testing.T) {
	for _, version := range []int{0, versionEnv - 1} {
		rs := newRequestShell(t)
		withEnvTimeout(t, time.Hour)
		ec := attachEnvClient(t, rs.Shell, "old", version)
		rs.Take(rs.client("old"), false)
		rs.write(envRequestBytes("PTYTEST_A"))
		rs.expect(envReply(statusNoAnswer, ""))
		ec.sync()
		for _, k := range ec.kinds.list() {
			if k == askEnvMessage {
				t.Errorf("a client at version %d was sent %v", version, k)
			}
		}
		// The rest still works for it.
		rs.write(aytBEL + "\033[c")
		rs.expect(aytReplyBEL)
		rs.exit()
	}
}

// TestShellRequestEnvAnswers gives the client's answers by hand: one that
// never comes, one that comes late, and one from a client that was not
// asked.
func TestShellRequestEnvAnswers(t *testing.T) {
	rs := newRequestShell(t)
	const timeout = 100 * time.Millisecond
	withEnvTimeout(t, timeout)
	ec := attachEnvClient(t, rs.Shell, "asked", protocolVersion)
	other := attachEnvClient(t, rs.Shell, "other", protocolVersion)
	rs.Take(rs.client("asked"), false)

	// No answer: the program is told so, and what was asked behind it is
	// then answered.
	start := time.Now()
	rs.write(envRequestBytes("PTYTEST_A") + aytBEL + "\033[c")
	rs.expect(envReply(statusNoAnswer, "") + aytReplyBEL)
	if d := time.Since(start); d < timeout {
		t.Errorf("gave up on the client after %v, before %v", d, timeout)
	}
	id1, name := ec.question()
	if name != "PTYTEST_A" {
		t.Errorf("the client was asked for %q", name)
	}

	// The answer to that, coming late, is not the answer to the next
	// request; nor is an answer from a client that was not asked.
	withEnvTimeout(t, time.Hour)
	ec.answer(id1, statusOK, "late")
	ec.sync()
	rs.write(envRequestBytes("PTYTEST_B"))
	id2, name := ec.question()
	if name != "PTYTEST_B" || id2 == id1 {
		t.Errorf("the client was asked for %q with ID %s after ID %s", name, id2, id1)
	}
	ec.answer(id1, statusOK, "late again")
	ec.sync()
	other.answer(id2, statusOK, "from another client")
	other.sync()
	ec.answer("x"+id2, statusOK, "no such ID")
	ec.answer(id2, "NOT A STATUS", "")
	ec.w.Send(envMessage, []byte(id2))
	ec.sync()
	ec.answer(id2, statusOK, "right")
	rs.expect(envReply(statusOK, "right"))

	// Only the first answer counts, and only an ok answer has a value.
	ec.answer(id2, statusOK, "twice")
	ec.sync()
	rs.write(envRequestBytes("PTYTEST_C"))
	id3, _ := ec.question()
	ec.answer(id3, statusUnset, "a value that is not wanted")
	rs.expect(envReply(statusUnset, ""))

	// A status this server has never heard of is passed on.
	rs.write(envRequestBytes("PTYTEST_C"))
	id4, _ := ec.question()
	ec.answer(id4, "later", "")
	rs.expect(envReply("later", ""))

	if len(other.asked) != 0 {
		t.Errorf("a client that is not primary was asked for %q", <-other.asked)
	}

	// The client goes away while it is being asked.
	rs.write(envRequestBytes("PTYTEST_D") + aytBEL + "\033[c")
	ec.question()
	ec.conn.Close()
	rs.expect(envReply(statusNoAnswer, "") + aytReplyBEL)
	rs.exit()
}

// The shell ends while a client is being asked: nothing is left waiting.
func TestShellRequestEnvExit(t *testing.T) {
	rs := newRequestShell(t)
	withEnvTimeout(t, time.Hour)
	ec := attachEnvClient(t, rs.Shell, "asked", protocolVersion)
	rs.Take(rs.client("asked"), false)
	rs.write(envRequestBytes("PTYTEST_A"))
	ec.question()
	rs.exit()
}

// The client's side alone: what it sends for what it is sent.
func TestAnswerEnv(t *testing.T) {
	write := envHome(t)
	write(envConfig("PTYTEST_A"))
	t.Setenv("PTYTEST_A", "a;b c")
	t.Setenv("PTYTEST_B", "b")
	for _, tt := range []struct{ ask, want string }{
		{"17\000PTYTEST_A", "17\000ok\000a;b c"},
		{"18\000PTYTEST_B", "18\000denied\000"},
		{"19\000", "19\000denied\000"},
		{"no name", ""},
	} {
		var buf bytes.Buffer
		answerEnv(NewMessengerWriter(&buf), []byte(tt.ask))
		var got []string
		io.Copy(io.Discard, NewMessengerReader(&buf, func(kind messageKind, msg []byte) {
			got = append(got, fmt.Sprintf("%v %s", kind, msg))
		}))
		want := []string{"envMessage " + tt.want}
		if tt.want == "" {
			want = nil
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%q: client sent %q, want %q", tt.ask, got, want)
		}
	}
}
