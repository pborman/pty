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
	"fmt"
	"io/ioutil"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/pborman/pty/log"
	"github.com/pborman/pty/mutex"
)

func (s *Session) shell(debug bool) {
	conn, err := s.Listen()
	if err != nil {
		s.Exitf("server: %v", err)
	}

	shell := NewShell(s)
	if err := shell.Start(debug); err != nil {
		s.Exitf("start: %v\n", err)
	}
	go func() {
		shell.Wait()
		s.Exit(0)
	}()

	ch := make(chan os.Signal, 2)
	signal.Notify(ch, syscall.SIGABRT, syscall.SIGBUS, syscall.SIGQUIT, syscall.SIGSEGV)
	go func() {
		for sig := range ch {
			log.Errorf("signal %v", sig)
			var buf bytes.Buffer
			mutex.Dump(&buf)
			log.Errorf("Mutex Dump:\n%s", buf.String())
			log.DumpGoroutines()
			switch sig {
			case syscall.SIGABRT, syscall.SIGBUS, syscall.SIGSEGV:
				s.Exitf("exiting on signal %d", sig)
			}
		}
	}()

	for {
		c, err := conn.Accept()
		if err != nil {
			s.Exitf("server: %v", err)
		}
		log.Infof("accepted new connection")
		go func() {
			sc, err := s.secure(c)
			if err != nil {
				checkClose(c)
				log.Warnf("server: %v", err)
				return
			}
			shell.attach(sc)
			checkClose(sc)
		}()
	}
}

func (s *Shell) attach(c net.Conn) {
	// Attach forwards the shells output to c.
	mw := NewMessengerWriter(c)

	// Our version must be the first thing on the wire.  There are two
	// ways to write to c: directly with mw, as the replies below are, and
	// through client's queue, whose output goroutine also writes with mw.
	// SendFirst locks mw before either exists, so both wait until the
	// version is written.  It does not wait itself: c may be slow to
	// read, and reading from c must not wait on that.
	mw.SendFirst(versionMessage, versionPayload())
	client := NewClient(mw)
	defer func() {
		go func() {
			s.Detach(client)
			client.Close()
		}()
	}()
	attached := false
	ech := make(chan error, 1)
	go func() {
		r := NewMessengerReader(c, func(kind messageKind, msg []byte) {
			switch kind {
			case psMessage:
				mw.Send(psMessage, []byte(PS(os.Getpid())))
			case forwardMessage:
				x := bytes.IndexByte(msg, 0)
				if x <= 0 {
					mw.Sendf(serverMessage, "ERROR: BAD FORWARD MESSAGE\r\n")
					return
				}
				name := string(msg[:x])
				socket := string(msg[x+1:])
				if name == "" || socket == "" {
					mw.Sendf(serverMessage, "ERROR: BAD FORWARD MESSAGE\r\n")
					return
				}
				SetForwarder(name, socket)
			case exclusiveMessage:
				unlock := s.mu.Lock("exclusiveMessage")
				var clients []*Client
				for c := range s.clients {
					if c != client {
						clients = append(clients, c)
					}
				}
				unlock()
				for _, oc := range clients {
					s.Detach(oc)
					oc.OutputFinal([]byte(fmt.Sprintf("\r\nDetached by client %s\r\n", client.Name())))
					checkClose(oc)
				}
			case askCountMessage:
				mw.Sendf(countMessage, "%d", s.Count())
			case pingMessage:
				mw.Send(ackMessage, msg)
			case versionMessage:
				v := parseVersion(msg)
				log.Infof("client protocol version %d", v)
				client.peer.set(v)
			case ttynameMessage:
				if !attached {
					s.Attach(client)
					attached = true
				}
				// the ttynameMessage is sent by each client as
				// it attaches, excluding clients that are just
				// asking for information (e.g., pty --list).
				// The message includes the PID of the actual
				// client.
				var pid int
				name := string(msg)
				if x := strings.Index(name, ":"); x > 0 {
					var err error
					pid, err = strconv.Atoi(name[:x])
					if err == nil {
						s.AddPid(client, pid)
						name = name[x+1:]
					}
				}
				if pid == 0 {
					log.Warnf("ttyname with no pid: %s", name)
				}
				client.SetName(name)
			case dumpMessage:
				log.ForceDumpGoroutines()
				var buf bytes.Buffer
				mutex.Dump(&buf)
				log.Infof("%s\n", buf.String())
			case listMessage:
				s.List(client)
			case ttysizeMessage:
				s.Take(client, false)
				if len(msg) != 4 {
					mw.Sendf(serverMessage, "ERROR: SCREEN MSG IS %d BYTES, need 4\r\n", len(msg))
					return
				}
				rows, cols := decodeSize(msg)
				s.session.SetTTYSize(rows, cols)
				unlock := s.mu.Lock("ttysizeMessage")
				if rows == s.rows && cols == s.cols {
					unlock()
					return
				}
				s.rows = rows
				s.cols = cols
				unlock()
				if err := s.Setsize(rows, cols); err != nil {
					mw.Sendf(serverMessage, "ERROR: SETSIZE: %v\r\n", err)
				}
			case saveMessage:
				// The file may be slow, or a FIFO no one is
				// reading, so it is not written with s.mu held.
				unlock := s.mu.Lock("saveMessage")
				var screen []byte
				if s.eb.inalt {
					screen = append(screen, s.eb.alt...)
				} else {
					screen = append(screen, s.eb.normal...)
				}
				unlock()
				err := ioutil.WriteFile(string(msg), screen, 0600)
				if err != nil {
					mw.Sendf(serverMessage, "ERROR: saving screen: %v\n", err)
				} else {
					mw.Sendf(serverMessage, "screen saved to %s\r\n", msg)
				}
			case clearMessage:
				s.ClearScreen(client, msg)
			case envMessage:
				s.envAnswered(client, msg)
			case originMessage:
				client.SetOrigin(msg)
			case buildMessage:
				client.SetBuild(msg)
			case escapeMessage:
				// Only the copy is made with s.mu held: a
				// client that is not reading would block the
				// write, and with it the whole session.
				unlock := s.mu.Lock("escapeMessage")
				var screen []byte
				if strings.ToLower(string(msg)) == "alt" {
					screen = append(screen, s.eb.alt...)
				} else {
					screen = append(screen, s.eb.normal...)
				}
				unlock()
				var list bytes.Buffer
				writeEscapes(&list, screen)
				mw.Write(list.Bytes())
			default:
				mw.Sendf(serverMessage, "ERROR: UNSUPPORTED KIND %d\r\n", kind)
			}
		})
		var data [32 * 1024]byte
		var answers answerFilter
		for {
			var werr error
			r, rerr := r.Read(data[:])
			if r > 0 {
				// Answers to queries are not typed,
				// so they do not take the session.
				in, typed := s.FilterInput(client, &answers, data[:r])
				if typed {
					s.Take(client, true)
				}
				if len(in) > 0 {
					_, werr = s.Write(in)
				}
			}
			if rerr != nil {
				log.Warnf("Read from client: %v", rerr)
				ech <- rerr
				break
			}
			if werr != nil {
				log.Warnf("Write to shell: %v", werr)
				ech <- werr
				break
			}
		}
	}()
	select {
	case <-s.done:
	case err := <-ech:
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
		}
	}
	checkClose(c)
}

