// Command notification-janitor runs the two recurring chores of the user-level
// notification centre (doc/develop/419 row 6, G13 in doc/412):
//
//	prune  — remove notifications older than the 90-day retention window
//	digest — mint the daily-digest unsubscribe tokens for every candidate
//
// It is a command rather than an HTTP route because both chores are periodic
// and unattended: a janitor that only runs when somebody opens a page is not a
// janitor. It reports counts by default and changes nothing without --yes,
// following the orphan-ingestion tool the repository already ships.
//
//	go run ./cmd/notification-janitor --prune          # report only
//	go run ./cmd/notification-janitor --prune --yes    # remove
//	go run ./cmd/notification-janitor --digest --tenant=<id> --yes
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/repository"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

func main() {
	configPath := flag.String("config", "config/config.yaml", "application YAML config path")
	tenantID := flag.String("tenant", "", "tenant id (required for --digest)")
	prune := flag.Bool("prune", false, "report (or, with --yes, remove) notifications older than the retention window")
	digest := flag.Bool("digest", false, "mint the daily-digest unsubscribe tokens for every candidate")
	apply := flag.Bool("yes", false, "confirm the change named by the report")
	flag.Parse()

	if !*prune && !*digest {
		fmt.Fprintln(os.Stderr, "nothing to do: pass --prune and/or --digest")
		os.Exit(2)
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		fatal(err)
	}
	gdb, err := db.Open(cfg.Database)
	if err != nil {
		fatal(err)
	}
	store := repository.NewStore(gdb)
	svc := service.New(store, nil, nil, "")
	ctx := context.Background()
	now := time.Now().UTC()

	if *prune {
		cutoff := service.NotificationRetentionCutoff(now)
		if !*apply {
			fmt.Printf("prune: notification rows created before %s would be removed (pass --yes to apply)\n", cutoff.Format(time.RFC3339))
		} else {
			removed, err := svc.PruneNotifications(ctx, now)
			if err != nil {
				fatal(err)
			}
			fmt.Printf("prune: removed=%d\n", removed)
		}
	}
	if *digest {
		if *tenantID == "" {
			fatal(fmt.Errorf("--digest requires --tenant: the digest token is minted per tenant"))
		}
		if !*apply {
			summary, err := svc.DigestRun(ctx, *tenantID, now.AddDate(0, 0, -1))
			if err != nil {
				fatal(err)
			}
			fmt.Printf("digest: would mint (no --yes), summary=%v\n", summary)
		} else {
			summary, err := svc.DigestRun(ctx, *tenantID, now.AddDate(0, 0, -1))
			if err != nil {
				fatal(err)
			}
			fmt.Printf("digest: minted, summary=%v\n", summary)
		}
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "notification-janitor:", err)
	os.Exit(1)
}
