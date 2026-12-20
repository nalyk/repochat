// Package settings reads job settings from a file and the environment.
package settings

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
)

// Values are settings ready to use.
type Values struct {
	DryRun  bool
	Retries int
}

// Defaults apply where nothing is set.
var Defaults = Values{DryRun: true, Retries: 3}

// Layer is one source of settings; nil means that the source does not set it.
type Layer struct {
	DryRun  *bool `json:"dry_run"`
	Retries *int  `json:"retries"`
}

// File reads a JSON file.
func File(path string) (Layer, error) {
	var l Layer
	b, err := os.ReadFile(path)
	if err != nil {
		return l, err
	}
	if err := json.Unmarshal(b, &l); err != nil {
		return l, fmt.Errorf("%s: %w", path, err)
	}
	return l, nil
}

// Env reads JOBCONF_DRY_RUN and JOBCONF_RETRIES.
func Env() (Layer, error) {
	var l Layer
	if s, ok := os.LookupEnv("JOBCONF_DRY_RUN"); ok {
		v, err := strconv.ParseBool(s)
		if err != nil {
			return l, fmt.Errorf("JOBCONF_DRY_RUN: %w", err)
		}
		l.DryRun = &v
	}
	if s, ok := os.LookupEnv("JOBCONF_RETRIES"); ok {
		v, err := strconv.Atoi(s)
		if err != nil {
			return l, fmt.Errorf("JOBCONF_RETRIES: %w", err)
		}
		l.Retries = &v
	}
	return l, nil
}

// Resolve applies the layers over the defaults, the last one winning.
func Resolve(layers ...Layer) Values {
	v := Defaults
	for _, l := range layers {
		if l.DryRun != nil {
			v.DryRun = *l.DryRun
		}
		if l.Retries != nil {
			v.Retries = *l.Retries
		}
	}
	return v
}
