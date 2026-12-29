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
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

func TestFormatBuild(t *testing.T) {
	tail := fmt.Sprintf("  protocol  %d\n  go        go1.99 %s/%s\n", protocolVersion, runtime.GOOS, runtime.GOARCH)
	info := func(version string, settings ...string) *debug.BuildInfo {
		bi := &debug.BuildInfo{GoVersion: "go1.99"}
		bi.Main.Version = version
		for i := 0; i < len(settings); i += 2 {
			bi.Settings = append(bi.Settings, debug.BuildSetting{Key: settings[i], Value: settings[i+1]})
		}
		return bi
	}
	mod := time.Date(2026, 12, 29, 13, 6, 12, 0, time.UTC)
	const rev = "2c9e6100723be078800c943195761dda8c9aeb92"

	for _, tt := range []struct {
		name string
		info *debug.BuildInfo
		exe  string
		mod  time.Time
		want string
	}{
		{
			"clean",
			info("v1.0.1", "vcs.revision", rev, "vcs.time", "2026-12-29T13:04:54-06:00", "vcs.modified", "false"),
			"/usr/local/bin/pty", mod,
			"pty v1.0.1\n" +
				"  commit    2c9e6100723b of 2026-12-29 19:04:54 UTC\n" +
				"  binary    /usr/local/bin/pty, dated 2026-12-29 13:06:12 UTC\n" + tail,
		},
		{
			"modified",
			info("v1.0.1-0.20261229190454-2c9e6100723b+dirty", "vcs.revision", rev, "vcs.time", "2026-12-29T19:04:54Z", "vcs.modified", "true"),
			"/usr/local/bin/pty", time.Time{},
			"pty v1.0.1-0.20261229190454-2c9e6100723b+dirty\n" +
				"  commit    2c9e6100723b of 2026-12-29 19:04:54 UTC, with changes not committed\n" +
				"  binary    /usr/local/bin/pty\n" + tail,
		},
		{
			"no commit",
			info("(devel)"),
			"", time.Time{},
			"pty (unknown version)\n" +
				"  commit    not recorded in this binary\n" + tail,
		},
	} {
		if got := formatBuild(tt.info, tt.exe, tt.mod); got != tt.want {
			t.Errorf("%s: got\n%s\nwant\n%s", tt.name, got, tt.want)
		}
	}

	// A binary with no build information at all still says something.
	got := formatBuild(nil, "", time.Time{})
	if !strings.HasPrefix(got, "pty (unknown version)\n  commit    not recorded") || !strings.Contains(got, "  go        "+runtime.Version()) {
		t.Errorf("with no build information: got\n%s", got)
	}
	// And the one for this test binary does not fail.
	if got := buildVersion(); !strings.HasPrefix(got, "pty ") || !strings.Contains(got, "  protocol  ") {
		t.Errorf("buildVersion: got\n%s", got)
	}
}

func TestClientBuild(t *testing.T) {
	c := NewClient(&closeBuffer{})
	defer stopClient(c)
	if got := c.Build(); got != "" {
		t.Errorf("a new client has the build %q", got)
	}
	c.SetBuild(nil)
	c.SetBuild([]byte(strings.Repeat("x", buildLimit+1)))
	if got := c.Build(); got != "" {
		t.Errorf("a bad build was kept as %q", got)
	}
	c.SetBuild([]byte("pty v1\n  commit    abc\n"))
	c.SetBuild([]byte(strings.Repeat("x", buildLimit+1)))
	if got := c.Build(); got != "pty v1\n  commit    abc\n" {
		t.Errorf("build is %q", got)
	}
	long := strings.Repeat("x", buildLimit)
	c.SetBuild([]byte(long))
	if got := c.Build(); got != long {
		t.Errorf("a build of %d bytes was not kept", buildLimit)
	}
}
