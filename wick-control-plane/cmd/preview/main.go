// Command preview inspects dataset scope without exporting or uploading SQLite data.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/yogasw/wick/internal/controlplane/syncplan"
)

func main() {
	path := flag.String("db", "", "path to a Wick SQLite file (opened read-only)")
	mode := flag.String("mode", "exclude", "exclude, connector, all, or custom")
	include := flag.String("include", "", "comma-separated tables or groups for custom scope")
	exclude := flag.String("exclude", "", "comma-separated tables or groups to omit")
	count := flag.Bool("count", false, "count rows in selected tables; may scan large tables")
	flag.Parse()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	ctx, timeout := context.WithTimeout(ctx, 30*time.Second)
	defer timeout()
	plan, err := syncplan.Preview(ctx, *path, syncplan.Selection{
		Mode: syncplan.Mode(*mode), Include: splitList(*include), Exclude: splitList(*exclude),
	}, *count)
	if err == nil {
		out := json.NewEncoder(os.Stdout)
		out.SetIndent("", "  ")
		err = out.Encode(plan)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func splitList(value string) []string {
	if value == "" {
		return nil
	}
	values := strings.Split(value, ",")
	for i := range values {
		values[i] = strings.TrimSpace(values[i])
	}
	return values
}
