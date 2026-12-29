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
	"fmt"
	"io/ioutil"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/pborman/pty/log"
	yaml "gopkg.in/yaml.v2"
)

// The request client;env;NAME (see request.go) asks for the value of the
// environment variable NAME in the primary client.  A shell that has been in
// a session for weeks still has the SSH_CONNECTION and DISPLAY of the login
// that started it; this is how it learns those of the terminal it is being
// used from now.
//
// The server does not know a client's environment, so it asks: it sends the
// client an askEnvMessage,
//
//	ID NUL NAME
//
// and the client answers with an envMessage,
//
//	ID NUL STATUS NUL VALUE
//
// where ID is the decimal number the server chose, STATUS is statusOK,
// statusUnset or statusDenied, and VALUE is empty unless STATUS is statusOK.
// Both kinds need versionEnv.  A client too old for them is not asked, and
// one that does not answer within envAnswerTimeout is given up on; either
// way the reply to the request is statusNoAnswer.
//
// The client decides what it gives out.  It answers only for the names that
// match an entry of the env list of requests in config.yaml,
//
//	requests:
//	  env:
//	    - SSH_CONNECTION
//	    - LC_*
//
// which is empty unless the user fills it in.  The entries are shell
// patterns (path.Match) that must match the whole name.  Anything that can
// write to the terminal and read from it can make the request, a program on
// a machine reached by ssh from the session included, so the list is the
// only thing between such a program and the client's environment.
//
// The client reads the list from config.yaml again whenever it is asked and
// the file has changed (see envList), so the user need not attach again to
// change it.  Nothing else in the file is read again.
const (
	// envValueLimit is the longest value a client gives out.  The reply
	// is typed into the shell's input, and if whoever asked has gone it
	// arrives at the shell's prompt.
	envValueLimit = 32 << 10
)

// envAnswerTimeout is how long, as a time.Duration, the server waits for a
// client to answer an askEnvMessage: a second, which is less than pty --ask
// waits for its reply.  Tests change it.
var envAnswerTimeout atomic.Int64

func init() { envAnswerTimeout.Store(int64(time.Second)) }

// isEnvName reports whether name can be the name of an environment variable.
func isEnvName(name string) bool {
	return name != "" && strings.IndexAny(name, "=\000") < 0
}

// checkEnvPatterns returns an error if one of patterns, the env list of
// config.yaml, is not a pattern.
func checkEnvPatterns(patterns []string) error {
	for _, p := range patterns {
		if p == "" {
			return fmt.Errorf("requests: env: an entry is empty")
		}
		if _, err := path.Match(p, ""); err != nil {
			return fmt.Errorf("requests: env: %q is not a pattern", p)
		}
	}
	return nil
}

// A fileStamp is what is compared to tell whether a file has changed.  The
// zero value is the stamp of a file that does not exist.
type fileStamp struct {
	exists bool
	ino    uint64
	size   int64
	mtime  time.Time
}

// stampFile returns the stamp of file.  A file that does not
// exist is not an error.
func stampFile(file string) (fileStamp, error) {
	fi, err := os.Stat(file)
	switch {
	case os.IsNotExist(err):
		return fileStamp{}, nil
	case err != nil:
		return fileStamp{}, err
	}
	st := fileStamp{exists: true, size: fi.Size(), mtime: fi.ModTime()}
	if sys, ok := fi.Sys().(*syscall.Stat_t); ok {
		st.ino = uint64(sys.Ino)
	}
	return st, nil
}

// An envList is the env list of config.yaml as a client holds it: the
// patterns, and the stamp of the file they were read from.
type envList struct {
	mu       sync.Mutex
	stamp    fileStamp
	known    bool // stamp is that of the file patterns came from
	patterns []string
}

// clientEnv is the env list of this process.  ReadConfig sets it.
var clientEnv envList

// set records patterns as the list read from the file with stamp.  The
// stamp must have been taken before the file was read: if the file changed
// in between, the next refresh then reads it again.
func (l *envList) set(stamp fileStamp, patterns []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stamp = stamp
	l.known = true
	l.patterns = patterns
}

// refresh reads the list from config.yaml again if the file is not the one
// the list came from: it has a different inode, size or modification time,
// or it has appeared or gone.  A file that cannot be read, or whose list is
// wrong, leaves the list empty: were the old list kept, a mistake made while
// taking a name off it would leave the name on it.
func (l *envList) refresh() {
	l.mu.Lock()
	defer l.mu.Unlock()
	file := configPath()
	stamp, err := stampFile(file)
	if err != nil {
		log.Warnf("env list: %v; giving out no variables", err)
		l.known = false
		l.patterns = nil
		return
	}
	if l.known && stamp == l.stamp {
		return
	}
	l.stamp = stamp
	l.known = true
	l.patterns = nil
	if !stamp.exists {
		log.Infof("env list: %s is gone; giving out no variables", file)
		return
	}
	patterns, err := readEnvPatterns(file)
	if err != nil {
		log.Warnf("env list: %v; giving out no variables", err)
		return
	}
	log.Infof("env list: read again from %s: %q", file, patterns)
	l.patterns = patterns
}

