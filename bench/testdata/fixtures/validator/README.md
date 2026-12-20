# validator

Checks that every line of a file is `name=value` and that no name is empty or repeated.

```
go run ./cmd/validate [--json] < sample.env
```

`--json` prints one object for each problem. For `sample.env` that is:

```json
[{"line":2,"problem":"no value"},{"line":4,"problem":"repeated name"},{"line":5,"problem":"empty name"}]
```
