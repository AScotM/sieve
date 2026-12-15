// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

const version = "1.0.0"
const properties = "Id,LoadState,ActiveState,SubState,UnitFileState,Description,MainPID,CPUUsageNSec,MemoryCurrent,TasksCurrent,NRestarts,InvocationID,ControlGroup"

type Unit struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	State       string   `json:"state"`
	SubState    string   `json:"substate"`
	Load        string   `json:"load"`
	Enabled     string   `json:"unit_file_state"`
	Description string   `json:"description"`
	Cgroup      string   `json:"cgroup"`
	PID         *uint64  `json:"pid"`
	Memory      *uint64  `json:"memory_bytes"`
	Tasks       *uint64  `json:"tasks"`
	Restarts    *uint64  `json:"restarts"`
	CPU         *float64 `json:"cpu_percent"`
	ticks       *uint64
	invocation  string
	sampled     time.Time
}

func counter(s string) *uint64 {
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil || n == ^uint64(0) {
		return nil
	}
	return &n
}

func parseUnits(output string, stamp time.Time) []Unit {
	var units []Unit
	for _, block := range strings.Split(strings.TrimSpace(output), "\n\n") {
		p := map[string]string{}
		for _, line := range strings.Split(block, "\n") {
			k, v, ok := strings.Cut(line, "=")
			if ok {
				p[k] = v
			}
		}
		name := p["Id"]
		if name == "" {
			continue
		}
		kind := "other"
		if i := strings.LastIndex(name, "."); i >= 0 {
			kind = name[i+1:]
		}
		units = append(units, Unit{Name: name, Type: kind, State: p["ActiveState"], SubState: p["SubState"], Load: p["LoadState"], Enabled: p["UnitFileState"], Description: p["Description"], Cgroup: p["ControlGroup"], PID: counter(p["MainPID"]), Memory: counter(p["MemoryCurrent"]), Tasks: counter(p["TasksCurrent"]), Restarts: counter(p["NRestarts"]), ticks: counter(p["CPUUsageNSec"]), invocation: p["InvocationID"], sampled: stamp})
	}
	return units
}

func systemctl(ctx context.Context, user bool, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	manager := "--system"
	if user {
		manager = "--user"
	}
	cmd := exec.CommandContext(ctx, "systemctl", append([]string{manager, "--no-pager"}, args...)...)
	cmd.Env = append(os.Environ(), "LC_ALL=C", "SYSTEMD_COLORS=0", "SYSTEMD_PAGER=cat")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("systemctl: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

func collect(ctx context.Context, user bool) ([]Unit, error) {
	out, err := systemctl(ctx, user, "list-units", "--all", "--plain", "--full", "--no-legend")
	if err != nil {
		return nil, err
	}
	var names []string
	seen := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) >= 4 && !seen[f[0]] {
			names = append(names, f[0])
			seen[f[0]] = true
		}
	}
	units := make([]Unit, 0, len(names))
	var failures []error
	for i := 0; i < len(names); i += 48 {
		end := i + 48
		if end > len(names) {
			end = len(names)
		}
		args := append([]string{"show", "--all", "--property=" + properties, "--"}, names[i:end]...)
		data, e := systemctl(ctx, user, args...)
		if e != nil {
			failures = append(failures, e)
			continue
		}
		units = append(units, parseUnits(data, time.Now())...)
	}
	if len(units) < len(names) {
		failures = append(failures, fmt.Errorf("partial inventory: %d of %d units", len(units), len(names)))
	}
	return units, errors.Join(failures...)
}

func applyCPU(previous, current []Unit) {
	old := map[string]Unit{}
	for _, u := range previous {
		old[u.Name] = u
	}
	for i := range current {
		u := &current[i]
		p, ok := old[u.Name]
		if !ok || u.invocation == "" || u.invocation != p.invocation || u.ticks == nil || p.ticks == nil || *u.ticks < *p.ticks {
			continue
		}
		elapsed := u.sampled.Sub(p.sampled).Seconds()
		if elapsed <= 0 {
			continue
		}
		value := float64(*u.ticks-*p.ticks) / 1e9 / elapsed * 100
		u.CPU = &value
	}
}

type Predicate func(float64) bool

