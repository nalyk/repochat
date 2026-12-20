// Command jobd prints the settings the scheduler would run a job with.
package main

import (
	"fmt"
	"os"

	"example.com/jobconf/scheduler"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: jobd FILE")
		os.Exit(2)
	}
	p, err := scheduler.Load(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, "jobd:", err)
		os.Exit(1)
	}
	fmt.Printf("dry_run=%t retries=%d\n", p.DryRun, p.Retries)
}
