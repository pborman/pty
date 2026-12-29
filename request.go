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
	"strconv"
	"strings"

	"github.com/pborman/pty/log"
)

// A program running in a session can ask pty itself a question.  It writes,
// as output,
//
//	ESC ] 7717 ; pty ; SUBJECT ; NAME [ ; ARG ] TERM ESC [ c
//
// where TERM is BEL or ST (ESC \), SUBJECT and NAME are each 1 to 32
// characters of [a-z0-9-], and ARG is anything an OSC may hold.  The server
// removes the request from the output, so that neither the clients nor the
// record see it, and types the reply into the shell's input:
//
//	ESC ] 7717 ; pty ; SUBJECT ; NAME ; STATUS ; BASE64 TERM
//
// TERM is the one the request used.  STATUS is one of the status constants
// below, and BASE64 (standard encoding, possibly empty) is the payload.
// Replies are typed in the order the requests were made.  They do not go
// through answer.go, which deals with what terminals answer.
//
// The server answers a request about itself from what it already knows; no
// client is involved, and there need not be one.  A request about the
// client may be one only the client can answer.  The server then asks the
// primary client and waits a short time for its answer (see env.go), which
// is part of the protocol between client and server (see version.go).  The
// replies to later requests wait behind it.
//
// The ESC [ c, a Primary DA, is part of the request and must be the next
// three bytes of the output after TERM.  It has two uses:
//
//   - Where there is no pty, the terminal ignores the OSC and answers the DA,
//     so the program is not left waiting.
//   - A pty OSC without the DA is removed but not answered.  A pty server too
//     old to know about requests records the OSC but not the DA, and
//     replays the OSC to each client that attaches.  If that client is
//     itself in a session of ours the replay arrives here, long after whoever
//     asked has gone.  Likewise a reply that is echoed is not answered.
//
// Only an OSC that is terminated is a request.  One that is aborted (see
// oscTerms) is passed on as it came.
//
// The requests entry of config.yaml (see RequestsConfig) can turn requests
// off.  A request that is disabled is still removed and answered, with the
// status disabled.  With requests off altogether the server does none of
// this: output is not looked at for requests, and they pass to the clients
// and the record like any other output, as they do through a server from
// before requests existed.
const (
	requestIntro = "\033]7717;pty"
	requestDA    = "\033[c"

	// requestLimit is the most bytes held of a request between
	// requestIntro and its terminator.  A longer one is dropped whole,
	// with its DA, and is not answered.
	requestLimit = 4096

	// requestTokenLimit is the longest SUBJECT or NAME.
	requestTokenLimit = 32

	// replyQueueLimit is the most replies waiting for the program to read
	// its input.  Replies past it are dropped.
	replyQueueLimit = 64
)

// The statuses of a reply.
const (
	statusOK        = "ok"
	statusUnknown   = "unknown"   // no such subject or name
	statusBad       = "bad"       // the request does not fit the grammar
	statusNoClient  = "noclient"  // about the client, but none is attached
	statusNoPrimary = "noprimary" // about the client, but none is primary
	statusDisabled  = "disabled"  // turned off in config.yaml
	statusUnset     = "unset"     // what was asked for has no value
	statusDenied    = "denied"    // the client does not give that out
	statusNoAnswer  = "noanswer"  // the client is too old to be asked, or did not answer
)

// clientSubject is the subject of requests about the primary client.  Its
// handlers are only called when there is one.
const clientSubject = "client"

// A requestAnswer is a handler's answer to a request: the status and payload
// of the reply or, if they have to be waited for, the function that returns
// them.
type requestAnswer struct {
	status  string
	payload []byte

	// wait, if it is not nil, is called for the status and payload when
	// the reply's turn to be typed comes.  It is called by runReplies,
	// with no lock held, and may block for a short time.
	wait func() (status string, payload []byte)
}

