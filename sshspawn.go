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

// PROTOTYPE: start the session server through "ssh localhost" and keep that
// ssh connection open for as long as the server runs.
//
// macOS decides local network access for a process's "responsible process",
// which every descendant inherits through any number of forks.  A program run
// from Terminal is Terminal's responsibility; one run over ssh is the
// sshd-session's.  When the responsible process exits, its descendants become
// responsible for themselves, and an unbundled program of the user's is then
// refused ("connect: no route to host").  Detaching does not matter; the
// lifetime of the responsible process does.  A pty server outlives whatever
// started it, so its shell loses the local network.
//
// So on macOS the client starts the server as
//
//	ssh -T -o BatchMode=yes localhost PTY --internal /NAME --internal_env
//
// with the ssh client in a session of its own so it outlives the pty client
// and the terminal.  The client writes its working directory and environment
// to ssh's stdin (sshd passes on only what its AcceptEnv allows).  The remote
// "--internal /NAME" process reads them (readSpawnEnv), starts the real server
// as a locally started one does, prints sshStartedLine, and then, instead of
// exiting, waits for the server to exit (holdForServer).  That keeps the
// sshd-session alive, and with it the server's local network access.
//
// The server does not depend on the connection: it is in its own session with
// its standard files on /dev/null.  If the ssh connection goes away the
// server keeps running but loses the local network.
//
// Both ends of this exchange are the same binary (the client runs its own
// executable), so it is not part of the client/server protocol and needs no
// version bump.
//
// If ssh fails (no key for localhost, sshd off) the client says so and starts
// the server directly, as before.  PTY_SPAWN=direct skips ssh; PTY_SPAWN=ssh
// uses it on systems other than macOS.

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// sshSpawnTimeout bounds how long the client waits for the remote side to
// report that the server has started.
const sshSpawnTimeout = 30 * time.Second

// sshStartedLine is what the remote side prints once the server is started.
const sshStartedLine = "pty: server started"

// sshHold is set in the remote "--internal /NAME" process when it was started
// by sshSpawn; it then waits for the server rather than exiting.
var sshHold bool

// useSSHSpawn reports whether the server should be started through ssh.
func useSSHSpawn() bool {
	switch os.Getenv("PTY_SPAWN") {
	case "direct":
		return false
	case "ssh":
		return true
	}
	return runtime.GOOS == "darwin"
}

// shellQuote quotes s for a POSIX shell (sshd runs the remote command with the
// user's login shell).  Session names may hold spaces and shell
// metacharacters.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// sshSpawn runs args (the arguments after the program name) on localhost
// through ssh, using this program's own executable, and sends it our working
// directory and environment.  It returns once the remote side reports that the
// server has started, leaving ssh running.  ssh's stderr goes to a file in dir
// (the session's directory), where it can be read after we are gone.
func sshSpawn(args []string, dir string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		cwd = "/"
	}

	words := []string{shellQuote(exe)}
	for _, a := range args {
		words = append(words, shellQuote(a))
	}
	words = append(words, "--internal_env")

	// The environment block: the working directory, then each NAME=VALUE,
	// each terminated by a NUL.  Values may hold newlines but not NULs.
	var in bytes.Buffer
	in.WriteString(cwd)
	in.WriteByte(0)
	for _, kv := range os.Environ() {
		in.WriteString(kv)
		in.WriteByte(0)
	}

	errPath := filepath.Join(dir, "ssh.log")
	errFile, err := os.OpenFile(errPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer errFile.Close()

	cmd := exec.Command("ssh",
		"-T",                  // no tty
		"-x",                  // no X11 forwarding
		"-a",                  // no agent forwarding; the env carries SSH_AUTH_SOCK
		"-o", "BatchMode=yes", // never prompt; fail instead
		"-o", "ConnectTimeout=10",
		"-o", "LogLevel=ERROR",
		"-o", "ControlMaster=no", // our own connection, which lives
		"-o", "ControlPath=none", // exactly as long as the server
		"localhost", strings.Join(words, " "))
	cmd.Stdin = &in
	cmd.Stderr = errFile
	// ssh must outlive us and must not get the terminal's signals.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}

	// Read until the started line.  Anything before it is chatter from the
	// remote login shell.
	started := make(chan error, 1)
	go func() {
		r := bufio.NewReader(stdout)
		for {
			line, err := r.ReadString('\n')
			if strings.TrimSpace(line) == sshStartedLine {
				started <- nil
				return
			}
			if err != nil {
				started <- errors.New("ssh exited before the server started")
				return
			}
		}
	}()
	select {
	case err = <-started:
	case <-time.After(sshSpawnTimeout):
		err = errors.New("timed out")
	}
	if err != nil {
		cmd.Process.Kill()
		cmd.Wait()
		if msg, _ := os.ReadFile(errPath); len(bytes.TrimSpace(msg)) > 0 {
			return fmt.Errorf("%v: %s", err, bytes.TrimSpace(msg))
		}
		return err
	}
	// Leave ssh running.  The remote side writes nothing more to stdout,
	// so ssh never writes to the pipe after we exit.  Reap it if it ends
	// while we are still here (it normally outlives us).
	go cmd.Wait()
	return nil
}

// readSpawnEnv reads the block sshSpawn sends from stdin and makes it this
// process's working directory and environment, replacing what sshd set up.
func readSpawnEnv() error {
	r := bufio.NewReader(os.Stdin)
	var fields []string
	for {
		f, err := r.ReadString(0)
		if err == io.EOF {
			if f != "" {
				return errors.New("environment block not terminated")
			}
			break
		}
		if err != nil {
			return err
		}
		fields = append(fields, strings.TrimSuffix(f, "\x00"))
	}
	if len(fields) == 0 {
		return errors.New("empty environment block")
	}
	if err := os.Chdir(fields[0]); err != nil {
		// Not fatal: a local spawn would have the same directory, but
		// carry on from wherever sshd put us.
		fmt.Fprintf(os.Stderr, "pty: %v\n", err)
	}
	os.Clearenv()
	for _, kv := range fields[1:] {
		if i := strings.IndexByte(kv, '='); i > 0 {
			os.Setenv(kv[:i], kv[i+1:])
		}
	}
	return nil
}

// holdForServer is called in the remote "--internal /NAME" process once it has
// started the server as cmd.  It tells the client the server is up and then
// waits for the server to exit, keeping the ssh connection, and so the
// server's local network access, alive.
func holdForServer(cmd *exec.Cmd) {
	fmt.Println(sshStartedLine)
	os.Stdout.Close()
	cmd.Wait()
}