// readEnvPatterns returns the env list in file, a configuration file.  Only
// that list is looked at; what else is in the file need only be YAML.
func readEnvPatterns(file string) ([]string, error) {
	data, err := ioutil.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var c struct {
		Requests struct {
			Env []string `yaml:"env"`
		} `yaml:"requests"`
	}
	if err := yaml.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("%s: %v", file, err)
	}
	if err := checkEnvPatterns(c.Requests.Env); err != nil {
		return nil, fmt.Errorf("%s: %v", file, err)
	}
	return c.Requests.Env, nil
}

// allows reports whether the list has a pattern that matches name.
func (l *envList) allows(name string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, p := range l.patterns {
		if ok, _ := path.Match(p, name); ok {
			return true
		}
	}
	return false
}

// lookup returns the status and value a client gives for the variable name.
// A name the list does not allow is denied whether or not it is set, so the
// answer does not tell which.
func (l *envList) lookup(name string) (status string, value string) {
	l.refresh()
	if !isEnvName(name) || !l.allows(name) {
		return statusDenied, ""
	}
	value, ok := os.LookupEnv(name)
	switch {
	case !ok:
		return statusUnset, ""
	case len(value) > envValueLimit:
		log.Warnf("env: %s is %d bytes, more than the %d given out", name, len(value), envValueLimit)
		return statusDenied, ""
	}
	return statusOK, value
}

// answerEnv is the client's answer to msg, the payload of an askEnvMessage.
func answerEnv(w *MessengerWriter, msg []byte) {
	id, name, ok := bytes.Cut(msg, []byte{0})
	if !ok {
		log.Warnf("askEnvMessage %q has no name", msg)
		return
	}
	status, value := clientEnv.lookup(string(name))
	log.Infof("asked for the variable %q: %s", name, status)
	w.Send(envMessage, []byte(string(id)+"\000"+status+"\000"+value))
}

// An envWait is the server waiting for a client's envMessage.
type envWait struct {
	id     uint64
	client *Client
	ch     chan envAnswer // has room for one
}

// An envAnswer is what an envMessage held.
type envAnswer struct {
	status string
	value  []byte
}

// envRequest is the requestHandler of client;env.
func envRequest(s *Shell, name string) requestAnswer {
	if !isEnvName(name) {
		return requestAnswer{status: statusBad}
	}
	// The shell's value of a forwarded variable is the forwarder's
	// socket, which serves whichever client is primary.  The client's
	// own value would work only until another client took the session.
	if sock, ok := ForwarderSocket(name); ok {
		return requestAnswer{status: statusOK, payload: []byte(sock)}
	}
	c := s.primary
	return requestAnswer{wait: func() (string, []byte) { return s.askEnv(c, name) }}
}

// askEnv asks the client c for its variable name and returns the status and
// payload of the reply.  It waits for the answer, so it is called with no
// lock held, by runReplies.
func (s *Shell) askEnv(c *Client, name string) (string, []byte) {
	if !c.peer.Supports(versionEnv) {
		log.Infof("env %s: client %s is too old to be asked", name, c.Name())
		return statusNoAnswer, nil
	}
	w := &envWait{client: c, ch: make(chan envAnswer, 1)}
	unlock := s.mu.Lock("askEnv")
	s.envID++
	w.id = s.envID
	s.envWait = w
	unlock()
	defer func() {
		unlock := s.mu.Lock("askEnv done")
		s.envWait = nil
		unlock()
	}()

	c.Send(askEnvMessage, []byte(strconv.FormatUint(w.id, 10)+"\000"+name))
	timeout := time.Duration(envAnswerTimeout.Load())
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case a := <-w.ch:
		return a.status, a.value
	case <-t.C:
		log.Warnf("env %s: client %s did not answer in %v", name, c.Name(), timeout)
	case <-c.quit:
		log.Infof("env %s: client %s went away", name, c.Name())
	case <-s.done:
	}
	return statusNoAnswer, nil
}

// envAnswered hands msg, the payload of an envMessage from the client c, to
// whoever is waiting for it.  An answer that is late, or from a client that
// was not asked, is dropped.
func (s *Shell) envAnswered(c *Client, msg []byte) {
	f := bytes.SplitN(msg, []byte{0}, 3)
	if len(f) != 3 {
		log.Warnf("envMessage %q from client %s is not ID, STATUS and VALUE", msg, c.Name())
		return
	}
	id, err := strconv.ParseUint(string(f[0]), 10, 64)
	status := string(f[1])
	// A status this server does not know is passed on: a later client
	// may have reasons of its own.
	if err != nil || !isRequestToken(status) {
		log.Warnf("envMessage %q from client %s has a bad ID or STATUS", msg, c.Name())
		return
	}
	a := envAnswer{status: status}
	if status == statusOK {
		a.value = append([]byte{}, f[2]...)
	}
	defer s.mu.Lock("envAnswered")()
	w := s.envWait
	if w == nil || w.id != id || w.client != c {
		log.Infof("envMessage %d from client %s is late or was not asked for", id, c.Name())
		return
	}
	select {
	case w.ch <- a:
	default:
	}
}
