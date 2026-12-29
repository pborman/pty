//   Copyright 2023 Paul Borman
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
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"github.com/pborman/pty/log"
	"github.com/pborman/pty/mutex"
)

// LoginShell is the shell a new session runs, chosen by SelectLoginShell.
var LoginShell string

// baseShells are the shells tried after those in the configuration: $SHELL,
// then a built-in list.
var baseShells = []string{
	os.Getenv("SHELL"),
	"/usr/bin/ksh",
	"/bin/ksh",
	"/bin/sh",
	"/usr/bin/bash",
	"/bin/bash",
	"/bin/zsh",
}

// SelectLoginShell sets LoginShell to the first of shells, and then of
// baseShells, that is an executable file.  A name without a slash is looked
// up in $PATH, and LoginShell is set to its full path.  Empty names are
// skipped.  LoginShell is left unchanged if none is found.
func SelectLoginShell(shells []string) {
	for _, list := range [][]string{shells, baseShells} {
		for _, shell := range list {
			if shell == "" {
				continue
			}
			if p, err := exec.LookPath(shell); err == nil {
				LoginShell = p
				return
			}
		}
	}
}

type messageKind int

// The values of the message kinds are part of the wire protocol: a server
// runs for weeks, so it talks to clients built long before and long after
// it.  A value must never be changed or reused.  New kinds are added at the
// end, with the next value, and protocolVersion is bumped.
const (
	dataMessage      = messageKind(0)
	ttysizeMessage   = messageKind(1)
	ttynameMessage   = messageKind(2)
	serverMessage    = messageKind(3)
	startMessage     = messageKind(4)
	waitMessage      = messageKind(5)
	listMessage      = messageKind(6)
	countMessage     = messageKind(7)
	askCountMessage  = messageKind(8)
	exclusiveMessage = messageKind(9)
	saveMessage      = messageKind(10)
	escapeMessage    = messageKind(11)
	preemptMessage   = messageKind(12) // sent when another client takes control
	primaryMessage   = messageKind(13) // sent when we become primary
	forwardMessage   = messageKind(14) // NAME\0socket
	psMessage        = messageKind(15)
	pingMessage      = messageKind(16)
	ackMessage       = messageKind(17)
	dumpMessage      = messageKind(18) // Cause the server to dump
	clearMessage     = messageKind(19) // The terminal was cleared; see clear.go
	versionMessage   = messageKind(20) // protocol version; see version.go
	askEnvMessage    = messageKind(21) // the server asks for a variable; see env.go
	envMessage       = messageKind(22) // the client's answer to askEnvMessage
	originMessage    = messageKind(23) // where the client is connected from; see origin.go
	buildMessage     = messageKind(24) // which build of pty the client is; see build.go
)

var messageNames = map[messageKind]string{
	dataMessage:      "dataMessage",
	ttysizeMessage:   "ttysizeMessage",
	ttynameMessage:   "ttynameMessage",
	serverMessage:    "serverMessage",
	startMessage:     "startMessage",
	waitMessage:      "waitMessage",
	listMessage:      "listMessage",
	countMessage:     "countMessage",
	askCountMessage:  "askCountMessage",
	exclusiveMessage: "exclusiveMessage",
	saveMessage:      "saveMessage",
	escapeMessage:    "escapeMessage",
	preemptMessage:   "preemptMessage",
	primaryMessage:   "primaryMessage",
	forwardMessage:   "forwardMessage",
	psMessage:        "psMessage",
	pingMessage:      "pingMessage",
	ackMessage:       "ackMessage",
	dumpMessage:      "dumpMessage",
	clearMessage:     "clearMessage",
	versionMessage:   "versionMessage",
	askEnvMessage:    "askEnvMessage",
	envMessage:       "envMessage",
	originMessage:    "originMessage",
	buildMessage:     "buildMessage",
}

func (m messageKind) String() string {
	if s, ok := messageNames[m]; ok {
		return s
	}
	return fmt.Sprintf("message-%d", m)
}

// These escape sequences are used to switch screen buffers.
//
// For more details: http://invisible-island.net/xterm/ctlseqs/ctlseqs.html
const (
	scasb   = "\033[?1049h" // save cursor, switch to alternate screen buffer
	nsbrc   = "\033[?1049l" // switch to normal screen buffer, restore cursor
	edb0    = "\033[J"      // Erase below
	edb1    = "\033[0J"     // Erase below
	eda     = "\033[1J"     // Erase above
	edall   = "\033[2J"     // Erase all
	edsaved = "\033[3J"     // Erase Saved Lines
	cls     = nsbrc + edb0 + edsaved + edb0
	home    = "\033[H"
	ctrlC   = '\003'
)