// spawnServer spawns a server process.  When we come back we will end up
// s.run().
func (s *Session) Spawn(debugFile string, foreground bool) {
	if s.Check() {
		s.Exitf("Session %q already exists", s.Name)
	}
	s.withdrawAddr()
	if foreground {
		s.run(debugFile)
		return
	}
	// We prepend session with a "/" to indicate we
	// want our child to fork another child and then
	// s.Exit.
	args := []string{"--internal", "/" + s.Name}
	if debugFile != "" {
		args = append(args, "--internal_debug", s.Name+debugSuffix)
	}

	if useSSHSpawn() {
		err := sshSpawn(args, s.path)
		if err == nil {
			fmt.Printf("Started session %s (via ssh localhost)\n", s.Name)
			s.started = true
			return
		}
		// stderr already goes to the client's log (log.TakeStderr),
		// so tell the user on stdout, as "Started session" does.
		log.Warnf("starting session through ssh localhost: %v", err)
		fmt.Printf("pty: starting session through ssh localhost: %v\n", err)
		fmt.Printf("pty: starting it directly; on macOS it may have no local network access\n")
	}

	cmd := exec.Command(os.Args[0], args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{}

	if err := cmd.Start(); err != nil {
		s.Exitf("starting subprocess: %v", err)
	}
	fmt.Printf("Started session %s\n", s.Name)
	s.started = true
	go func() {
		err := cmd.Wait()
		if err != nil {
			fmt.Printf("internal shell s.Exited: %v", err)
		}
	}()
}

func (s *Session) run(debugFile string) {
	if s.spawn {
		args := []string{"--internal", s.Name}
		if debugFile != "" {
			args = append(args, "--internal_debug", debugFile)
		}
		cmd := exec.Command(os.Args[0], args...)
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Setsid: true,
		}
		if err := cmd.Start(); err != nil {
			log.Errorf("rexec failed: %v", err)
			s.Exitf("rexec failed: %v\n", err)
		}
		if sshHold {
			holdForServer(cmd)
		}
		return
	}
	if debugFile != "" {
		debugInit(debugFile)
	}
	s.shell(false)
	return
}
