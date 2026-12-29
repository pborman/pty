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
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/creack/pty"
	"golang.org/x/crypto/ssh/terminal"
)

const daReply = "\033[?62;22c"

func TestIsAskCommand(t *testing.T) {
	for _, tt := range []struct {
		args []string
		want bool
	}{
		{nil, false},
		{[]string{"ask"}, false}, // the session named ask
		{[]string{"ask", "server"}, true},
		{[]string{"ask", "server", "ayt"}, true},
		{[]string{"ask", "-q", "server", "ayt"}, true},
		{[]string{"build", "ask"}, false},
		{[]string{"-c", "ask"}, false},
	} {
		if got := isAskCommand(tt.args); got != tt.want {
			t.Errorf("isAskCommand(%q) = %v, want %v", tt.args, got, tt.want)
		}
	}
}

func TestAskRequest(t *testing.T) {
	if got, want := string(askRequest("server", "ayt", "")), aytBEL+"\033[c"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := string(askRequest("client", "x", "a;b")), "\033]7717;pty;client;x;a;b\007\033[c"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	// What ask writes is what the server takes as a request.
	out, held, reqs := filterRequests(string(askRequest("client", "x", "a;b")))
	if out != "" || held != "" || len(reqs) != 1 || reqs[0] != (ptyRequest{"client", "x", "a;b", "\007"}) {
		t.Errorf("the filter passed %q, held %q and found %+v", out, held, reqs)
	}
	for arg, want := range map[string]bool{"": true, "a b;c": true, "é": true, "a\007": false, "\033": false, "a\nb": false, "\x7f": false} {
		if got := isAskArg(arg); got != want {
			t.Errorf("isAskArg(%q) = %v, want %v", arg, got, want)
		}
	}
}

func TestFindAnswer(t *testing.T) {
	const other = "\033]7717;pty;server;other;ok;eA==\007"
	for _, tt := range []struct {
		name    string
		in      string
		result  int
		status  string
		payload string
	}{
		{"ok", aytReplyBEL, askOK, "ok", ""},
		{"ok ST", aytReplyST, askOK, "ok", ""},
		{"payload", "\033]7717;pty;server;ayt;ok;aGk=\007", askOK, "ok", "hi"},
		{"refused", "\033]7717;pty;server;ayt;disabled;\007", askRefused, "disabled", ""},
		{"a status of a later pty", "\033]7717;pty;server;ayt;later;aGk=\007", askRefused, "later", "hi"},
		{"bad", badReply, askRefused, "bad", ""},
		{"no pty", daReply, askNoPty, "", ""},
		{"no pty, VT100", "\033[?1;2c", askNoPty, "", ""},
		{"typed ahead", "ls -l\r\033[A" + aytReplyBEL, askOK, "ok", ""},
		{"typed ahead of the DA", "x\033\033[B" + daReply, askNoPty, "", ""},
		{"a reply to something else first", other + aytReplyBEL, askOK, "ok", ""},
		{"a reply to something else, then the DA", other + daReply, askNoPty, "", ""},
		{"an aborted reply", "\033]7717;pty;server;ayt;ok;\033[A" + aytReplyBEL, askOK, "ok", ""},
		{"too few fields", "\033]7717;pty;server;ayt\007" + daReply, askNoPty, "", ""},
		{"a mode report", "\033[?2026;1$y" + daReply, askNoPty, "", ""},
		{"the reply comes before the DA", aytReplyBEL + daReply, askOK, "ok", ""},
		{"not base64", "\033]7717;pty;server;ayt;ok;***\007", askFailed, "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// The answer is found once all of it is there, and
			// not before.
			for n := 0; n <= len(tt.in); n++ {
				a, ok := findAnswer([]byte(tt.in[:n]), "server", "ayt")
				if !ok {
					continue
				}
				if a.result != tt.result || a.status != tt.status || string(a.payload) != tt.payload {
					t.Fatalf("after %q: got %d %q %q, want %d %q %q", tt.in[:n],
						a.result, a.status, a.payload, tt.result, tt.status, tt.payload)
				}
				if (a.err != nil) != (tt.result == askFailed) {
					t.Fatalf("err is %v", a.err)
				}
				// Only "the reply comes before the DA" has
				// anything after the answer.
				if rest := tt.in[n:]; rest != "" && rest != daReply {
					t.Fatalf("found in %q, without %q", tt.in[:n], rest)
				}
				return
			}
			t.Fatalf("no answer found in %q", tt.in)
		})
	}

	for _, in := range []string{"", "abc", "\033", "\033]7717;pty", "\033[", "\033[?62;2", other, "\033[?25h"} {
		if a, ok := findAnswer([]byte(in), "server", "ayt"); ok {
			t.Errorf("%q: found %+v", in, a)
		}
	}
}