func expression(s string, memory bool) (Predicate, error) {
	if s == "" {
		return nil, nil
	}
	s = strings.TrimSpace(s)
	op := "="
	for _, candidate := range []string{">=", "<=", "!=", ">", "<", "="} {
		if strings.HasPrefix(s, candidate) {
			op = candidate
			s = strings.TrimSpace(strings.TrimPrefix(s, candidate))
			break
		}
	}
	multiplier := 1.0
	if memory {
		upper := strings.ToUpper(s)
		for _, suffix := range []struct {
			name   string
			factor float64
		}{{"TIB", 1 << 40}, {"GIB", 1 << 30}, {"MIB", 1 << 20}, {"KIB", 1 << 10}, {"T", 1 << 40}, {"G", 1 << 30}, {"M", 1 << 20}, {"K", 1 << 10}, {"B", 1}} {
			if strings.HasSuffix(upper, suffix.name) {
				s = s[:len(s)-len(suffix.name)]
				multiplier = suffix.factor
				break
			}
		}
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil || n < 0 || n != n || n > 1e30 {
		return nil, fmt.Errorf("invalid threshold %q", s)
	}
	n *= multiplier
	return func(v float64) bool {
		switch op {
		case ">=":
			return v >= n
		case "<=":
			return v <= n
		case "!=":
			return v != n
		case ">":
			return v > n
		case "<":
			return v < n
		default:
			return v == n
		}
	}, nil
}

func numeric(u Unit, key string) *float64 {
	if key == "cpu" {
		return u.CPU
	}
	var p *uint64
	switch key {
	case "memory":
		p = u.Memory
	case "tasks":
		p = u.Tasks
	case "restarts":
		p = u.Restarts
	case "pid":
		p = u.PID
	}
	if p == nil {
		return nil
	}
	v := float64(*p)
	return &v
}

func matches(value, filter string) bool {
	if filter == "" {
		return true
	}
	for _, v := range strings.Split(filter, ",") {
		if value == strings.TrimSpace(v) {
			return true
		}
	}
	return false
}
func safe(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return ' '
		}
		return r
	}, s)
}
func integer(n *uint64) string {
	if n == nil {
		return "-"
	}
	return strconv.FormatUint(*n, 10)
}
func memory(n *uint64) string {
	if n == nil {
		return "-"
	}
	v := float64(*n)
	for _, s := range []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"} {
		if v < 1024 || s == "PiB" {
			return fmt.Sprintf("%.1f%s", v, s)
		}
		v /= 1024
	}
	return "-"
}
func cpu(n *float64) string {
	if n == nil {
		return "-"
	}
	return fmt.Sprintf("%.2f", *n)
}

func render(w io.Writer, units []Unit, format string) error {
	if format == "json" {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(units)
	}
	if format == "plain" {
		for _, u := range units {
			if _, e := fmt.Fprintln(w, safe(u.Name)); e != nil {
				return e
			}
		}
		return nil
	}
	headers := []string{"UNIT", "STATE", "SUBSTATE", "FILE STATE", "CPU%", "MEMORY", "TASKS", "RST", "PID"}
	if format == "csv" {
		c := csv.NewWriter(w)
		if e := c.Write(headers); e != nil {
			return e
		}
		for _, u := range units {
			if e := c.Write([]string{u.Name, u.State, u.SubState, u.Enabled, cpu(u.CPU), integer(u.Memory), integer(u.Tasks), integer(u.Restarts), integer(u.PID)}); e != nil {
				return e
			}
		}
		c.Flush()
		return c.Error()
	}
	t := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(t, strings.Join(headers, "\t"))
	for _, u := range units {
		fmt.Fprintln(t, strings.Join([]string{safe(u.Name), safe(u.State), safe(u.SubState), safe(u.Enabled), cpu(u.CPU), memory(u.Memory), integer(u.Tasks), integer(u.Restarts), integer(u.PID)}, "\t"))
	}
	return t.Flush()
}

