package main

// The launch options can live in a file (-config FILE) instead of on the
// command line: calibrefast.conf.example shows the format. The systemd unit
// (deploy/systemd/) starts CalibreFast with -config, so changing an option
// is an edit to that file and a restart.
//
// Every option can also be an environment variable, CF_ and its name in
// capitals with "_" for "-" (CF_BASEDIR, CF_ALLOW_WRITES=true), so one
// env file (calibrefast.env) can hold the options and the secrets, for
// Docker (compose.yaml), systemd (EnvironmentFile) or a shell alike. The
// command line wins over the environment, which wins over the file.

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// notInConfig are the flags that run a one-off task and exit, or name the
// config file itself, or say how this process runs: on the command line
// only, neither in the file nor from the environment (a variable left in
// an env file would run the task at every start). The file can still be
// named by CF_CONFIG.
var notInConfig = map[string]bool{
	"config":            true,
	"create-user":       true,
	"admin":             true,
	"empty-recycle-bin": true,
	"build-thumbnails":  true,
	"restore-backup":    true,
	"supervise":         true,
	"healthcheck":       true,
}

// envName is the environment variable for the option name:
// "allow-writes" → CF_ALLOW_WRITES.
func envName(name string) string {
	return "CF_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
}

// applyEnv sets fs's flags that aren't in set (given on the command line)
// from their environment variables, and adds them to set so the config
// file doesn't override them. An empty variable counts as not set.
func applyEnv(fs *flag.FlagSet, set map[string]bool) error {
	var err error
	fs.VisitAll(func(fl *flag.Flag) {
		if err != nil || set[fl.Name] || notInConfig[fl.Name] {
			return
		}
		v := os.Getenv(envName(fl.Name))
		if v == "" {
			return
		}
		if e := fs.Set(fl.Name, v); e != nil {
			err = fmt.Errorf("%s: %v", envName(fl.Name), e)
			return
		}
		set[fl.Name] = true
	})
	return err
}

// applyOptions sets the options from the environment and then the config
// file (-config, or CF_CONFIG), after fs has parsed the command line.
func applyOptions(fs *flag.FlagSet, configPath string) error {
	// Go's flag package stops at the first word that isn't an option, so
	// "-public false" would turn it on and drop everything after it.
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected %q: an on/off option takes its value with \"=\", as in -public=false", fs.Arg(0))
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if err := applyEnv(fs, set); err != nil {
		return err
	}
	if configPath == "" {
		configPath = os.Getenv(envName("config"))
	}
	if configPath == "" {
		return nil
	}
	return applyConfigFile(fs, configPath, set)
}

// applyConfigFile sets fs's flags from the file at path. Each line is
// "name = value" (the flag's name, with or without its dash), or a bare
// "name" for a flag that's on; blank lines and lines starting with # are
// skipped. A value may be in double quotes (Go syntax). Flags given on the
// command line (set) win over the file.
func applyConfigFile(fs *flag.FlagSet, path string, set map[string]bool) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, hasValue := strings.Cut(line, "=")
		name = strings.TrimLeft(strings.TrimSpace(name), "-")
		value = strings.TrimSpace(value)
		where := fmt.Sprintf("%s:%d", path, n)
		fl := fs.Lookup(name)
		switch {
		case fl == nil:
			return fmt.Errorf("%s: unknown option %q", where, name)
		case notInConfig[name]:
			return fmt.Errorf("%s: -%s only works on the command line", where, name)
		case !hasValue:
			if b, ok := fl.Value.(interface{ IsBoolFlag() bool }); !ok || !b.IsBoolFlag() {
				return fmt.Errorf("%s: %q needs a value (%s = …)", where, name, name)
			}
			value = "true"
		case strings.HasPrefix(value, `"`):
			uq, err := strconv.Unquote(value)
			if err != nil {
				return fmt.Errorf("%s: bad quoted value for %q: %v", where, name, err)
			}
			value = uq
		}
		if set[name] {
			continue // the command line wins
		}
		if err := fs.Set(name, value); err != nil {
			return fmt.Errorf("%s: %s: %v", where, name, err)
		}
	}
	return sc.Err()
}
