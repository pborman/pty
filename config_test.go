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
	"io/ioutil"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestReadConfigMissing(t *testing.T) {
	defer withTempHome(t)()
	old := config
	defer func() { config = old }()
	config.Forward = nil
	if err := ReadConfig(); err != nil {
		t.Fatal(err)
	}
}

func TestReadConfigOK(t *testing.T) {
	defer withTempHome(t)()
	old := config
	defer func() { config = old }()
	dir := filepath.Join(user.HomeDir, rcdir)
	os.MkdirAll(dir, 0700)
	if err := ioutil.WriteFile(filepath.Join(dir, "config.yaml"), []byte("forward:\n  - FOO\n  - BAR\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := ReadConfig(); err != nil {
		t.Fatal(err)
	}
	if len(config.Forward) != 2 || config.Forward[0] != "FOO" || config.Forward[1] != "BAR" {
		t.Errorf("Forward = %q", config.Forward)
	}
}

func TestReadConfigBadYAML(t *testing.T) {
	defer withTempHome(t)()
	old := config
	defer func() { config = old }()
	dir := filepath.Join(user.HomeDir, rcdir)
	os.MkdirAll(dir, 0700)
	if err := ioutil.WriteFile(filepath.Join(dir, "config.yaml"), []byte(":\n  -"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := ReadConfig(); err == nil {
		t.Error("bad yaml succeeded")
	}
}

func TestReadConfigUnreadable(t *testing.T) {
	defer withTempHome(t)()
	dir := filepath.Join(user.HomeDir, rcdir)
	os.MkdirAll(dir, 0700)
	path := filepath.Join(dir, "config.yaml")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := ReadConfig(); err == nil {
		t.Error("directory-as-config succeeded")
	}
}

// TestReadConfigCloseTimeout checks that close_timeout sets how long Close
// waits, that leaving it out keeps the default, and that a negative or
// malformed one is an error.
func TestReadConfigCloseTimeout(t *testing.T) {
	defer withTempHome(t)()
	old := config
	defer func() { config = old }()
	oldTimeout := clientCloseTimeout.Load()
	defer clientCloseTimeout.Store(oldTimeout)

	dir := filepath.Join(user.HomeDir, rcdir)
	os.MkdirAll(dir, 0700)
	read := func(text string) error {
		config.CloseTimeout = 0
		if err := ioutil.WriteFile(filepath.Join(dir, "config.yaml"), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		return ReadConfig()
	}

	if err := read("forward:\n  - FOO\n"); err != nil {
		t.Fatal(err)
	}
	if got := clientCloseTimeout.Load(); got != oldTimeout {
		t.Errorf("without close_timeout: %v, want %v", time.Duration(got), time.Duration(oldTimeout))
	}
	if err := read("close_timeout: 1m30s\n"); err != nil {
		t.Fatal(err)
	}
	if got, want := time.Duration(clientCloseTimeout.Load()), 90*time.Second; got != want {
		t.Errorf("close_timeout: 1m30s gave %v, want %v", got, want)
	}
	for _, bad := range []string{"close_timeout: -1s\n", "close_timeout: soon\n"} {
		if err := read(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
	if got, want := time.Duration(clientCloseTimeout.Load()), 90*time.Second; got != want {
		t.Errorf("a bad close_timeout changed the timeout to %v", got)
	}
}

// TestReadConfigRequests checks the requests entry: that leaving it out
// leaves requests on, what enabled and disable give, and that a malformed
// disable entry is an error that changes nothing.
func TestReadConfigRequests(t *testing.T) {
	defer withTempHome(t)()
	old := config
	defer func() { config = old }()
	oldRules := requestRules
	defer func() { requestRules = oldRules }()
	defer clientEnv.set(fileStamp{}, nil)

	dir := filepath.Join(user.HomeDir, rcdir)
	os.MkdirAll(dir, 0700)
	read := func(text string) error {
		config.Requests = RequestsConfig{}
		if err := ioutil.WriteFile(filepath.Join(dir, "config.yaml"), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		return ReadConfig()
	}
	check := func(text string, off bool, disabled ...string) {
		t.Helper()
		if err := read(text); err != nil {
			t.Errorf("%q: %v", text, err)
			return
		}
		if requestRules.off != off {
			t.Errorf("%q: off is %v, want %v", text, requestRules.off, off)
		}
		if len(requestRules.disabled) != len(disabled) {
			t.Errorf("%q: disabled is %v, want %q", text, requestRules.disabled, disabled)
		}
		for _, d := range disabled {
			if !requestRules.disabled[d] {
				t.Errorf("%q: %q is not disabled", text, d)
			}
		}
	}

	check("forward:\n  - FOO\n", false)
	check("requests:\n  enabled: true\n", false)
	check("requests:\n  enabled: false\n", true)
	check("requests:\n  disable:\n    - client\n    - server;ayt\n", false, "client", "server;ayt")
	// The env list is the client's, and does not change what the server
	// answers.
	check("requests:\n  env:\n    - TERM\n    - LC_*\n    - '*_PROXY'\n", false)
	if !clientEnv.allows("TERM") || !clientEnv.allows("LC_ALL") || !clientEnv.allows("NO_PROXY") || clientEnv.allows("TER") {
		t.Errorf("the env list read is %q", clientEnv.patterns)
	}
	check("requests:\n  enabled: true\n", false)
	if clientEnv.allows("TERM") {
		t.Errorf("with no env list, the list is %q", clientEnv.patterns)
	}

	// A request this pty has never heard of may be disabled.
	check("requests:\n  enabled: false\n  disable:\n    - later;thing\n", true, "later;thing")

	for _, bad := range []string{
		"requests:\n  env:\n    - '[A-Z'\n",
		"requests:\n  env:\n    - ''\n",
		"requests:\n  env: TERM\n",
		// YAML takes a leading * for something of its own.
		"requests:\n  env:\n    - *_PROXY\n",
		"requests:\n  disable:\n    - Server;ayt\n",
		"requests:\n  disable:\n    - server;ayt;arg\n",
		"requests:\n  disable:\n    - ;ayt\n",
		"requests:\n  disable:\n    - server;\n",
		"requests:\n  disable:\n    - ''\n",
		"requests:\n  disable: client\n",
		"requests:\n  enabled: sometimes\n",
	} {
		if err := read(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
	if !requestRules.off || !requestRules.disabled["later;thing"] || len(requestRules.disabled) != 1 {
		t.Errorf("a bad requests entry changed the policy to %+v", requestRules)
	}
}
