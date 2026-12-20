// Command ledger prints the total of the entries on standard input.
package main

import (
	"errors"
	"fmt"
	"os"

	"example.com/ledger/ledger"
	"example.com/ledger/report"
)

func main() {
	entries, err := ledger.Read(os.Stdin)
	switch {
	case errors.Is(err, ledger.ErrTooMany):
		fmt.Fprintln(os.Stderr, "ledger: the input is too long")
		os.Exit(4)
	case err != nil:
		fmt.Fprintln(os.Stderr, "ledger:", err)
		os.Exit(1)
	}
	fmt.Println("total:", report.Amount(ledger.Total(entries)))
}
