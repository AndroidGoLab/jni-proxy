// Package jniservicebindconfig resolves Android jniservice listener settings from
// defaults, durable config, staged launch config, and process environment.
//
// Example: Load keeps transient launcher overrides separate from its durable config file.
package jniservicebindconfig

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
)

// Config contains the jniservice listener host and port.
//
// Example: Config{Listen: "0.0.0.0", Port: "50051"} is the default.
type Config struct {
	Listen string
	Port   string
}

// Parse reads listener values from KEY=VALUE lines without executing shell
// syntax. Unknown keys and comments are ignored.
//
// Example: Parse([]byte("JNISERVICE_PORT=50052\n")) returns port 50052.
func Parse(data []byte) (Config, error) {
	var config Config
	scanner := bufio.NewScanner(bytes.NewReader(data))
	lineNumber := 0
	for scanner.Scan() {
		lineNumber++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return Config{}, fmt.Errorf("line %d: want KEY=VALUE", lineNumber)
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if len(value) >= 2 {
			first, last := value[0], value[len(value)-1]
			if (first == '\'' && last == '\'') || (first == '"' && last == '"') {
				value = value[1 : len(value)-1]
			}
		}
		switch key {
		case "JNISERVICE_LISTEN":
			config.Listen = value
		case "JNISERVICE_PORT":
			config.Port = value
		}
	}
	if err := scanner.Err(); err != nil {
		return Config{}, fmt.Errorf("read listener config: %w", err)
	}
	return config, nil
}

// Load applies the defaults, the selected config file, the optional staged
// launch config, and then nonempty listener environment overrides. Only missing
// files are optional; other read and parse errors stop startup so the service
// cannot silently bind to an unintended address.
//
// Example: env["JNISERVICE_LAUNCH_CONFIG"] selects transient listener overrides for this launch.
func Load(path string, env map[string]string) (Config, error) {
	file, err := readOptionalConfigFile(path)
	if err != nil {
		return Config{}, err
	}
	launch, err := readOptionalConfigFile(env["JNISERVICE_LAUNCH_CONFIG"])
	if err != nil {
		return Config{}, err
	}
	launchEnv := map[string]string{
		"JNISERVICE_LISTEN": launch.Listen,
		"JNISERVICE_PORT":   launch.Port,
	}
	return Merge(env, Merge(launchEnv, file)), nil
}

// readOptionalConfigFile reads a listener file, treating only absence as empty configuration.
//
// Example: a missing staged launch file contributes no listener overrides.
func readOptionalConfigFile(path string) (Config, error) {
	if path == "" {
		return Config{}, nil
	}
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		config, err := Parse(data)
		if err != nil {
			return Config{}, fmt.Errorf("parse listener config %q: %w", path, err)
		}
		return config, nil
	case errors.Is(err, os.ErrNotExist):
		return Config{}, nil
	default:
		return Config{}, fmt.Errorf("read listener config %q: %w", path, err)
	}
}

// Merge combines the defaults, file values, and nonempty environment
// overrides in that order. Only listener keys are consulted. The default
// listens on every interface: a non-debuggable phone without root has no
// supported way to write the APK's private config files, so a default that
// needs such a file to reach the service from the LAN cannot be changed on
// it; every RPC is still gated by mTLS and the per-method ACL. Set
// JNISERVICE_LISTEN (e.g. 127.0.0.1) to restrict it.
//
// Example: Merge(env, Config{Port: "50052"}) applies the file port before environment overrides.
func Merge(env map[string]string, file Config) Config {
	result := Config{Listen: "0.0.0.0", Port: "50051"}
	if file.Listen != "" {
		result.Listen = file.Listen
	}
	if file.Port != "" {
		result.Port = file.Port
	}
	if value := env["JNISERVICE_LISTEN"]; value != "" {
		result.Listen = value
	}
	if value := env["JNISERVICE_PORT"]; value != "" {
		result.Port = value
	}
	return result
}
