package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/syncplan"
)

// runPreview is the command-line dataset preview. It opens the SQLite file
// read-only and prints the plan as JSON; nothing is exported or uploaded.
func runPreview(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("preview", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("db", "", "path to a Wick SQLite file (opened read-only)")
	mode := fs.String("mode", "exclude", "exclude, connector, all, or custom")
	include := fs.String("include", "", "comma-separated tables or groups for custom scope")
	exclude := fs.String("exclude", "", "comma-separated tables or groups to omit")
	count := fs.Bool("count", false, "count rows in selected tables; may scan large tables")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	ctx, timeout := context.WithTimeout(ctx, 30*time.Second)
	defer timeout()
	plan, err := syncplan.Preview(ctx, *path, syncplan.Selection{
		Mode: syncplan.Mode(*mode), Include: splitList(*include), Exclude: splitList(*exclude),
	}, *count)
	if err == nil {
		out := json.NewEncoder(stdout)
		out.SetIndent("", "  ")
		err = out.Encode(plan)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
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