// answerOK returns the answer with the status ok and payload.
func answerOK(payload []byte) requestAnswer {
	return requestAnswer{status: statusOK, payload: payload}
}

// A requestHandler answers a request with the argument arg ("" if it had
// none).  It is called with s.mu held, on the goroutine that reads the
// shell's output, so it must not block.
type requestHandler func(s *Shell, arg string) requestAnswer

// requestHandlers holds the handler for each request, by subject and name.
var requestHandlers = map[string]map[string]requestHandler{
	"server": {
		// Are you there?
		"ayt": func(*Shell, string) requestAnswer { return answerOK(nil) },

		// Which build is the server?  The answer is what pty
		// --version prints (see build.go), for this process.
		"version": func(*Shell, string) requestAnswer { return answerOK([]byte(thisBuild)) },

		// What is the session called?  The shell has the name in
		// _PTY_NAME, but a program on a machine reached by ssh from
		// the session does not.
		"name": func(s *Shell, _ string) requestAnswer {
			return answerOK([]byte(s.session.Name))
		},

		// How many clients are attached?  The answer is the number
		// in decimal: those that noclient is about and that the
		// list command shows, primary or not.
		"clients": func(s *Shell, _ string) requestAnswer {
			return answerOK([]byte(strconv.Itoa(len(s.clients))))
		},
	},
	clientSubject: {
		// Which build is the primary client?  It said when it
		// attached, unless it is too old to (see build.go).
		"version": func(s *Shell, _ string) requestAnswer {
			build := s.primary.Build()
			if build == "" {
				return requestAnswer{status: statusNoAnswer}
			}
			return answerOK([]byte(build))
		},

		// What is the primary client's environment variable arg?
		// See env.go.
		"env": envRequest,
	},
}

// A RequestsConfig is the requests entry of config.yaml:
//
//	requests:
//	  enabled: false
//	  disable:
//	    - client
//	    - server;ayt
//	  env:
//	    - SSH_CONNECTION
//
// Enabled false turns requests off altogether; leaving it out is the same as
// true.  Each entry of Disable is SUBJECT;NAME, for one request, or SUBJECT,
// for every request with that subject, including any added later.  The
// server goes by Enabled and Disable as they were when the session was made.
//
// Env is the client's: the variables it gives out to client;env, which it
// reads again whenever it is asked (see env.go).
type RequestsConfig struct {
	Enabled *bool    `yaml:"enabled"`
	Disable []string `yaml:"disable"`
	Env     []string `yaml:"env"`
}

// A requestPolicy is a compiled RequestsConfig.
type requestPolicy struct {
	off      bool            // requests are not looked for at all
	disabled map[string]bool // by "SUBJECT" and by "SUBJECT;NAME"
}

// requestRules is the policy in config.yaml.  It is set when the
// configuration is read, and each Shell takes a copy when it is made.
var requestRules requestPolicy

// compileRequests returns the policy c describes.  An entry of Disable need
// not name a request this pty knows: config.yaml is read by every pty,
// whatever its age.
func compileRequests(c RequestsConfig) (requestPolicy, error) {
	p := requestPolicy{off: c.Enabled != nil && !*c.Enabled}
	for _, d := range c.Disable {
		subject, name, both := strings.Cut(d, ";")
		if !isRequestToken(subject) || both && !isRequestToken(name) {
			return requestPolicy{}, fmt.Errorf("requests: disable: %q is not SUBJECT or SUBJECT;NAME", d)
		}
		if p.disabled == nil {
			p.disabled = map[string]bool{}
		}
		p.disabled[d] = true
	}
	return p, nil
}

// A ptyRequest is a request that had its DA.
type ptyRequest struct {
	subject string // "" if the request is bad
	name    string // "" if the request is bad
	arg     string
	term    string // the terminator, BEL or ST
}

