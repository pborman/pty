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
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/pborman/options"
	"golang.org/x/crypto/ssh/terminal"
)

// The --ask option,
//
//	pty --ask [-q] [-t DURATION] SUBJECT NAME [ARG]
//
// makes a request of pty (see request.go) for programs, shell scripts above
// all, that would rather not handle the terminal themselves.  It writes the
// request to its terminal, /dev/tty, and reads the reply from it, as any
// program would.  It does not use the session's socket or anything in the
// environment, so it works wherever its output reaches a pty: in a session,
// or on another machine reached by ssh from one.  The pty that answers is the
// nearest one, which need not be this binary or on this machine.
//
// The payload of an ok reply is written to the standard output, followed by
// a newline if it has none.  Everything else is told by the exit status, and
// by a message on the standard error unless -q is given.
//
// Whatever was typed ahead of the reply is read with it and lost: there is
// no way to put it back.
const (
	askOK       = 0 // pty answered, with the status ok
	askRefused  = 1 // pty answered, with any other status
	askNoPty    = 2 // the terminal answered the DA: there is no pty
	askNoAnswer = 3 // nothing answered in time
	askFailed   = 4 // the request could not be made, or the reply not read
	askUnset    = 5 // pty answered, with the status unset
)

const (
	// askReplyLimit is the longest reply read.
	askReplyLimit = maxMessage

	// daReplyIntro starts a terminal's answer to a Primary DA.
	daReplyIntro = "\033[?"
)

// An askAnswer is what came of a request.
type askAnswer struct {
	result  int    // askOK, askRefused, askUnset, askNoPty, askNoAnswer or askFailed
	status  string // the reply's status, if pty answered
	payload []byte // the reply's payload, decoded
	err     error  // why, if result is askFailed
}

// hasOption reports whether option, such as "--ask", is among args, the
// arguments of the pty command, and returns args without it.  Only the
// arguments before a "--" are looked at.
//
// It is for the options that main acts on before anything else, because
// they need none of what the rest of pty does first and must work in a
// session's shell, where the rest of pty refuses to run.
func hasOption(args []string, option string) ([]string, bool) {
	for i, a := range args {
		switch a {
		case "--":
			return args, false
		case option:
			return append(append([]string{}, args[:i]...), args[i+1:]...), true
		}
	}
	return args, false
}

// askOptions are the options that follow --ask.
type askOptions struct {
	Quiet   bool          `getopt:"--quiet -q            print no message for exit statuses 1, 2, 3 and 5"`
	Timeout time.Duration `getopt:"--timeout -t=DURATION how long to wait for an answer"`
	Help    bool          `getopt:"--help                print this help"`
}

// askHelpText follows the usage in the help for --ask.
const askHelpText = `
Ask the nearest pty a question through the terminal, and print the answer.
SUBJECT and NAME say which question; some questions take an ARG.

Exit status:
  0  pty answered, with the status ok
  1  pty answered with some other status
  2  there is no pty: the terminal answered instead
  3  nothing answered in time
  4  it could not ask: no terminal, or bad arguments
  5  pty answered with the status unset: what was asked for has no value

To tell whether you are under pty:
  if pty --ask -q server ayt; then ...

To see which build the session's server is, and which the pty attached to
the terminal you are typing in (pty --version is for the pty you run):
  pty --ask server version
  pty --ask client version

To get the session's name, or how many terminals are attached to it:
  pty --ask server name
  pty --ask server clients

To get an environment variable of the terminal you are typing in, if its pty
gives that one out (see requests: env: in the README):
  DISPLAY=$(pty --ask client env DISPLAY)
`

// newAskOptions returns the options for --ask with their defaults, a
// function that sets them from the arguments that follow --ask and returns
// the arguments left, and a function that writes the usage line and the list
// of options.
func newAskOptions() (opts *askOptions, parse func([]string) ([]string, error), usage func(io.Writer)) {
	i, set := options.RegisterNew("pty --ask", &askOptions{Timeout: 2 * time.Second})
	set.SetProgram("pty --ask")
	set.SetParameters("SUBJECT NAME [ARG]")
	parse = func(args []string) ([]string, error) {
		// Getopt takes the first argument to be the program's name.
		if err := set.Getopt(append([]string{"pty --ask"}, args...), nil); err != nil {
			return nil, err
		}
		return set.Args(), nil
	}
	return i.(*askOptions), parse, set.PrintUsage
}

