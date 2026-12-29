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
	"math/rand"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	aytBEL      = "\033]7717;pty;server;ayt\007"
	aytST       = "\033]7717;pty;server;ayt\033\\"
	aytReplyBEL = "\033]7717;pty;server;ayt;ok;\007"
	aytReplyST  = "\033]7717;pty;server;ayt;ok;\033\\"
	badReply    = "\033]7717;pty;;;bad;\007"
)

// filterRequests runs chunks through one requestFilter and returns what was
// passed on, what was still held at the end, and the requests.
func filterRequests(chunks ...string) (out, held string, reqs []ptyRequest) {
	var f requestFilter
	for _, c := range chunks {
		out += string(f.Filter([]byte(c), func(r ptyRequest) { reqs = append(reqs, r) }))
	}
	return out, string(f.Flush()), reqs
}

func TestRequestFilter(t *testing.T) {
	bel := ptyRequest{"server", "ayt", "", "\007"}
	st := ptyRequest{"server", "ayt", "", "\033\\"}
	bad := ptyRequest{term: "\007"}
	name32 := strings.Repeat("a", 32)
	for _, tt := range []struct {
		name string
		in   string
		out  string
		reqs []ptyRequest
	}{
		{"plain", "hello", "hello", nil},
		{"BEL", "ab" + aytBEL + "\033[ccd", "abcd", []ptyRequest{bel}},
		{"ST", "ab" + aytST + "\033[ccd", "abcd", []ptyRequest{st}},
		{"several", "a" + aytBEL + "\033[c" + aytST + "\033[cb\033[1m" + aytBEL + "\033[cc", "ab\033[1mc", []ptyRequest{bel, st, bel}},
		{"second DA is not ours", aytBEL + "\033[c\033[c", "\033[c", []ptyRequest{bel}},
		{"arg", "\033]7717;pty;server;ayt;x;Y z\007\033[c", "", []ptyRequest{{"server", "ayt", "x;Y z", "\007"}}},
		{"empty arg", "\033]7717;pty;server;ayt;\007\033[c", "", []ptyRequest{bel}},
		{"longest tokens", "\033]7717;pty;" + name32 + ";" + name32 + "\007\033[c", "", []ptyRequest{{name32, name32, "", "\007"}}},
		{"ESC before", "\033" + aytBEL + "\033[c", "\033", []ptyRequest{bel}},
		{"false start before", "\033]7717;p" + aytBEL + "\033[c", "\033]7717;p", []ptyRequest{bel}},

		{"no DA", "a" + aytBEL + "b", "ab", nil},
		{"no DA, ST", "a" + aytST + "b", "ab", nil},
		{"no DA, end", "a" + aytBEL, "a", nil},
		{"no DA, CSI", aytBEL + "\033[31mred", "\033[31mred", nil},
		{"no DA, ESC 7", aytBEL + "\0337x", "\0337x", nil},
		{"no DA, ESC ESC", aytBEL + "\033\033[c", "\033\033[c", nil},
		{"no DA, ESC [ ESC", aytBEL + "\033[\033[c", "\033[\033[c", nil},
		{"DA spelled 0c", aytBEL + "\033[0c", "\033[0c", nil},
		{"DA not next", aytBEL + "\r\033[c", "\r\033[c", nil},
		{"no DA, then a request", aytBEL + aytST + "\033[c", "", []ptyRequest{st}},
		{"no DA, ESC [, then a request", aytBEL + "\033[" + aytST + "\033[c", "\033[", []ptyRequest{st}},
		{"no DA, other OSC", aytBEL + "\033]0;t\007", "\033]0;t\007", nil},
		{"a reply", aytReplyBEL + "$ ", "$ ", nil},

		{"ropen", "a\033]7717;ropen\007\033[cb", "a\033]7717;ropen\007\033[cb", nil},
		{"ptyfoo", "\033]7717;ptyfoo;ayt\007\033[c", "\033]7717;ptyfoo;ayt\007\033[c", nil},
		{"pty in capitals", "\033]7717;PTY;server;ayt\007\033[c", "\033]7717;PTY;server;ayt\007\033[c", nil},
		{"title", "\033]0;7717;pty\007", "\033]0;7717;pty\007", nil},
		{"C1 OSC", "\2357717;pty;server;ayt\007\033[c", "\2357717;pty;server;ayt\007\033[c", nil},
		{"C1 ST does not end it", "\033]7717;pty;server;ayt;\234\007\033[c", "", []ptyRequest{{"server", "ayt", "\234", "\007"}}},

		{"bad: nothing", "\033]7717;pty\007\033[c", "", []ptyRequest{bad}},
		{"bad: nothing, ST", "\033]7717;pty\033\\\033[c", "", []ptyRequest{{term: "\033\\"}}},
		{"bad: empty subject", "\033]7717;pty;\007\033[c", "", []ptyRequest{bad}},
		{"bad: no name", "\033]7717;pty;server\007\033[c", "", []ptyRequest{bad}},
		{"bad: empty name", "\033]7717;pty;server;\007\033[c", "", []ptyRequest{bad}},
		{"bad: empty subject with name", "\033]7717;pty;;ayt\007\033[c", "", []ptyRequest{bad}},
		{"bad: capital", "\033]7717;pty;server;Ayt\007\033[c", "", []ptyRequest{bad}},
		{"bad: newline", "\033]7717;pty;server;ayt\n\007\033[c", "", []ptyRequest{bad}},
		{"bad: long subject", "\033]7717;pty;" + name32 + "a;ayt\007\033[c", "", []ptyRequest{bad}},
		{"bad: long name", "\033]7717;pty;server;" + name32 + "a\007\033[c", "", []ptyRequest{bad}},
		{"bad, no DA", "\033]7717;pty;server\007x", "x", nil},

		{"aborted by CAN", "\033]7717;pty;server;ayt\030\033[c", "\033]7717;pty;server;ayt\030\033[c", nil},
		{"aborted by SUB", "\033]7717;pty;server;ayt\032\033[c", "\033]7717;pty;server;ayt\032\033[c", nil},
		{"aborted by CSI", "\033]7717;pty;server;ayt\033[c", "\033]7717;pty;server;ayt\033[c", nil},
		{"aborted at once", "\033]7717;pty\030x", "\033]7717;pty\030x", nil},
		{"aborted by a request", "\033]7717;pty;ser" + aytBEL + "\033[c", "\033]7717;pty;ser", []ptyRequest{bel}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			check := func(what string, chunks ...string) {
				t.Helper()
				out, held, reqs := filterRequests(chunks...)
				if out+held != tt.out || fmt.Sprintf("%q", reqs) != fmt.Sprintf("%q", tt.reqs) {
					t.Errorf("%s: passed %q, requests %q\nwant %q, %q", what, out+held, reqs, tt.out, tt.reqs)
				}
			}
			check("whole", tt.in)
			for i := 1; i < len(tt.in); i++ {
				check(fmt.Sprintf("split at %d", i), tt.in[:i], tt.in[i:])
			}
			check("byte at a time", split1(tt.in)...)
		})
	}
}