func run(ctx context.Context, args []string, w, diagnostics io.Writer) error {
	f := flag.NewFlagSet("sieve", flag.ContinueOnError)
	f.SetOutput(diagnostics)
	kind := f.String("type", "", "unit types, comma separated")
	state := f.String("state", "", "active states")
	sub := f.String("substate", "", "substates")
	load := f.String("load", "", "load states")
	enabled := f.String("enabled", "", "true, false, or exact unit file state")
	name := f.String("name", "", "case-insensitive name or description substring")
	order := f.String("sort", "name", "name, state, cpu, memory, tasks, restarts, pid")
	limit := f.Int("limit", 0, "maximum rows (0 unlimited)")
	format := f.String("format", "table", "table, json, csv, plain")
	sample := f.Duration("sample", 2*time.Second, "initial CPU sample interval")
	watch := f.Duration("watch", 0, "repeat interval")
	user := f.Bool("user", false, "query user manager")
	showVersion := f.Bool("version", false, "show version")
	reverse := f.Bool("reverse", false, "reverse sort order")
	filters := map[string]*string{}
	for _, k := range []string{"cpu", "memory", "tasks", "restarts", "pid"} {
		filters[k] = f.String(k, "", "numeric comparison, e.g. >5")
	}
	if err := f.Parse(args); err != nil {
		return err
	}
	if *showVersion {
		fmt.Fprintln(w, version)
		return nil
	}
	if f.NArg() != 0 || *limit < 0 || *sample < 0 || *watch < 0 {
		return errors.New("invalid arguments")
	}
	if !matches(*format, "table,json,csv,plain") || !matches(*order, "name,state,cpu,memory,tasks,restarts,pid") {
		return errors.New("invalid format or sort")
	}
	predicates := map[string]Predicate{}
	for k, v := range filters {
		p, e := expression(*v, k == "memory")
		if e != nil {
			return fmt.Errorf("%s: %w", k, e)
		}
		if p != nil {
			predicates[k] = p
		}
	}
	wait := func(d time.Duration) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(d):
			return true
		}
	}
	previous, err := collect(ctx, *user)
	if err != nil {
		if len(previous) == 0 {
			return err
		}
		fmt.Fprintln(diagnostics, "warning:", err)
	}
	current := previous
	if *sample > 0 {
		if !wait(*sample) {
			return nil
		}
		current, err = collect(ctx, *user)
		if err != nil {
			if len(current) == 0 {
				return err
			}
			fmt.Fprintln(diagnostics, "warning:", err)
		}
		applyCPU(previous, current)
	}
	for {
		rows := make([]Unit, 0, len(current))
		for _, u := range current {
			if !matches(u.Type, *kind) || !matches(u.State, *state) || !matches(u.SubState, *sub) || !matches(u.Load, *load) || !strings.Contains(strings.ToLower(u.Name+" "+u.Description), strings.ToLower(*name)) {
				continue
			}
			switch *enabled {
			case "":
			case "true":
				if !matches(u.Enabled, "enabled,enabled-runtime") {
					continue
				}
			case "false":
				if !matches(u.Enabled, "disabled") {
					continue
				}
			default:
				if !matches(u.Enabled, *enabled) {
					continue
				}
			}
			ok := true
			for k, p := range predicates {
				v := numeric(u, k)
				if v == nil || !p(*v) {
					ok = false
					break
				}
			}
			if ok {
				rows = append(rows, u)
			}
		}
		sort.SliceStable(rows, func(i, j int) bool {
			a, b := rows[i], rows[j]
			if *order == "name" || *order == "state" {
				x, y := a.Name, b.Name
				if *order == "state" {
					x, y = a.State, b.State
				}
				if x == y {
					return a.Name < b.Name
				}
				if *reverse {
					return x > y
				}
				return x < y
			}
			x, y := numeric(a, *order), numeric(b, *order)
			if x == nil {
				return false
			}
			if y == nil {
				return true
			}
			if *x == *y {
				return a.Name < b.Name
			}
			if *reverse {
				return *x < *y
			}
			return *x > *y
		})
		if *limit > 0 && len(rows) > *limit {
			rows = rows[:*limit]
		}
		if *watch > 0 && *format == "table" {
			fmt.Fprintln(w, "\nSIEVE /", time.Now().Format(time.RFC3339))
		}
		if e := render(w, rows, *format); e != nil {
			return e
		}
		if *watch == 0 {
			return nil
		}
		if !wait(*watch) {
			return nil
		}
		previous = current
		current, err = collect(ctx, *user)
		if err != nil {
			fmt.Fprintln(diagnostics, "warning:", err)
			if len(current) == 0 {
				return err
			}
		}
		applyCPU(previous, current)
	}
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "sieve:", err)
		os.Exit(1)
	}
}
