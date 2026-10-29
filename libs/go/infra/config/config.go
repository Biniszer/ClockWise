// Package config loads the environment shared by every service and reports all problems at once.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var instancePattern = regexp.MustCompile(`^[a-z][a-z0-9]{0,15}$`)

// Base is the configuration every service needs (D-035).
type Base struct {
	Instance        string
	DatabaseURL     string
	HTTPAddr        string
	ShutdownTimeout time.Duration
	// OTLPEndpoint empty means telemetry export is disabled.
	OTLPEndpoint string
}

// Load reads the configuration of service. lookup is os.LookupEnv outside tests.
// The database name in DATABASE_URL must be <instance>_<service>.
func Load(service, defaultAddr string, lookup func(string) (string, bool)) (Base, error) {
	get := func(key string) string {
		v, _ := lookup(key)
		return strings.TrimSpace(v)
	}
	var errs []error

	cfg := Base{
		Instance:     get("CLOCKWISE_INSTANCE"),
		DatabaseURL:  get("DATABASE_URL"),
		HTTPAddr:     get("HTTP_ADDR"),
		OTLPEndpoint: get("OTEL_EXPORTER_OTLP_ENDPOINT"),
	}

	switch {
	case cfg.Instance == "":
		errs = append(errs, errors.New("CLOCKWISE_INSTANCE: required"))
	case !instancePattern.MatchString(cfg.Instance):
		errs = append(errs, fmt.Errorf("CLOCKWISE_INSTANCE: %q does not match %s", cfg.Instance, instancePattern))
	}

	if cfg.DatabaseURL == "" {
		errs = append(errs, errors.New("DATABASE_URL: required"))
	} else if err := checkDatabaseName(cfg.DatabaseURL, cfg.Instance+"_"+service); err != nil {
		errs = append(errs, fmt.Errorf("DATABASE_URL: %w", err))
	}

	if cfg.HTTPAddr == "" {
		cfg.HTTPAddr = defaultAddr
	}

	cfg.ShutdownTimeout = 25 * time.Second
	if v := get("SHUTDOWN_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			errs = append(errs, fmt.Errorf("SHUTDOWN_TIMEOUT: %q is not a positive duration", v))
		}
		cfg.ShutdownTimeout = d
	}

	if len(errs) > 0 {
		return Base{}, fmt.Errorf("invalid configuration:\n%w", errors.Join(errs...))
	}
	return cfg, nil
}

func checkDatabaseName(rawURL, want string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return errors.New("not a valid URL")
	}
	if got := strings.TrimPrefix(u.Path, "/"); got != want {
		return fmt.Errorf("database %q, expected %q", got, want)
	}
	return nil
}
