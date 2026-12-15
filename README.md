# Sieve

Read-only systemd unit query engine, written in Go. GPL-3.0-or-later.

## Build

Requires Go 1.27 (project target), Linux and systemctl. No third-party dependencies.

```sh
go build -o sieve .
go test ./...
./sieve --help
```

## Queries

```sh
./sieve --type service --state active --sample 0
./sieve --state failed --sample 0
./sieve --memory '>50M' --sort memory --limit 15
./sieve --cpu '>5' --sample 2s
./sieve --restarts '>3'
./sieve --enabled false --state active
./sieve --type service --memory '>10M' --tasks '>5'
./sieve --watch 2s --sort cpu
./sieve --format json
./sieve --format csv --sample 0
./sieve --user --type timer --format plain --sample 0
```

Filters combine with AND; comma-separated state/type values combine with OR. Numeric operators: =, !=, >, >=, <, <=. Memory suffixes are binary (K/M/G/T or KiB/MiB/GiB/TiB). CPU is percent of one logical CPU and can exceed 100. Missing accounting values are null in JSON and dashes in tables; numeric filters exclude them. CPU requires two samples with matching invocation IDs. `--sample 0` skips initial CPU measurement. `--enabled false` means explicitly disabled, not static or masked. Only loaded units are inventoried, including inactive loaded units; this is not an inventory of every installed unit file. Slice metrics may include descendants. CSV memory is in bytes. Watch prints successive snapshots, including repeated CSV headers or JSON arrays, not a single JSON document. Partial collection warnings go to stderr; complete collection failures exit nonzero. Collection uses sequential batches of 48 units with per-command timeouts; watch intervals are delays between collections, not fixed sampling deadlines.

No configuration changes or privileged operations. Access depends on the invoking account and systemd manager. Tested with Go 1.23.2 in module-off mode; Go 1.27 and live systemd integration require target-host verification.