// TestRequestFilterHold checks what is held at the end of a read, and that
// everything else is passed on at once.
func TestRequestFilterHold(t *testing.T) {
	for _, tt := range []struct {
		in, out, held string
	}{
		{"abc", "abc", ""},
		{"abc\033", "abc", "\033"},
		{"abc\033[", "abc\033[", ""},
		{"abc\033]", "abc", "\033]"},
		{"abc\033]77", "abc", "\033]77"},
		{"abc\033]78", "abc\033]78", ""},
		{"abc\033]7717;pty", "abc", "\033]7717;pty"},
		{"abc\033]7717;ptyx", "abc\033]7717;ptyx", ""},
		{"abc\033]7717;pty;se", "abc", ""}, // never ended, so dropped
		{aytBEL, "", ""},
		{aytBEL + "\033", "", "\033"},
		{aytBEL + "\033[", "", "\033["},
		{aytBEL + "\033[3", "\033[3", ""},
	} {
		out, held, reqs := filterRequests(tt.in)
		if out != tt.out || held != tt.held || reqs != nil {
			t.Errorf("%q: passed %q, held %q, requests %q; want %q, %q and none", tt.in, out, held, reqs, tt.out, tt.held)
		}
	}
}

// TestRequestFilterRandom checks that how the output is divided into reads
// makes no difference, on random mixtures of pieces of requests.
func TestRequestFilterRandom(t *testing.T) {
	pieces := []string{"\033", "[", "c", "]", "\\", "\007", "\030", "x", ";", "7717", "\033[c",
		requestIntro, ";server;ayt", "\033]7717;", "pty", aytBEL, aytST}
	rnd := rand.New(rand.NewSource(1))
	for n := 0; n < 20000; n++ {
		var in string
		for i := rnd.Intn(12); i >= 0; i-- {
			in += pieces[rnd.Intn(len(pieces))]
		}
		out, held, reqs := filterRequests(in)
		want := fmt.Sprintf("%q %q", out+held, reqs)
		var chunks []string
		for rest := in; rest != ""; {
			i := 1 + rnd.Intn(len(rest))
			chunks = append(chunks, rest[:i])
			rest = rest[i:]
		}
		out, held, reqs = filterRequests(chunks...)
		if got := fmt.Sprintf("%q %q", out+held, reqs); got != want {
			t.Fatalf("%q: got %s, want %s", chunks, got, want)
		}
	}
}