// askHelp writes the help for --ask to w.
func askHelp(w io.Writer) {
	_, _, usage := newAskOptions()
	usage(w)
	io.WriteString(w, askHelpText)
}

// askMain makes the request that args, the arguments of the pty command
// without the --ask, describe.  It returns the exit status.
func askMain(args []string) int {
	// Wherever it is: "pty --help --ask" and "pty --ask --help" both
	// mean the help for --ask.
	if _, ok := hasOption(args, "--help"); ok {
		askHelp(os.Stdout)
		return askOK
	}
	opts, parse, usage := newAskOptions()
	fail := func(format string, v ...interface{}) int {
		fmt.Fprintf(os.Stderr, "pty --ask: "+format+"\n", v...)
		return askFailed
	}
	// misuse prints the usage line and where the rest of the help is.
	misuse := func() int {
		var b strings.Builder
		usage(&b)
		line, _, _ := strings.Cut(b.String(), "\n")
		fmt.Fprintf(os.Stderr, "%s\nTry \"pty --ask --help\".\n", line)
		return askFailed
	}
	args, err := parse(args)
	if err != nil {
		fail("%v", err)
		return misuse()
	}
	if len(args) < 2 || len(args) > 3 {
		return misuse()
	}
	subject, name, arg := args[0], args[1], strings.Join(args[2:], "")
	switch {
	case !isRequestToken(subject):
		return fail("%q is not a subject: use 1 to %d of a-z, 0-9 and -", subject, requestTokenLimit)
	case !isRequestToken(name):
		return fail("%q is not a name: use 1 to %d of a-z, 0-9 and -", name, requestTokenLimit)
	case !isAskArg(arg):
		return fail("the argument has a control character in it")
	case len(askRequest(subject, name, arg)) > requestLimit:
		return fail("the request is longer than %d bytes", requestLimit)
	case opts.Timeout <= 0:
		return fail("the timeout must be more than 0")
	}

	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return fail("no terminal: %v", err)
	}
	a := askTTY(tty, subject, name, arg, opts.Timeout)

	switch a.result {
	case askOK:
		out := a.payload
		if len(out) > 0 && out[len(out)-1] != '\n' {
			out = append(out, '\n')
		}
		os.Stdout.Write(out)
		return askOK
	case askFailed:
		return fail("%v", a.err)
	}
	if !opts.Quiet {
		switch a.result {
		case askRefused, askUnset:
			fmt.Fprintf(os.Stderr, "pty --ask: %s;%s: %s\n", subject, name, a.status)
		case askNoPty:
			fmt.Fprintf(os.Stderr, "pty --ask: there is no pty; the terminal answered\n")
		case askNoAnswer:
			fmt.Fprintf(os.Stderr, "pty --ask: no answer in %v\n", opts.Timeout)
		}
	}
	return a.result
}

// isAskArg reports whether arg can be the argument of a request: a control
// character would end the request early.
func isAskArg(arg string) bool {
	for i := 0; i < len(arg); i++ {
		if arg[i] < ' ' || arg[i] == 0x7f {
			return false
		}
	}
	return true
}

// askRequest returns the request for subject and name, with arg if it is
// not empty.
func askRequest(subject, name, arg string) []byte {
	req := requestIntro + ";" + subject + ";" + name
	if arg != "" {
		req += ";" + arg
	}
	return []byte(req + "\007" + requestDA)
}

// askTTY makes the request of whatever tty, a terminal, leads to.  The
// terminal is put in raw mode while it waits, so that the reply is neither
// echoed nor held until a newline, and put back before askTTY returns or the
// program is killed.
func askTTY(tty *os.File, subject, name, arg string, timeout time.Duration) askAnswer {
	fd := int(tty.Fd())
	state, err := terminal.MakeRaw(fd)
	if err != nil {
		return askAnswer{result: askFailed, err: fmt.Errorf("setting the terminal: %v", err)}
	}
	sig := make(chan os.Signal, 1)
	done := make(chan struct{})
	signal.Notify(sig, syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		select {
		case <-sig:
			terminal.Restore(fd, state)
			os.Exit(askFailed)
		case <-done:
		}
	}()
	defer func() {
		signal.Stop(sig)
		close(done)
		terminal.Restore(fd, state)
	}()
	return askStream(tty, subject, name, arg, timeout)
}

