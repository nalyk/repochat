// Package scheduler decides how the daemon runs a job.
package scheduler

import "example.com/jobconf/settings"

// Plan is what the daemon uses for a job.
type Plan struct {
	DryRun  bool
	Retries int
}

// Load builds the plan from the defaults, the file and the environment.
func Load(path string) (Plan, error) {
	file, err := settings.File(path)
	if err != nil {
		return Plan{}, err
	}
	env, err := settings.Env()
	if err != nil {
		return Plan{}, err
	}
	p := Plan(settings.Defaults)
	overlay(&p, flatten(file))
	overlay(&p, flatten(env))
	return p, nil
}

func flatten(l settings.Layer) Plan {
	var p Plan
	if l.DryRun != nil {
		p.DryRun = *l.DryRun
	}
	if l.Retries != nil {
		p.Retries = *l.Retries
	}
	return p
}

// overlay copies what top sets onto p.
func overlay(p *Plan, top Plan) {
	if top.DryRun {
		p.DryRun = true
	}
	if top.Retries != 0 {
		p.Retries = top.Retries
	}
}