func TestRequestFilterLimit(t *testing.T) {
	const start = ";server;ayt;"
	arg := strings.Repeat("x", requestLimit-len(start))
	out, held, reqs := filterRequests("1" + requestIntro + start + arg + "\007\033[c2")
	if out+held != "12" || len(reqs) != 1 || reqs[0].arg != arg {
		t.Errorf("at the limit: passed %q, %d requests", out+held, len(reqs))
	}
	for _, tt := range []struct{ name, end, out string }{
		{"with DA", "\007\033[c", ""},
		{"ST with DA", "\033\\\033[c", ""},
		{"without DA", "\007\033[m", "\033[m"},
		{"aborted by CAN", "\030", ""},
		{"aborted by CSI", "\033[m", "\033[m"},
	} {
		out, held, reqs := filterRequests("1" + requestIntro + start + arg + "y" + tt.end + "2" + aytBEL + "\033[c3")
		if want := "1" + tt.out + "23"; out+held != want || len(reqs) != 1 || reqs[0].name != "ayt" || reqs[0].arg != "" {
			t.Errorf("too long, %s: passed %q, requests %q; want %q and one ayt", tt.name, out+held, reqs, want)
		}
	}

	// One that never ends does not make the filter grow.
	var f requestFilter
	none := func(ptyRequest) { t.Error("an unterminated request was reported") }
	f.Filter([]byte(requestIntro+start), none)
	chunk := bytes.Repeat([]byte{'x'}, 1000)
	for i := 0; i < 100; i++ {
		if out := f.Filter(chunk, none); len(out) != 0 {
			t.Fatalf("passed on %q", out)
		}
		if cap(f.body) > 2*requestLimit {
			t.Fatalf("after %d bytes the filter holds %d", (i+1)*len(chunk), cap(f.body))
		}
	}
}

// A requestShell is a Shell whose pty is one end of a socket pair.  The test
// is the program, at the other end.
type requestShell struct {
	*Shell
	t       *testing.T
	program *os.File
	in      string        // what has been read of the program's input
	ended   chan struct{} // closed when runReplies returns
}

