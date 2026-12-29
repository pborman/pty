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
	"strings"

	"github.com/pborman/pty/log"
)

// A client tells the server where it is connected from, once, when it
// attaches: as soon as it has the server's version it sends an originMessage
// (which needs versionOrigin) holding the value of its SSH_CONNECTION, or of
// SSH_CLIENT if that is not set.  sshd sets both for a login, and the first
// field of each is the address the login came from.  SSH_CONNECTION is
// preferred because tmux brings it up to date in a new window and leaves
// SSH_CLIENT as it was.  The payload is empty for a client with neither,
// which is taken to be on this machine.
//
// The server shows the address in the list command and nowhere else.  A
// program that wants it asks for the variable (see env.go), which the client
// may refuse.
const (
	// originLocal is the origin of a client that came through no ssh.
	originLocal = "local"

	// originLimit is the longest address taken from a client.  The
	// longest IPv6 address is 45 bytes, and a zone may follow it.
	originLimit = 80
)

// clientOrigin returns the payload of this client's originMessage.
func clientOrigin() string {
	if v := os.Getenv("SSH_CONNECTION"); v != "" {
		return v
	}
	return os.Getenv("SSH_CLIENT")
}

// sendOrigin sends the server this client's originMessage, if the server
// knows the kind.  An older server would answer it with an error.
func sendOrigin(w *MessengerWriter, server *peerVersion) {
	if !server.Supports(versionOrigin) {
		log.Infof("server does not handle originMessage; origin not sent")
		return
	}
	w.Send(originMessage, []byte(clientOrigin()))
}

// parseOrigin returns the origin in msg, the payload of an originMessage:
// the address, or originLocal if msg is empty.  It returns false if msg does
// not start with something that can be shown as an address.  What a client
// sends is written to the other clients' terminals by the list command, so
// nothing but printable ASCII is let through.
func parseOrigin(msg []byte) (string, bool) {
	fields := strings.Fields(string(msg))
	if len(fields) == 0 {
		return originLocal, true
	}
	addr := fields[0]
	if len(addr) > originLimit {
		return "", false
	}
	for i := 0; i < len(addr); i++ {
		if addr[i] <= ' ' || addr[i] >= 0x7f {
			return "", false
		}
	}
	return addr, true
}

// SetOrigin records msg, the payload of the client's originMessage.
func (c *Client) SetOrigin(msg []byte) {
	origin, ok := parseOrigin(msg)
	if !ok {
		log.Warnf("client %s: originMessage %q has no address", c.Name(), msg)
		return
	}
	log.Infof("client %s is connected from %s (%q)", c.Name(), origin, msg)
	defer c.mu.Lock("SetOrigin")()
	c.origin = origin
}

// Origin returns where the client is connected from: an address,
// originLocal, or "" for a client that has not said (one from before
// versionOrigin never does).
func (c *Client) Origin() string {
	defer c.mu.Lock("Origin")()
	return c.origin
}
