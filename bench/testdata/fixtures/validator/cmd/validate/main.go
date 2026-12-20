// Command validate checks the settings on standard input.
package main

import (
	"flag"
	"fmt"
	"os"

	"example.com/validator/report"
)

func main() {
	asJSON := flag.Bool("json", false, "print the problems as JSON")
	flag.Parse()
	problems, err := report.Check(os.Stdin)
	if err != nil {
		fmt.Fprintln(os.Stderr, "validate:", err)
		os.Exit(2)
	}
	if *asJSON {
		fmt.Println(report.JSON(problems))
	} else {
		fmt.Printf("%d problem(s)\n", len(problems))
	}
	if len(problems) > 0 {
		os.Exit(1)
	}
}
