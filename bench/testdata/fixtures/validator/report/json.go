package report

import (
	"encoding/json"
)

type item struct {
	Line    int    `json:"line"`
	Problem string `json:"problem"`
}

// JSON writes the problems as an array.
func JSON(problems map[int]string) string {
	items := []item{}
	for line, problem := range problems {
		items = append(items, item{line, problem})
	}
	b, err := json.Marshal(items)
	if err != nil {
		panic(err) // an item always encodes
	}
	return string(b)
}