func newRequestShell(t *testing.T) *requestShell {
	t.Helper()
	s := newAnswerShell(t)
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, fd := range fds {
		// So that deadlines work and Close interrupts a Read.
		if err := syscall.SetNonblock(fd, true); err != nil {
			t.Fatal(err)
		}
	}
	s.pty = os.NewFile(uintptr(fds[0]), "pty")
	rs := &requestShell{
		Shell:   s,
		t:       t,
		program: os.NewFile(uintptr(fds[1]), "program"),
		ended:   make(chan struct{}),
	}
	go func() {
		s.runReplies()
		close(rs.ended)
	}()
	go s.runout()
	t.Cleanup(func() {
		rs.exit()
		s.pty.Close()
	})
	return rs
}

// write writes out as the program's output.
func (rs *requestShell) write(out string) {
	rs.t.Helper()
	rs.program.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if _, err := rs.program.WriteString(out); err != nil {
		rs.t.Fatalf("writing output: %v", err)
	}
}

// expect reads the program's input until it has got want, and checks that it
// is exactly that.
func (rs *requestShell) expect(want string) {
	rs.t.Helper()
	rs.program.SetReadDeadline(time.Now().Add(5 * time.Second))
	var buf [1024]byte
	for len(rs.in) < len(want) {
		n, err := rs.program.Read(buf[:])
		rs.in += string(buf[:n])
		if err != nil {
			rs.t.Fatalf("program read %q, want %q: %v", rs.in, want, err)
		}
	}
	if rs.in != want {
		rs.t.Fatalf("program read %q, want %q", rs.in, want)
	}
	rs.in = ""
}

// exit ends the program and waits for the shell to be done with it.
func (rs *requestShell) exit() {
	rs.t.Helper()
	rs.program.Close()
	for _, ch := range []chan struct{}{rs.done, rs.ended} {
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			rs.t.Fatal("the shell's goroutines did not end with the program")
		}
	}
}

func (rs *requestShell) record() string {
	defer rs.mu.Lock("test")()
	return string(rs.eb.normal)
}

func TestShellRequestNoClient(t *testing.T) {
	rs := newRequestShell(t)
	rs.write("a" + aytBEL + "\033[cb")
	rs.expect(aytReplyBEL)
	rs.write(aytST[:9])
	rs.write(aytST[9:] + "\033")
	rs.write("[cc")
	rs.expect(aytReplyST)

	// Several at once are answered in order.
	rs.write("\033]7717;pty;server;nope;arg\007\033[c" +
		"\033]7717;pty;nope;ayt\007\033[c" +
		"\033]7717;pty;client;name\033\\\033[c" +
		"\033]7717;pty;Server;ayt\007\033[c" +
		aytBEL + "\033[c")
	rs.expect("\033]7717;pty;server;nope;unknown;\007" +
		"\033]7717;pty;nope;ayt;unknown;\007" +
		"\033]7717;pty;client;name;unknown;\033\\" +
		badReply +
		aytReplyBEL)

	rs.exit()
	if got := rs.record(); got != "abc" {
		t.Errorf("recorded %q, want \"abc\"", got)
	}
}

// TestShellRequestVersion checks that server;version is answered with this
// process's build, as it was when the process started.
func TestShellRequestVersion(t *testing.T) {
	if !strings.HasPrefix(thisBuild, "pty ") || !strings.Contains(thisBuild, "\n  protocol  ") {
		t.Fatalf("thisBuild is %q", thisBuild)
	}
	rs := newRequestShell(t)
	rs.write("\033]7717;pty;server;version\007\033[c")
	rs.expect("\033]7717;pty;server;version;ok;" + base64.StdEncoding.EncodeToString([]byte(thisBuild)) + "\007")

	// An argument changes nothing.
	rs.write("\033]7717;pty;server;version;full\033\\\033[c")
	rs.expect("\033]7717;pty;server;version;ok;" + base64.StdEncoding.EncodeToString([]byte(thisBuild)) + "\033\\")
}