// A ShellClient can be attached to a Shell.
type ShellClient interface {
	// Output is called with each new block of bytes to be sent to the
	// client.  When a client is attached to a shell, Output with the
	// current buffer.  The buffer passed to output should be treated as
	// immutable.  Output returns true if successful or false if the client
	// has failed and should be removed from the list of clients.
	//
	// Output must not block.
	Output([]byte) bool

	// Send sends a message to the client.
	Send(int, []byte) bool

	// SendLocked sends a message to the client, which is already locked.
	SendLocked(int, []byte) bool

	// Close is called when no further output will be sent to the client.
	// Close should block until the client has flushed all data that was
	// sent via Output.
	Close() error
}

// A Shell represents an actual running shell.  There may be zero or more
// clients attached to the shell.  The Shell parameter is the name of the shell
// to start when Start is called.  Args are the arguments to pass to the shell.
// If not empty, Args must start with arg0.
type Shell struct {
	Shell      string
	Args       []string
	Env        []string
	cmd        *exec.Cmd
	pty        *os.File
	session    *Session
	started    chan struct{}
	done       chan struct{}
	wg         sync.WaitGroup
	mu         *mutex.Mutex
	clients    map[*Client]struct{}
	pids       map[int]*Client
	eb         *EscapeBuffer
	primary    *Client                // the client that most recently took the session
	waits      map[string]*answerWait // answers expected, by key (see answer.go)
	policy     requestPolicy          // which requests to pty are answered (see request.go)
	requests   requestFilter          // takes requests to pty out of the output
	replies    chan queuedReply       // replies to requests, for runReplies to write
	dropping   bool                   // the last reply was dropped as replies was full
	envWait    *envWait               // the client answer runReplies is waiting for (see env.go)
	envID      uint64                 // the ID of the last askEnvMessage
	exiting    bool
	rows, cols int
}

// NewShell returns a newly initialized, but not started, Shell.  By default,
// Shell.Shell is set to LoginShell and Args is set to the basename of the
// LoginShell with a "-" prepended (to indicate it is a login shell).
func NewShell(session *Session) *Shell {
	s := &Shell{
		mu:      mutex.New("Shell " + session.Name),
		started: make(chan struct{}),
		done:    make(chan struct{}),
		clients: map[*Client]struct{}{},
		pids:    map[int]*Client{},
		Shell:   LoginShell,
		Args:    []string{"-" + path.Base(LoginShell)},
		Env:     os.Environ(),
		eb:      NewEscapeBuffer(0),
		policy:  requestRules,
		replies: make(chan queuedReply, replyQueueLimit),
		session: session,
	}
	addRecordFilters(s.eb)
	s.eb.Expect = s.expectAnswer
	return s
}

// AddPid adds pid to the list of client pids.
func (s *Shell) AddPid(client *Client, pid int) {
	defer s.mu.Lock("AddPid")()
	s.pids[pid] = client
}

func (s *Shell) Count() int {
	defer s.mu.Lock("Count")()
	for pid, client := range s.pids {
		if syscall.Kill(pid, 0) != nil {
			delete(s.pids, pid)
			s.detach(client)
		}
	}
	return len(s.pids)
}

// Setenv replaces or adds the specified key value pair to the shell's
// environment.  Setenv has no effect once Start is called.
func (s *Shell) Setenv(key, value string) {
	value = key + "=" + value
	key = value[:len(key)+1]
	defer s.mu.Lock("Setenv")()
	for i, v := range s.Env {
		if strings.HasPrefix(v, key) {
			s.Env[i] = value
			return
		}
	}
	s.Env = append(s.Env, value)
}

func (s *Shell) Attach(c *Client) int {
	log.Infof("attach new client")
	defer s.mu.Lock("Attach")()
	unlock := c.mu.Lock("Attach")
	c.shell = s
	unlock()
	c.Send(startMessage, nil)
	if !c.Output(s.screen()) {
		log.Infof("new client write failure")
		return len(s.clients)
	}
	// Don't take ownership here, wait
	// until the first input from the client
	// arrived.
	s.wg.Add(1)
	s.clients[c] = struct{}{}
	return len(s.clients) - 1
}