// askStream writes the request to rw and returns what is read from it in answer,
// waiting at most timeout.
//
// A terminal cannot be read with a deadline, so a goroutine does the
// reading, and when askStream returns it is still reading: it takes whatever comes
// next.  That is of no account to a program that is about to exit.
func askStream(rw io.ReadWriter, subject, name, arg string, timeout time.Duration) askAnswer {
	// In one write, so that nothing else's output parts the request
	// from its DA.
	if _, err := rw.Write(askRequest(subject, name, arg)); err != nil {
		return askAnswer{result: askFailed, err: fmt.Errorf("writing the request: %v", err)}
	}
	type chunk struct {
		data []byte
		err  error
	}
	ch := make(chan chunk, 16)
	go func() {
		for {
			buf := make([]byte, 4096)
			n, err := rw.Read(buf)
			ch <- chunk{buf[:n], err}
			if err != nil {
				return
			}
		}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var in []byte
	for {
		select {
		case <-timer.C:
			return askAnswer{result: askNoAnswer}
		case c := <-ch:
			in = append(in, c.data...)
			if a, ok := findAnswer(in, subject, name); ok {
				return a
			}
			if c.err != nil {
				return askAnswer{result: askFailed, err: fmt.Errorf("reading the reply: %v", c.err)}
			}
		}
	}
}

// findAnswer looks in in, everything read since the request was made, for
// the answer to the request for subject and name: pty's reply, or a
// terminal's answer to the DA.  It returns false if neither is there yet, or
// not all of it.  Anything else in in, such as what the user typed, is passed
// over.
func findAnswer(in []byte, subject, name string) (askAnswer, bool) {
	for {
		i := bytes.IndexByte(in, '\033')
		if i < 0 {
			return askAnswer{}, false
		}
		in = in[i:]
		for _, intro := range []string{requestIntro + ";", daReplyIntro} {
			if len(in) < len(intro) && strings.HasPrefix(intro, string(in)) {
				// It may be the start of an answer.
				return askAnswer{}, false
			}
		}
		switch {
		case bytes.HasPrefix(in, []byte(requestIntro+";")):
			a, n, ok := parseReply(in, subject, name)
			if ok {
				return a, true
			}
			if n == 0 {
				return askAnswer{}, false
			}
			in = in[n:]
		case bytes.HasPrefix(in, []byte(daReplyIntro)):
			n := len(daReplyIntro)
			for n < len(in) && (in[n] >= '0' && in[n] <= '9' || in[n] == ';') {
				n++
			}
			if n == len(in) {
				return askAnswer{}, false
			}
			if in[n] == 'c' {
				return askAnswer{result: askNoPty}, true
			}
			in = in[n:]
		default:
			in = in[1:]
		}
	}
}

// parseReply looks at in, which starts with the start of a reply.  If it is
// the whole reply to the request for subject and name it returns the answer
// and true.  Otherwise it returns how much of in to pass over: a reply to
// some other request, or one that was aborted or is too long.  That is 0 if
// more of the reply has yet to arrive.
func parseReply(in []byte, subject, name string) (a askAnswer, n int, ok bool) {
	start := len(requestIntro) + 1
	end := -1 // where the body ends
loop:
	for n = start; n < len(in); n++ {
		switch {
		case in[n] == '\007':
			end = n
			n++
			break loop
		case in[n] != '\033':
		case n+1 == len(in):
			return a, 0, false
		case in[n+1] == '\\':
			end = n
			n += 2
			break loop
		default:
			// Aborted by an ESC, which starts something else.
			return a, n, false
		}
	}
	if end < 0 {
		if len(in) > askReplyLimit {
			return a, start, false
		}
		return a, 0, false
	}
	f := strings.SplitN(string(in[start:end]), ";", 4)
	if len(f) != 4 {
		return a, n, false
	}
	bad := f[0] == "" && f[1] == "" && f[2] == statusBad
	if !bad && (f[0] != subject || f[1] != name) {
		return a, n, false
	}
	payload, err := base64.StdEncoding.DecodeString(f[3])
	if err != nil {
		return askAnswer{result: askFailed, err: fmt.Errorf("the reply's payload is not base64: %v", err)}, n, true
	}
	a = askAnswer{result: askRefused, status: f[2], payload: payload}
	switch a.status {
	case statusOK:
		a.result = askOK
	case statusUnset:
		a.result = askUnset
	}
	return a, n, true
}
