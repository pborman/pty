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
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

// setOriginEnv gives the test's process the ssh variables of a login, each
// unset if it is "".
func setOriginEnv(t *testing.T, connection, client string) {
	t.Helper()
	// Setenv first, so that the test's end puts back what was there.
	t.Setenv("SSH_CONNECTION", connection)
	t.Setenv("SSH_CLIENT", client)
	if connection == "" {
		os.Unsetenv("SSH_CONNECTION")
	}
	if client == "" {
		os.Unsetenv("SSH_CLIENT")
	}
}

func TestClientOrigin(t *testing.T) {
	for _, tt := range []struct{ connection, client, want string }{
		{"10.0.0.9 5555 10.0.0.1 22", "10.0.0.8 4444 22", "10.0.0.9 5555 10.0.0.1 22"},
		{"10.0.0.9 5555 10.0.0.1 22", "", "10.0.0.9 5555 10.0.0.1 22"},
		{"", "10.0.0.8 4444 22", "10.0.0.8 4444 22"},
		{"", "", ""},
	} {
		setOriginEnv(t, tt.connection, tt.client)
		if got := clientOrigin(); got != tt.want {
			t.Errorf("SSH_CONNECTION=%q SSH_CLIENT=%q: origin %q, want %q", tt.connection, tt.client, got, tt.want)
		}
	}
}

func TestParseOrigin(t *testing.T) {
	for _, tt := range []struct {
		msg  string
		want string
		ok   bool
	}{
		{"10.0.0.9 5555 10.0.0.1 22", "10.0.0.9", true},
		{"10.0.0.8 4444 22", "10.0.0.8", true},
		{"fe80::1c2d:3e4f:5a6b:7c8d%en0 5555 fe80::1 22", "fe80::1c2d:3e4f:5a6b:7c8d%en0", true},
		{"::1 5555 ::1 22", "::1", true},
		{"host.example.com", "host.example.com", true},
		{"  10.0.0.9  5555", "10.0.0.9", true},
		{"", originLocal, true},
		{"   ", originLocal, true},
		{strings.Repeat("a", originLimit) + " 1", strings.Repeat("a", originLimit), true},
		{strings.Repeat("a", originLimit+1) + " 1", "", false},
		{"\033[31m10.0.0.9 5555", "", false},
		{"10.0.0.9\007 5555", "", false},
		{"10.0.0.\x009 5555", "", false},
		{"caf\xc3\xa9 5555", "", false},
		{"10.0.0.9\x7f 5555", "", false},
	} {
		got, ok := parseOrigin([]byte(tt.msg))
		if got != tt.want || ok != tt.ok {
			t.Errorf("parseOrigin(%q) = %q, %v, want %q, %v", tt.msg, got, ok, tt.want, tt.ok)
		}
	}
}

// A bad originMessage leaves the client's origin as it was.
func TestClientSetOrigin(t *testing.T) {
	c := NewClient(&closeBuffer{})
	defer stopClient(c)
	if got := c.Origin(); got != "" {
		t.Errorf("a new client has the origin %q", got)
	}
	c.SetOrigin([]byte("\033]0;title\007 5555"))
	if got := c.Origin(); got != "" {
		t.Errorf("a bad origin was kept as %q", got)
	}
	c.SetOrigin([]byte("10.0.0.9 5555 10.0.0.1 22"))
	c.SetOrigin([]byte("\033[2J 5555"))
	if got := c.Origin(); got != "10.0.0.9" {
		t.Errorf("origin is %q, want 10.0.0.9", got)
	}
	c.SetOrigin(nil)
	if got := c.Origin(); got != originLocal {
		t.Errorf("origin is %q, want %q", got, originLocal)
	}
}