// screen returns what brings a terminal up to date with the shell: the
// recorded normal screen and, if the alternate screen is active, the
// alternate screen.  The returned buffer is a copy.  S.mu must be held.
func (s *Shell) screen() []byte {
	n := len(cls) + len(s.eb.normal)
	if s.eb.inalt {
		n += len(scasb) + len(s.eb.alt)
	}
	buf := make([]byte, 0, n)
	buf = append(buf, cls...)
	buf = append(buf, s.eb.normal...)
	if s.eb.inalt {
		buf = append(buf, scasb...)
		buf = append(buf, s.eb.alt...)
	}
	return buf
}

// resync queues the screen for c, a client whose terminal output was thrown
// away because it stopped reading (see clientQueueLimit), and marks it as
// caught up.  It is called by c's output goroutine once c's queue is empty.
//
// The screen is taken with s.mu held, and runout records output and passes
// it to the clients with s.mu held, so the screen holds all the output c
// dropped, and output that is not in it reaches c after it.  Control
// messages queued since the queue emptied stay ahead of the screen.
func (s *Shell) resync(c *Client) {
	defer s.mu.Lock("resync")()
	defer c.mu.Lock("resync")()
	if !c.behind {
		return
	}
	c.behind = false
	if _, ok := s.clients[c]; !ok {
		return // detached; no more output is coming
	}
	log.Infof("resyncing client %s", c.name)
	c.buffers = append(c.buffers, mBuffer{data: s.screen(), resync: true})
	c.wake()
}

func (s *Shell) CountClients() int {
	defer s.mu.Lock("CountClients")()
	cnt := 0
	for c := range s.clients {
		if c.IsActive() {
			cnt++
		}
	}
	return cnt
}

// Take makes c the primary client.
//
// The locks are taken in the order used everywhere else: s.mu first, then a
// client's mu.  Taking c.mu first deadlocked two clients taking the session
// at once, each holding its own lock and waiting for the other's.
func (s *Shell) Take(c *Client, requestSize bool) {
	defer s.mu.Lock("Take1")()
	if s.primary == c {
		return
	}
	log.Infof("client %s takes the session", c.Name())
	defer c.mu.Lock("Take2")()
	for oc := range s.clients {
		if oc == c {
			continue
		}
		unlock := oc.mu.Lock("Take3")
		if oc.primary {
			oc.primary = false
			oc.SendLocked(preemptMessage, nil)
		}
		unlock()
	}
	c.primary = true
	s.primary = c
	c.SendLocked(primaryMessage, nil) // The client should reforward things
}

func (s *Shell) Detach(c *Client) {
	log.Infof("detach client %s", c.Name())
	defer s.mu.Lock("Detach")()
	s.detach(c)
}

func (s *Shell) detach(c *Client) {
	if _, ok := s.clients[c]; ok {
		delete(s.clients, c)
		s.wg.Done()
	}
	if s.primary == c {
		s.primary = nil
	}
	// Let another client answer in place of c.
	for _, w := range s.waits {
		if w.from == c {
			w.from = nil
		}
	}
}

// Write writes buf, input from a client, to the shell.
//
// A ^C in buf breaks any unterminated report sequence (such as an OSC 52)
// the recorder is in the middle of, so that output from then on is recorded
// again, and any unterminated request to pty.  This is done before buf is
// written so that the program's response to the ^C is recorded.
func (s *Shell) Write(buf []byte) (int, error) {
	if bytes.IndexByte(buf, ctrlC) >= 0 {
		unlock := s.mu.Lock("Write")
		if s.eb.Break() {
			log.Infof("^C broke an unterminated escape sequence")
		}
		if s.requests.Break() {
			log.Infof("^C broke an unterminated request")
		}
		unlock()
	}
	n, err := s.pty.Write(buf)
	if err != nil {
		log.DepthErrorf(1, "pty write: %v", err)
	}
	return n, err
}

func (s *Shell) Wait() {
	<-s.done
	return
}

func (s *Shell) Done() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

// output records buf, output from the shell with any requests removed, and
// passes it to the clients.  S.mu must be held.
func (s *Shell) output(buf []byte) {
	if len(buf) == 0 {
		return
	}
	s.eb.Write(buf)
	nbuf := append([]byte{}, buf...)
	for c := range s.clients {
		if !c.Output(nbuf) {
			log.Infof("write to client %s failed", c.Name())
			s.detach(c)
		}
	}
}