// TestAskShell asks a Shell, with the test's end of a socket pair as the
// terminal of the program that asks.
func TestAskShell(t *testing.T) {
	withRequestRules(t, requestPolicy{disabled: map[string]bool{"client": true}})
	for _, tt := range []struct {
		subject, name, arg string
		result             int
		status             string
	}{
		{"server", "ayt", "", askOK, "ok"},
		{"server", "ayt", "an argument", askOK, "ok"},
		{"server", "nope", "", askRefused, "unknown"},
		{"client", "where", "", askRefused, "disabled"},
	} {
		// A shell for each, as the goroutine askStream leaves behind
		// goes on reading.
		rs := newRequestShell(t)
		a := askStream(rs.program, tt.subject, tt.name, tt.arg, 5*time.Second)
		if a.result != tt.result || a.status != tt.status || len(a.payload) != 0 || a.err != nil {
			t.Errorf("%s;%s: got %+v, want result %d and status %q", tt.subject, tt.name, a, tt.result, tt.status)
		}
		rs.exit()
		if got := rs.record(); got != "" {
			t.Errorf("%s;%s: recorded %q", tt.subject, tt.name, got)
		}
	}
}

// openPty returns both ends of a new pty, which are closed when the test
// ends.
func openPty(t *testing.T) (ptmx, tty *os.File) {
	t.Helper()
	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	t.Cleanup(func() {
		tty.Close()
		ptmx.Close()
	})
	return ptmx, tty
}

// checkRestored returns a function that checks tty's modes are what they
// were when checkRestored was called.
func checkRestored(t *testing.T, tty *os.File) func() {
	t.Helper()
	before, err := terminal.GetState(int(tty.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		after, err := terminal.GetState(int(tty.Fd()))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(before, after) {
			t.Error("the terminal's modes were not put back")
		}
	}
}

// TestAskTTYShell asks through a real terminal with a Shell at the other
// end, as in a session.
func TestAskTTYShell(t *testing.T) {
	ptmx, tty := openPty(t)
	s := newAnswerShell(t)
	s.pty = ptmx
	go s.runReplies()
	go s.runout()
	restored := checkRestored(t, tty)

	a := askTTY(tty, "server", "ayt", "", 5*time.Second)
	if a.result != askOK || a.status != "ok" || len(a.payload) != 0 {
		t.Errorf("got %+v, want ok", a)
	}
	restored()

	unlock := s.mu.Lock("test")
	if got := string(s.eb.normal); got != "" {
		t.Errorf("recorded %q", got)
	}
	unlock()

	// End the shell.  Closing a pty does not interrupt a read of it, so
	// give the shell something to read; its next read then fails.
	ptmx.Close()
	tty.WriteString("x")
	select {
	case <-s.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the shell did not end")
	}
}

// TestAskTTYTerminal asks through a real terminal with no pty: the test is
// the terminal emulator, which answers the DA, or nothing.
func TestAskTTYTerminal(t *testing.T) {
	for _, tt := range []struct {
		name   string
		answer string
		result int
	}{
		{"answers the DA", daReply, askNoPty},
		{"answers nothing", "", askNoAnswer},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ptmx, tty := openPty(t)
			restored := checkRestored(t, tty)
			got := make(chan string, 1)
			go func() {
				// The terminal sees the request as it was
				// written, and answers once it has it all.
				want := string(askRequest("server", "ayt", ""))
				var in []byte
				buf := make([]byte, 256)
				for len(in) < len(want) {
					n, err := ptmx.Read(buf)
					in = append(in, buf[:n]...)
					if err != nil {
						break
					}
				}
				got <- string(in)
				ptmx.WriteString(tt.answer)
			}()
			a := askTTY(tty, "server", "ayt", "", 300*time.Millisecond)
			if a.result != tt.result {
				t.Errorf("got %+v, want result %d", a, tt.result)
			}
			restored()
			select {
			case in := <-got:
				if want := string(askRequest("server", "ayt", "")); in != want {
					t.Errorf("the terminal was sent %q, want %q", in, want)
				}
			case <-time.After(5 * time.Second):
				t.Error("the terminal was sent no request")
			}
		})
	}
}