func TestShellRequestClients(t *testing.T) {
	rs := newRequestShell(t)
	bufs := []*closeBuffer{{}, {}}
	var clients []*Client
	for _, b := range bufs {
		c := NewClient(b)
		clients = append(clients, c)
		rs.Attach(c)
	}
	rs.Take(clients[0], false)
	rs.write("a" + aytBEL + "\033[cb")
	rs.expect(aytReplyBEL)

	unlock := rs.mu.Lock("test")
	if rs.primary != clients[0] {
		t.Error("the reply changed the primary client")
	}
	if len(rs.waits) != 0 {
		t.Errorf("the request left the terminals' answers expected: %q", waitKeys(rs.Shell))
	}
	unlock()

	// A client that attaches later is not sent the request either.
	late := &closeBuffer{}
	bufs = append(bufs, late)
	rs.Attach(NewClient(late))

	// A DA of the program's own still goes to the terminals.
	rs.write("\033[c" + aytBEL + "\033[c")
	rs.expect(aytReplyBEL)

	rs.exit()
	got := waitClosed(t, bufs)
	for i, want := range []string{cls + "ab\033[c", cls + "ab\033[c", cls + "ab\033[c"} {
		if got[i] != want {
			t.Errorf("client %d got %q, want %q", i, got[i], want)
		}
	}
	if got := rs.record(); got != "ab" {
		t.Errorf("recorded %q, want \"ab\"", got)
	}
}

func TestShellRequestName(t *testing.T) {
	rs := newRequestShell(t)
	if rs.session.Name == "" {
		t.Fatal("the test's session has no name")
	}
	rs.write("\033]7717;pty;server;name\033\\\033[c")
	rs.expect("\033]7717;pty;server;name;ok;" + base64.StdEncoding.EncodeToString([]byte(rs.session.Name)) + "\033\\")
}

// TestShellRequestClientVersion asks which build the primary client is.  The
// answer is the one that client sent, not the server's own and not another
// client's, and a client from before buildMessage has none.
func TestShellRequestClientVersion(t *testing.T) {
	rs := newRequestShell(t)
	const req = "\033]7717;pty;client;version\007\033[c"
	reply := func(status, payload string) string {
		return "\033]7717;pty;client;version;" + status + ";" + base64.StdEncoding.EncodeToString([]byte(payload)) + "\007"
	}
	rs.write(req)
	rs.expect(reply(statusNoClient, ""))

	old := attachEnvClient(t, rs.Shell, "old", versionBuild-1)
	one := attachEnvClient(t, rs.Shell, "one", protocolVersion)
	one.w.Send(buildMessage, []byte("the build of one\n"))
	one.sync()
	two := attachEnvClient(t, rs.Shell, "two", protocolVersion)
	two.w.Send(buildMessage, []byte("the build of two\n"))
	two.sync()
	rs.write(req)
	rs.expect(reply(statusNoPrimary, ""))

	rs.Take(rs.client("one"), false)
	rs.write(req)
	rs.expect(reply(statusOK, "the build of one\n"))
	rs.Take(rs.client("two"), false)
	rs.write(req)
	rs.expect(reply(statusOK, "the build of two\n"))
	rs.Take(rs.client("old"), false)
	rs.write(req)
	rs.expect(reply(statusNoAnswer, ""))
	old.sync()

	// The code a real client runs sends this process's build.
	server, client := net.Pipe()
	defer client.Close()
	go rs.attach(server)
	tc := startTestClient(t, client, rs.session)
	tc.sync(t)
	rs.Take(rs.client("test-tty"), false)
	rs.write(req)
	rs.expect(reply(statusOK, thisBuild))
	rs.exit()
}