func (s *Shell) runout() {
	var buf [8192]byte
	r, err := s.pty.Read(buf[:])
	close(s.started)
	for {
		if func() bool {
			unlock := s.mu.Lock("runout1")
			defer func() { unlock() }()

			if r > 0 {
				out := buf[:r]
				if !s.policy.off {
					out = s.requests.Filter(out, s.answerRequest)
				}
				s.output(out)
			}
			if err != nil {
				s.output(s.requests.Flush())
				log.Infof("deleting all clients")
				for c := range s.clients {
					c := c
					s.detach(c)
					go func() {
						checkClose(c)
					}()
				}
				unlock()
				s.wg.Wait()
				unlock = s.mu.Lock("runout2")
				close(s.done)
				return true
			}
			return false
		}() {
			return
		}
		r, err = s.pty.Read(buf[:])
		if err != nil {
			log.Errorf("pty read: %v", err)
		}
	}
}

// startForwarders points each variable named in config.Forward at a socket of
// the shell's own that relays to the current primary client's socket.  Until
// a client reports one, the value inherited from the client that started the
// server is used.  If the socket cannot be created the inherited value is left
// alone.
func (s *Shell) startForwarders() {
	for _, name := range config.Forward {
		value := os.Getenv(name)
		if value == "" {
			continue
		}
		sock := filepath.Join(s.session.path, name+fwdSuffix)
		if err := NewForwarder(name, sock, value); err != nil {
			log.Warnf("forwarder[%s]: %v", name, err)
			continue
		}
		s.Setenv(name, sock)
	}
}

func (s *Shell) Start(debug bool) error {
	// Programs in the session that start a shell should start the
	// one the session runs, not the one the client had in $SHELL.
	s.Setenv("SHELL", s.Shell)
	s.Setenv("_PTY_NAME", s.session.Name)
	s.Setenv("_PTY_SHELL", "true")
	s.Setenv("_PTY_SOCKET", s.session.Addr())
	if s.pty != nil {
		return errors.New("shell already started")
	}
	s.startForwarders()
	if s.cmd == nil {
		s.cmd = exec.Command(s.Shell)
		s.cmd.Args = s.Args
		s.cmd.Env = s.Env
	}
	s.cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid:  true,
		Setctty: true,
	}

	ptmx, err := pty.StartWithAttrs(s.cmd, nil, s.cmd.SysProcAttr)
	if err != nil {
		log.Infof("Command failed to start: %v", err)
		checkClose(ptmx)
		return err
	}
	s.pty = ptmx

	// Give the shell a chance to change the tty settings
	time.Sleep(time.Second / 10)
	go s.runReplies()
	go s.runout()
	<-s.started
	go func() {
		err = s.cmd.Wait()
		s.Exit()
	}()
	return nil
}

// Exit is called when the shell's program has exited.  It sends each client
// what takes its terminal off the alternate screen, closes the clients and
// exits the server.
func (s *Shell) Exit() {
	if s.closeClients() {
		s.session.Exit(0)
	}
}

// closeClients is Exit up to exiting the server.  It returns false if Exit
// was already called.
//
// The alternate screen state is read, and the sequence leaving it queued,
// with s.mu held, as runout records output with it held.  Queuing never
// blocks, and c.mu is taken after s.mu, so this is safe with s.mu held.  The
// clients are closed after s.mu is released: checkClose closes them in the
// background, but Close waits for a client's output to be written.
func (s *Shell) closeClients() bool {
	unlock := s.mu.Lock("Exit")
	if s.exiting {
		unlock()
		return false
	}
	s.exiting = true
	var clients []*Client
	for c := range s.clients {
		clients = append(clients, c)
		if s.eb.inalt {
			c.OutputFinal([]byte(nsbrc))
		}
	}
	unlock()
	for _, c := range clients {
		checkClose(c)
	}
	return true
}

func (s *Shell) List(me *Client) {
	defer s.mu.Lock("List")()
	lines := make([]string, 0, len(s.clients))
	for c := range s.clients {
		name := c.Name()
		if origin := c.Origin(); origin != "" {
			name += " (" + origin + ")"
		}
		if c == me {
			name += " *"
		}
		lines = append(lines, name)
	}
	sort.Strings(lines)
	var buf bytes.Buffer
	for _, line := range lines {
		fmt.Fprintf(&buf, "%s\r\n", line)
	}
	me.Send(serverMessage, buf.Bytes())
}

func (s *Shell) Setsize(rows, cols int) error {
	if err := pty.Setsize(s.pty, &pty.Winsize{
		Rows: uint16(rows),
		Cols: uint16(cols),
	}); err != nil {
		return fmt.Errorf("Setsize on pty returned: %v", err)
	}
	return nil
	// return setsize(s.pty, rows, cols)
}
