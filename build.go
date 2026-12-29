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
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"time"
)

// pty --version says which build of pty this is.  A session's server runs
// for weeks and the client is whatever is installed today, so "which pty is
// this" is a real question.  The answer is for the binary that is run, which
// is the client.  A session's server gives its own in answer to the request
// server;version (see request.go), as "pty --ask server version" shows.
//
// Nothing has to be done at build time: the go command records the commit a
// binary was built from, and whether the source had changes that were not
// committed.  Those builds cannot be told apart by their commit, so the date
// of the binary's file is given too.

// thisBuild describes the build of pty that this process is running.  It is
// worked out when the process starts and not when it is asked for: a server
// is asked weeks later, and by then the file it was started from may have
// been replaced by a newer build, whose date would be the wrong one.
var thisBuild = buildVersion()

// buildVersion returns the description of this build as of now: what pty
// --version prints.
func buildVersion() string {
	info, _ := debug.ReadBuildInfo()
	exe, err := os.Executable()
	var mod time.Time
	if err == nil {
		if fi, err := os.Stat(exe); err == nil {
			mod = fi.ModTime()
		}
	}
	return formatBuild(info, exe, mod)
}

// formatBuild returns the text for a binary with build information info
// (nil if it has none), at the path exe ("" if not known), whose file was
// last changed at mod (zero if not known).
func formatBuild(info *debug.BuildInfo, exe string, mod time.Time) string {
	version, commit, when, goVersion := "", "", "", runtime.Version()
	modified := false
	if info != nil {
		version = info.Main.Version
		if info.GoVersion != "" {
			goVersion = info.GoVersion
		}
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				commit = s.Value
			case "vcs.time":
				when = s.Value
				if t, err := time.Parse(time.RFC3339, s.Value); err == nil {
					when = t.UTC().Format("2006-01-02 15:04:05 UTC")
				}
			case "vcs.modified":
				modified = s.Value == "true"
			}
		}
	}
	if version == "" || version == "(devel)" {
		version = "(unknown version)"
	}
	if len(commit) > 12 {
		commit = commit[:12]
	}

	var b strings.Builder
	fmt.Fprintf(&b, "pty %s\n", version)
	switch {
	case commit == "":
		fmt.Fprintf(&b, "  commit    not recorded in this binary\n")
	case modified:
		fmt.Fprintf(&b, "  commit    %s of %s, with changes not committed\n", commit, when)
	default:
		fmt.Fprintf(&b, "  commit    %s of %s\n", commit, when)
	}
	switch {
	case exe == "":
	case mod.IsZero():
		fmt.Fprintf(&b, "  binary    %s\n", exe)
	default:
		fmt.Fprintf(&b, "  binary    %s, dated %s\n", exe, mod.Format("2006-01-02 15:04:05 MST"))
	}
	fmt.Fprintf(&b, "  protocol  %d\n", protocolVersion)
	fmt.Fprintf(&b, "  go        %s %s/%s\n", goVersion, runtime.GOOS, runtime.GOARCH)
	return b.String()
}
