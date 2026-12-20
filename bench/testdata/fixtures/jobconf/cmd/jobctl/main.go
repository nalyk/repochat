// Command jobctl prints the settings for a job run by hand.
package main

import (
	"flag"
	"fmt"
	"os"

	"example.com/jobconf/settings"
)

func main() {
	config := flag.String("config", "job.json", "settings `file`")
	dryRun := flag.Bool("dry-run", settings.Defaults.DryRun, "only say what would happen")
	retries := flag.Int("retries", settings.Defaults.Retries, "attempts after a failure")
	flag.Parse()
	file, err := settings.File(*config)
	if err != nil {
		fail(err)
	}
	env, err := settings.Env()
	if err != nil {
		fail(err)
	}
	var flags settings.Layer
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "dry-run":
			flags.DryRun = dryRun
		case "retries":
			flags.Retries = retries
		}
	})
	v := settings.Resolve(file, env, flags)
	fmt.Printf("dry_run=%t retries=%d\n", v.DryRun, v.Retries)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "jobctl:", err)
	os.Exit(1)
}