// TestListOrigin attaches clients that are the code a real one runs, each
// from a different login, and one from before versionOrigin, and checks what
// the list command shows for each.
func TestListOrigin(t *testing.T) {
	defer withTempHome(t)()
	sess := MakeSession("origins", "")
	defer sess.Remove()
	s := NewShell(sess)

	attach := func(connection, client string) *testClient {
		t.Helper()
		setOriginEnv(t, connection, client)
		server, conn := net.Pipe()
		t.Cleanup(func() { conn.Close() })
		go s.attach(server)
		tc := startTestClient(t, conn, sess)
		// The origin is sent when the server's version arrives, which
		// is before startMessage; wait for the server to have it.
		tc.sync(t)
		return tc
	}
	attach("10.0.0.9 5555 10.0.0.1 22", "10.0.0.8 4444 22")
	attach("", "192.168.1.5 4444 22")
	attach("fe80::1%en0 5555 fe80::2%en0 22", "")
	attach("", "")
	attachPipeClient(t, s, "1:old-tty") // never sends a version or an origin

	// The client that asks for the list is one whose serverMessages the
	// test can read (the real client writes them to its terminal).  It
	// is on this machine, and says so.
	server, conn := net.Pipe()
	defer conn.Close()
	go s.attach(server)
	w := NewMessengerWriter(conn)
	lists := make(chan string, 1)
	go io.Copy(io.Discard, NewMessengerReader(conn, func(kind messageKind, msg []byte) {
		if kind == serverMessage {
			lists <- string(msg)
		}
	}))
	w.Sendf(versionMessage, "%d", protocolVersion)
	w.Send(originMessage, nil)
	w.Sendf(ttynameMessage, "%d:%s", 1, "asking-tty")
	w.Send(listMessage, nil)
	var list string
	select {
	case list = <-lists:
	case <-time.After(5 * time.Second):
		t.Fatal("no list from the server")
	}
	want := "asking-tty (local) *\r\n" +
		"old-tty\r\n" +
		"test-tty (10.0.0.9)\r\n" +
		"test-tty (192.168.1.5)\r\n" +
		"test-tty (fe80::1%en0)\r\n" +
		"test-tty (local)\r\n"
	if list != want {
		t.Errorf("list shows %q, want %q", list, want)
	}
}

// versionServer serves c as a server at protocol version version would, as
// far as a client attaching needs.  It records the kinds it is sent, and
// answers any that version does not have with an error, as Shell.attach
// does; those are recorded in refused.
//
// A net.Pipe has no buffer, so the replies are written by a goroutine of
// their own: the client writes while it is handling our version, and
// neither end may wait for the other to read.
func versionServer(c net.Conn, got, refused *kindRecorder, version int, known messageKind) {
	w := NewMessengerWriter(c)
	replies := make(chan func(), 100)
	go func() {
		for reply := range replies {
			reply()
		}
	}()
	replies <- func() { w.Sendf(versionMessage, "%d", version) }
	r := NewMessengerReader(c, func(kind messageKind, msg []byte) {
		got.add(kind)
		switch {
		case kind == ttynameMessage:
			replies <- func() { w.Send(startMessage, nil) }
		case kind == pingMessage:
			ack := append([]byte{}, msg...)
			replies <- func() { w.Send(ackMessage, ack) }
		case kind <= known:
		default:
			refused.add(kind)
		}
	})
	io.Copy(io.Discard, r)
	close(replies)
}

// A client sends its origin and its build to a server that knows the kind,
// and to no other.  (TestClientOldServer covers a server with no version at
// all.)
func TestClientAttachMessagesServerVersion(t *testing.T) {
	setOriginEnv(t, "10.0.0.9 5555 10.0.0.1 22", "")
	for _, tt := range []struct {
		version       int
		known         messageKind
		origin, build bool
	}{
		{versionOrigin - 1, envMessage, false, false},
		{versionOrigin, originMessage, true, false},
		{versionBuild, buildMessage, true, true},
		{versionBuild + 1, buildMessage + 1, true, true},
	} {
		func() {
			defer withTempHome(t)()
			sess := MakeSession("attachversion", "")
			defer sess.Remove()
			server, client := net.Pipe()
			defer client.Close()
			var got, refused kindRecorder
			go versionServer(server, &got, &refused, tt.version, tt.known)

			tc := startTestClient(t, client, sess)
			tc.sync(t)
			sent := map[messageKind]bool{}
			for _, k := range got.list() {
				sent[k] = true
			}
			if sent[originMessage] != tt.origin || sent[buildMessage] != tt.build {
				t.Errorf("server at version %d: originMessage sent is %v, buildMessage %v; want %v, %v",
					tt.version, sent[originMessage], sent[buildMessage], tt.origin, tt.build)
			}
			if r := refused.list(); len(r) != 0 {
				t.Errorf("server at version %d was sent %v, which it does not know", tt.version, r)
			}
		}()
	}
}