// TestShellRequestClientCount asks how many clients are attached as they come
// and go.  A client need not be primary to be counted.
func TestShellRequestClientCount(t *testing.T) {
	rs := newRequestShell(t)
	const req = "\033]7717;pty;server;clients\007\033[c"
	expect := func(n string) {
		t.Helper()
		rs.write(req)
		rs.expect("\033]7717;pty;server;clients;ok;" + base64.StdEncoding.EncodeToString([]byte(n)) + "\007")
	}
	expect("0")
	var clients []*Client
	for _, want := range []string{"1", "2", "3"} {
		c := NewClient(&closeBuffer{})
		clients = append(clients, c)
		rs.Attach(c)
		expect(want)
	}
	rs.Take(clients[1], false)
	expect("3")
	for i, want := range []string{"2", "1", "0"} {
		rs.Detach(clients[i])
		stopClient(clients[i])
		expect(want)
	}

	// A connection that only asks the server something, as pty --list
	// does, is not an attached client.
	pc := attachPipeClient(t, rs.Shell, "attached")
	expect("1")
	server, client := net.Pipe()
	defer client.Close()
	go rs.attach(server)
	w := NewMessengerWriter(client)
	acks := make(chan struct{}, 1)
	go io.Copy(io.Discard, NewMessengerReader(client, func(kind messageKind, _ []byte) {
		if kind == ackMessage {
			acks <- struct{}{}
		}
	}))
	w.Send(askCountMessage, nil)
	w.Send(pingMessage, []byte("sync"))
	select {
	case <-acks:
	case <-time.After(5 * time.Second):
		t.Fatal("no ack from the server")
	}
	pc.sync(t)
	expect("1")
}

// TestShellRequestEcho feeds replies back through the output, as a tty that
// echoes does.
func TestShellRequestEcho(t *testing.T) {
	rs := newRequestShell(t)
	rs.write(aytReplyBEL + aytReplyST + badReply + "x")
	// Were any of those answered, its reply would come before this one.
	rs.write(aytBEL + "\033[c")
	rs.expect(aytReplyBEL)
	rs.exit()
	if got := rs.record(); got != "x" {
		t.Errorf("recorded %q, want \"x\"", got)
	}
}

func TestShellRequestClientSubject(t *testing.T) {
	requestHandlers[clientSubject]["test"] = func(s *Shell, arg string) requestAnswer {
		return answerOK([]byte(s.primary.Name() + "\n" + arg))
	}
	// Deleted once the shell is done (cleanups run last to first).
	t.Cleanup(func() { delete(requestHandlers[clientSubject], "test") })
	rs := newRequestShell(t)

	const req = "\033]7717;pty;client;test;hi\007\033[c"
	const intro = "\033]7717;pty;client;test;"
	rs.write(req)
	rs.expect(intro + "noclient;\007")

	c := NewClient(&closeBuffer{})
	c.SetName("one")
	rs.Attach(c)
	rs.write(req)
	rs.expect(intro + "noprimary;\007")

	// An unknown name is unknown whatever the clients are doing.
	rs.write("\033]7717;pty;client;nope\007\033[c")
	rs.expect("\033]7717;pty;client;nope;unknown;\007")

	rs.Take(c, false)
	rs.write(req)
	rs.expect(intro + "ok;b25lCmhp\007") // "one\nhi"

	rs.Detach(c)
	stopClient(c)
	rs.write(req)
	rs.expect(intro + "noclient;\007")
}

// TestShellRequestNotReading has the program make far more requests than its
// input has room for replies to, without reading any.  The shell must go on
// taking its output, and must still end when the program does.
func TestShellRequestNotReading(t *testing.T) {
	rs := newRequestShell(t)
	const n = 5000
	for i := 0; i < n/100; i++ {
		rs.write(strings.Repeat(aytBEL+"\033[c", 100) + ".")
	}
	deadline := time.Now().Add(5 * time.Second)
	for rs.record() != strings.Repeat(".", n/100) {
		if time.Now().After(deadline) {
			t.Fatal("the output was not all taken")
		}
		time.Sleep(time.Millisecond)
	}
	if got := len(rs.replies); got != replyQueueLimit {
		t.Errorf("%d replies are queued, want %d", got, replyQueueLimit)
	}
	rs.exit()
}