// parseRequest returns the request with body, the bytes between requestIntro
// and term.
func parseRequest(body, term string) ptyRequest {
	// Body is empty or starts with a semicolon, so parts[0] is empty.
	parts := strings.SplitN(body, ";", 4)
	if len(parts) < 3 || !isRequestToken(parts[1]) || !isRequestToken(parts[2]) {
		return ptyRequest{term: term}
	}
	r := ptyRequest{subject: parts[1], name: parts[2], term: term}
	if len(parts) == 4 {
		r.arg = parts[3]
	}
	return r
}

func isRequestToken(s string) bool {
	if len(s) == 0 || len(s) > requestTokenLimit {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

// reply returns the reply to r.
func (r ptyRequest) reply(status string, payload []byte) []byte {
	return []byte(requestIntro + ";" + r.subject + ";" + r.name + ";" + status + ";" +
		base64.StdEncoding.EncodeToString(payload) + r.term)
}

// The states of a requestFilter.
type requestState int

const (
	requestNone    = requestState(iota) // ordinary output, or part of requestIntro
	requestBody                         // requestIntro seen; collecting the body
	requestWantsDA                      // the OSC is complete; the DA must be next
)

// A requestFilter removes requests from the shell's output.  A request may be
// split across reads, so the filter keeps state between calls to Filter.
type requestFilter struct {
	state   requestState
	matched int    // bytes of requestIntro or requestDA matched so far
	sawESC  bool   // in the body, an ESC that may start ESC \
	body    []byte // the body collected so far
	tooBig  bool   // the body passed requestLimit and was dropped
	term    string // the terminator, once it has been seen
	out     []byte // reused output buffer
}

// Filter returns in with every request, and every pty OSC without a DA,
// removed.  It calls request with each request.  The returned slice is only
// valid until the next call to Filter or Flush.
//
// Bytes that may yet turn out to be part of a request are held until the next
// call.  If they are not, they are returned then, unchanged and in order.
func (f *requestFilter) Filter(in []byte, request func(ptyRequest)) []byte {
	f.out = f.out[:0]
	for i := 0; i < len(in); {
		c := in[i]
		switch f.state {
		case requestNone:
			switch {
			case f.matched == 0:
				x := bytes.IndexByte(in[i:], requestIntro[0])
				if x < 0 {
					f.out = append(f.out, in[i:]...)
					return f.out
				}
				f.out = append(f.out, in[i:i+x]...)
				i += x + 1
				f.matched = 1
			case f.matched < len(requestIntro) && c == requestIntro[f.matched]:
				f.matched++
				i++
			case f.matched == len(requestIntro) && strings.IndexByte(";\007\030\032\033", c) >= 0:
				// Ours, or it ends here.  Look at c as part
				// of the body.
				f.matched = 0
				f.state = requestBody
			default:
				// Release the false start and look at c afresh.
				f.out = append(f.out, requestIntro[:f.matched]...)
				f.matched = 0
			}

		case requestBody:
			switch {
			case f.sawESC && c == '\\':
				f.wantDA("\033\\")
				i++
			case f.sawESC:
				// Aborted by the ESC, which starts whatever c
				// is part of, perhaps another request.
				f.abort()
				f.matched = 1
			case c == '\007':
				f.wantDA("\007")
				i++
			case c == '\030' || c == '\032':
				if !f.tooBig {
					f.body = append(f.body, c)
				}
				f.abort()
				i++
			case c == '\033':
				f.sawESC = true
				i++
			default:
				if len(f.body) >= requestLimit {
					f.body = f.body[:0]
					f.tooBig = true
				}
				if !f.tooBig {
					f.body = append(f.body, c)
				}
				i++
			}

		case requestWantsDA:
			if c == requestDA[f.matched] {
				f.matched++
				i++
				if f.matched == len(requestDA) {
					f.finish(request)
				}
				break
			}
			// There is no DA, so there is no reply.  An ESC may
			// start a request.
			matched := f.matched
			f.reset()
			if matched == 1 {
				f.matched = 1
			} else {
				f.out = append(f.out, requestDA[:matched]...)
			}
		}
	}
	return f.out
}

// wantDA notes that the OSC ended with term.
func (f *requestFilter) wantDA(term string) {
	f.state = requestWantsDA
	f.sawESC = false
	f.term = term
}

// abort releases an OSC that was aborted, unless it was too big to keep.
func (f *requestFilter) abort() {
	if !f.tooBig {
		f.out = append(f.out, requestIntro...)
		f.out = append(f.out, f.body...)
	}
	f.reset()
}

func (f *requestFilter) finish(request func(ptyRequest)) {
	if f.tooBig {
		log.Warnf("request: more than %d bytes, dropped", requestLimit)
		f.reset()
		return
	}
	r := parseRequest(string(f.body), f.term)
	f.reset()
	request(r)
}

func (f *requestFilter) reset() {
	f.state = requestNone
	f.matched = 0
	f.sawESC = false
	f.body = f.body[:0]
	f.tooBig = false
	f.term = ""
}

// Flush returns the bytes that are held, when no more output is coming.  The
// start of a pty OSC that never ended is dropped.
func (f *requestFilter) Flush() []byte {
	f.out = f.out[:0]
	switch f.state {
	case requestNone:
		f.out = append(f.out, requestIntro[:f.matched]...)
	case requestWantsDA:
		f.out = append(f.out, requestDA[:f.matched]...)
	}
	f.reset()
	return f.out
}

// Break abandons a pty OSC that has not ended, discarding what is held of it,
// and reports whether there was one.  It is EscapeBuffer.Break for the
// filter: without it a program that died part way through a request could
// keep all later output from the clients and the record.
func (f *requestFilter) Break() bool {
	if f.state != requestBody {
		return false
	}
	f.reset()
	return true
}

// A queuedReply is the reply to a request, waiting for runReplies to type
// it.
type queuedReply struct {
	r ptyRequest
	a requestAnswer
}

// answerRequest queues the reply to r.  S.mu must be held.  It never blocks:
// it is called by the goroutine that reads the shell's output, and a program
// that is writing output may not read its input until the output is taken.
func (s *Shell) answerRequest(r ptyRequest) {
	select {
	case s.replies <- queuedReply{r, s.handleRequest(r)}:
		s.dropping = false
	default:
		// Log just the first of a run, as there may be thousands.
		if !s.dropping {
			log.Warnf("request %s;%s: %d replies are waiting to be read; dropping replies", r.subject, r.name, replyQueueLimit)
		}
		s.dropping = true
	}
}

// handleRequest returns the answer to r.  S.mu must be held.
func (s *Shell) handleRequest(r ptyRequest) requestAnswer {
	if r.subject == "" {
		return requestAnswer{status: statusBad}
	}
	// Disabled comes before unknown, so that a disabled request does
	// not tell whether this pty knows it.
	if s.policy.disabled[r.subject] || s.policy.disabled[r.subject+";"+r.name] {
		return requestAnswer{status: statusDisabled}
	}
	h := requestHandlers[r.subject][r.name]
	if h == nil {
		return requestAnswer{status: statusUnknown}
	}
	if r.subject == clientSubject && s.primary == nil {
		if len(s.clients) == 0 {
			return requestAnswer{status: statusNoClient}
		}
		return requestAnswer{status: statusNoPrimary}
	}
	return h(s, r.arg)
}

// runReplies writes queued replies to the shell's input, in the order their
// requests were made, until the shell is done.  Only this goroutine waits:
// for a client that is being asked, and for a program that is not reading.
func (s *Shell) runReplies() {
	for {
		select {
		case <-s.done:
			return
		case q := <-s.replies:
			status, payload := q.a.status, q.a.payload
			if q.a.wait != nil {
				status, payload = q.a.wait()
			}
			s.Write(q.r.reply(status, payload)) // logs any error
		}
	}
}
