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
	"fmt"
	"io/ioutil"
	"os"
	"path/filepath"
	"time"

	yaml "gopkg.in/yaml.v2"
)

var config = struct {
	Forward   []string
	Sequences []SequenceConfig // see sequences.go
	Shells    []string
	Requests  RequestsConfig // see request.go

	// CloseTimeout is how long the server waits for a client that is
	// being closed to take its queued output (see clientCloseTimeout).
	// Zero, or leaving it out, keeps the default.
	CloseTimeout time.Duration `yaml:"close_timeout"`
}{}

// configPath returns the path of config.yaml.
func configPath() string {
	return filepath.Join(user.HomeDir, rcdir, "config.yaml")
}

func ReadConfig() error {
	// The stamp is taken before the file is read, so that a change made
	// in between is seen as one later (see envList).
	stamp, err := stampFile(configPath())
	if err != nil {
		return err
	}
	data, err := ioutil.ReadFile(configPath())
	if err != nil {
		if os.IsNotExist(err) {
			clientEnv.set(fileStamp{}, nil)
			return nil
		}
		return err
	}
	if err := yaml.Unmarshal(data, &config); err != nil {
		return err
	}
	if err := checkEnvPatterns(config.Requests.Env); err != nil {
		return err
	}
	clientEnv.set(stamp, config.Requests.Env)
	rules, err := compileSequences(append(append([]SequenceConfig{}, builtinSequences...), config.Sequences...))
	if err != nil {
		return err
	}
	policy, err := compileRequests(config.Requests)
	if err != nil {
		return err
	}
	seqRules = rules
	requestRules = policy
	switch {
	case config.CloseTimeout < 0:
		return fmt.Errorf("close_timeout: %v is negative", config.CloseTimeout)
	case config.CloseTimeout > 0:
		clientCloseTimeout.Store(int64(config.CloseTimeout))
	}
	return nil
}
