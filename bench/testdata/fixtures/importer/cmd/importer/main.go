// Command importer serves imports and appends the rows to a file.
package main

import (
	"fmt"
	"log"
	"net/http"
	"os"

	"example.com/importer/api"
	"example.com/importer/store"
)

func main() {
	f, err := os.OpenFile("rows.csv", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		log.Fatal(err)
	}
	s := store.New(func(rows []store.Row) error {
		var b []byte
		for _, r := range rows {
			b = fmt.Appendf(b, "%q,%d\n", r.SKU, r.Quantity)
		}
		if _, err := f.Write(b); err != nil {
			return err
		}
		return f.Sync()
	})
	log.Fatal(http.ListenAndServe("127.0.0.1:8080", api.New(s)))
}
