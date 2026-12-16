package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	storagegc "github.com/cdsap/agent-build-reuse/cli/internal/gc"
	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func handleGC(args []string, stateDir string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("gc", flag.ContinueOnError)
	flags.SetOutput(stderr)
	age := flags.String("older-than", "7d", "Retention age (e.g. 7d or 24h)")
	dry := flags.Bool("dry-run", false, "Inspect without deleting")
	jsonOutput := flags.Bool("json", false, "Emit JSON report")
	root := flags.String("store-dir", filepath.Join(stateDir, "store"), "Local store root")
	remote := flags.String("remote", "", "Direct gs:// or s3:// store URI")
	if err := flags.Parse(args); err != nil {
		return 1
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, "gc accepts flags only")
		return 1
	}
	raw := *age
	if strings.HasSuffix(raw, "d") {
		days, err := strconv.ParseFloat(strings.TrimSuffix(raw, "d"), 64)
		if err != nil || days <= 0 || days > 365000 {
			fmt.Fprintln(stderr, "invalid --older-than")
			return 1
		}
		raw = strconv.FormatFloat(days*24, 'f', -1, 64) + "h"
	}
	duration, err := time.ParseDuration(raw)
	if err != nil || duration <= 0 {
		fmt.Fprintln(stderr, "--older-than must be a positive duration")
		return 1
	}
	var objects store.ObjectStore = store.NewLocalObjectStore(*root)
	if *remote != "" {
		localSelected := false
		flags.Visit(func(f *flag.Flag) {
			if f.Name == "store-dir" {
				localSelected = true
			}
		})
		if localSelected {
			fmt.Fprintln(stderr, "choose --remote or --store-dir")
			return 1
		}
		scheme, bucket, prefix, err := store.ParseBucketURI(*remote)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if scheme == "gs" {
			objects = store.NewGCSObjectStore(bucket, prefix)
		} else {
			s, err := store.NewS3ObjectStoreFromEnv(bucket, prefix)
			if err != nil {
				fmt.Fprintln(stderr, err)
				return 1
			}
			objects = s
		}
	}
	report, err := storagegc.Collect(objects, time.Now().UTC().Add(-duration), *dry)
	if *jsonOutput {
		if e := json.NewEncoder(stdout).Encode(report); e != nil {
			fmt.Fprintln(stderr, e)
			return 1
		}
	} else {
		fmt.Fprintf(stdout, "Inspected %d objects; %d candidates; %d deleted (dry-run=%t)\n", report.Inspected, len(report.Candidates), len(report.Deleted), report.DryRun)
		for _, o := range report.Candidates {
			fmt.Fprintf(stdout, "%s (%d bytes)\n", o.Key, o.SizeBytes)
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}
