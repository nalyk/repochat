# jobconf

Settings for a job, read by two programs that print what they would use:

```
go run ./cmd/jobctl -config job.json [-dry-run=BOOL] [-retries=N]
go run ./cmd/jobd job.json
```

`jobctl` runs a job by hand; `jobd` is the scheduler. The file is JSON, with the optional fields `dry_run` and `retries`. `JOBCONF_DRY_RUN` and `JOBCONF_RETRIES` override the file in both programs. What is not set takes its default: `dry_run` is true and `retries` is 3.