// TestShellRequestExit checks that output held as the possible start of a
// request is not lost when the program exits.
func TestShellRequestExit(t *testing.T) {
	for _, tt := range []struct{ out, want string }{
		{"bye\033]77", "bye\033]77"},
		{"bye" + aytBEL + "\033[", "bye\033["},
		{"bye\033]7717;pty;ser", "bye"},
	} {
		rs := newRequestShell(t)
		b := &closeBuffer{}
		rs.Attach(NewClient(b))
		rs.write(tt.out)
		rs.exit()
		if got := waitClosed(t, []*closeBuffer{b})[0]; got != cls+tt.want {
			t.Errorf("%q: client got %q, want %q", tt.out, got, cls+tt.want)
		}
	}
}

// TestShellRequestCtrlC checks that ^C ends a request that was never
// finished, so that later output is seen again.
func TestShellRequestCtrlC(t *testing.T) {
	rs := newRequestShell(t)
	rs.write(aytBEL + "\033[ca\033]7717;pty;server;never ending")
	rs.expect(aytReplyBEL) // so the output has been read
	deadline := time.Now().Add(5 * time.Second)
	for {
		unlock := rs.mu.Lock("test")
		open := rs.requests.state == requestBody
		unlock()
		if open {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the request was not seen")
		}
		time.Sleep(time.Millisecond)
	}
	rs.Write([]byte{ctrlC})
	rs.expect("\003")
	rs.write("b")
	rs.exit()
	if got := rs.record(); got != "ab" {
		t.Errorf("recorded %q, want \"ab\"", got)
	}
}

// withRequestRules makes shells created during the test take policy p.
func withRequestRules(t *testing.T, p requestPolicy) {
	t.Helper()
	old := requestRules
	requestRules = p
	t.Cleanup(func() { requestRules = old })
}

// TestShellRequestDisabled checks that a disabled request, and every request
// of a disabled subject, is removed and answered with the status disabled,
// whether or not it is one pty knows, and that the others are not affected.
func TestShellRequestDisabled(t *testing.T) {
	withRequestRules(t, requestPolicy{disabled: map[string]bool{
		"server;ayt":  true,
		"client":      true,
		"later;thing": true,
	}})
	requestHandlers["server"]["test"] = func(*Shell, string) requestAnswer { return answerOK([]byte("hi")) }
	t.Cleanup(func() { delete(requestHandlers["server"], "test") })
	rs := newRequestShell(t)

	rs.write("a" + aytBEL + "\033[cb" +
		aytST + "\033[c" +
		"\033]7717;pty;client;nope\007\033[c" +
		"\033]7717;pty;later;thing;arg\007\033[c" +
		"\033]7717;pty;later;other\007\033[c" +
		"\033]7717;pty;server;test\007\033[c" +
		"\033]7717;pty;Server;ayt\007\033[c" +
		aytBEL + "c")
	rs.expect("\033]7717;pty;server;ayt;disabled;\007" +
		"\033]7717;pty;server;ayt;disabled;\033\\" +
		"\033]7717;pty;client;nope;disabled;\007" +
		"\033]7717;pty;later;thing;disabled;\007" +
		"\033]7717;pty;later;other;unknown;\007" +
		"\033]7717;pty;server;test;ok;aGk=\007" +
		badReply)

	rs.exit()
	if got := rs.record(); got != "abc" {
		t.Errorf("recorded %q, want \"abc\"", got)
	}
}

// TestShellRequestOff checks that with requests off the shell's output is not
// touched: a request goes to the clients as it was written, and is not
// answered.
func TestShellRequestOff(t *testing.T) {
	withRequestRules(t, requestPolicy{off: true, disabled: map[string]bool{"server;ayt": true}})
	rs := newRequestShell(t)
	buf := &closeBuffer{}
	rs.Attach(NewClient(buf))

	const out = "a" + aytBEL + "\033[cb" + aytST + "c\033]7717;pty"
	rs.write(out)

	rs.program.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	var in [64]byte
	if n, err := rs.program.Read(in[:]); n != 0 || !os.IsTimeout(err) {
		t.Errorf("program read %q (%v), want nothing", in[:n], err)
	}

	rs.exit()
	if got := waitClosed(t, []*closeBuffer{buf})[0]; got != cls+out {
		t.Errorf("client got %q, want %q", got, cls+out)
	}
}
