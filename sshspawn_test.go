package main

import (
	"os"
	"os/exec"
	"testing"
)

func TestShellQuote(t *testing.T) {
	for _, s := range []string{"plain", "with space", "it's", `a"b`, "!$`\\{}[]<>", "", "new\nline"} {
		out, err := exec.Command("/bin/sh", "-c", "printf %s "+shellQuote(s)).Output()
		if err != nil {
			t.Fatalf("%q: %v", s, err)
		}
		if string(out) != s {
			t.Errorf("shellQuote(%q) round trip = %q", s, out)
		}
	}
}

func TestReadSpawnEnv(t *testing.T) {
	cwd, _ := os.Getwd()
	defer os.Chdir(cwd)
	saved := os.Environ()
	defer func() {
		os.Clearenv()
		for _, kv := range saved {
			for i := 0; i < len(kv); i++ {
				if kv[i] == '=' {
					os.Setenv(kv[:i], kv[i+1:])
					break
				}
			}
		}
	}()
	oldStdin := os.Stdin
	defer func() { os.Stdin = oldStdin }()

	dir := t.TempDir()
	r, w, _ := os.Pipe()
	w.WriteString(dir + "\x00A=1\x00B=two words\x00C=multi\nline\x00D=x=y\x00")
	w.Close()
	os.Stdin = r

	if err := readSpawnEnv(); err != nil {
		t.Fatal(err)
	}
	got, _ := os.Getwd()
	want, _ := os.Stat(dir)
	if g, _ := os.Stat(got); !os.SameFile(g, want) {
		t.Errorf("cwd = %q, want %q", got, dir)
	}
	if n := len(os.Environ()); n != 4 {
		t.Errorf("got %d variables, want 4: %q", n, os.Environ())
	}
	for k, v := range map[string]string{"A": "1", "B": "two words", "C": "multi\nline", "D": "x=y"} {
		if g := os.Getenv(k); g != v {
			t.Errorf("%s = %q, want %q", k, g, v)
		}
	}
}
